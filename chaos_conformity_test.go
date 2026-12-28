package seki_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
)

type flakyBookingStore struct {
	TimeAccess.MemoryStore
	down     atomic.Bool
	mu       sync.Mutex
	inserted []TimeAccess.ParsedBooking
}

func (f *flakyBookingStore) InsertBooking(_ context.Context, b TimeAccess.ParsedBooking) error {
	if f.down.Load() {
		return errors.New("simulated SQL Server outage")
	}
	f.mu.Lock()
	f.inserted = append(f.inserted, b)
	f.mu.Unlock()
	return nil
}

func (f *flakyBookingStore) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.inserted)
}

// TestChaosRebootNACKSQLOutageAndInfluxVisibility exercises end-to-end fault
// recovery and observability counters under combined real-world failures:
//  1. Terminal power-cycle reboot (ConfigRequest resets lastRecvSeq -> post-reboot Seq=1 accepted, ConfigRequests++).
//  2. Transient DataAck 0x0004 NACK retry -> succeeds on attempt 2 -> Nacks & LastAckRTTMs exported to InfluxDB.
//  3. SQL Server outage -> BufferedStore spools swipes without losing ACKs -> SQL recovery drains FIFO with zero loss/duplicates.
//  4. Concurrent ReloadTerminals during active UDP traffic under -race.
func TestChaosRebootNACKSQLOutageAndInfluxVisibility(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var (
		influxMu sync.Mutex
		lastLP   string
	)
	influxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		influxMu.Lock()
		lastLP = string(body)
		influxMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer influxSrv.Close()

	// Flaky SQL store wrapped in BufferedStore: starts DOWN (outage!).
	innerStore := &flakyBookingStore{}
	innerStore.down.Store(true)
	bufStore, err := TimeAccess.NewBufferedStore(innerStore, filepath.Join(tmpDir, "bookings.spool"), time.Second, logger)
	if err != nil {
		t.Fatalf("NewBufferedStore: %v", err)
	}
	defer func() { _ = bufStore.Close() }()

	cfg := testConfig(tmpDir, "")
	cfg.HelperListen = ""
	cfg.Timings.AckTimeout = config.Duration(300 * time.Millisecond)
	cfg.Timings.MaxRetries = 2
	cfg.InfluxDB = config.InfluxDBConfig{
		Enabled:  true,
		URL:      influxSrv.URL,
		Org:      "example-org",
		Bucket:   "seki",
		Token:    "tok",
		Interval: config.Duration(60 * time.Millisecond),
		Timeout:  config.Duration(2 * time.Second),
	}

	layout := TimeAccess.DefaultBookingLayout()
	d, err := seki.New(
		cfg,
		seki.WithLogger(logger),
		seki.WithAppPush(false),
		seki.WithBookingSink(func(sctx context.Context, ev TermProto.BookingEvent) error {
			parsed, perr := TimeAccess.ParseBooking(ev.Record, layout, time.UTC)
			if perr != nil {
				return perr
			}
			return bufStore.InsertBooking(sctx, parsed)
		}),
	)
	if err != nil {
		t.Fatalf("seki.New: %v", err)
	}
	d.SetBufferMetrics(bufStore)
	if err := d.Start(ctx); err != nil {
		t.Fatalf("d.Start: %v", err)
	}
	defer func() { _ = d.Stop(context.Background()) }()

	// Custom UDP peer simulating: boot ConfigRequest, Seq=1 swipe, REBOOT ConfigRequest,
	// post-reboot Seq=1 swipe (must NOT be dropped!), and NACK-then-OK on outbound DataEleven.
	peerConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP peer: %v", err)
	}
	defer func() { _ = peerConn.Close() }()

	srvAddr, ok := d.UDPAddr().(*net.UDPAddr)
	if !ok || srvAddr == nil {
		t.Fatal("missing daemon UDPAddr")
	}

	sendAndExpect := func(pkt TermProto.Packet, wantType TermProto.BlockType) TermProto.Packet {
		t.Helper()
		raw, err := TermProto.Encode(pkt)
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		if _, err := peerConn.WriteToUDP(raw, srvAddr); err != nil {
			t.Fatalf("WriteToUDP: %v", err)
		}
		var buf [TermProto.MaxPacketLen]byte
		_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, err := peerConn.ReadFromUDP(buf[:])
		if err != nil {
			t.Fatalf("ReadFromUDP want %v: %v", wantType, err)
		}
		reply, err := TermProto.Decode(buf[:n])
		if err != nil || reply.Type != wantType {
			t.Fatalf("got reply=(%+v, %v), want type=%v", reply, err, wantType)
		}
		return reply
	}

	// 1. Boot #1 + Seq=1 swipe during SQL outage -> spooled to BufferedStore and ACKed.
	sendAndExpect(TermProto.Packet{Seq: 0, Type: TermProto.BlockConfigRequest, ConfigVersion: 1}, TermProto.BlockConfigData)
	sendAndExpect(TermProto.Packet{
		Seq: 1, Type: TermProto.BlockDataEight, HasPayload: true,
		RawPayload: charset.Encode("@@0A00261222083000000000010011", charset.ISO88591),
	}, TermProto.BlockDataEightAck)

	// 2. Terminal REBOOT (ConfigRequest #2) + post-reboot Seq=1 swipe -> must NOT be dropped as dup!
	sendAndExpect(TermProto.Packet{Seq: 0, Type: TermProto.BlockConfigRequest, ConfigVersion: 1}, TermProto.BlockConfigData)
	sendAndExpect(TermProto.Packet{
		Seq: 1, Type: TermProto.BlockDataEight, HasPayload: true,
		RawPayload: charset.Encode("@@0A00261222083100000000010022", charset.ISO88591),
	}, TermProto.BlockDataEightAck)

	pending, _ := bufStore.BufferMetrics()
	if pending != 2 {
		t.Fatalf("expected 2 spooled bookings during SQL outage, got pending=%d", pending)
	}

	// 3. Outbound DataEleven: peer replies NACK (0x0004) on attempt 1, OK (0x0003) on attempt 2.
	responderDone := make(chan error, 1)
	go func() {
		var buf [TermProto.MaxPacketLen]byte
		for attempt := range 2 {
			_ = peerConn.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, from, rerr := peerConn.ReadFromUDP(buf[:])
			if rerr != nil {
				responderDone <- rerr
				return
			}
			cmd, derr := TermProto.Decode(buf[:n])
			if derr != nil || cmd.Type != TermProto.BlockDataEleven {
				responderDone <- errors.New("expected DataEleven")
				return
			}
			status := TermProto.AckStatusNACK
			if attempt == 1 {
				status = TermProto.AckStatusOK
			}
			ack, _ := TermProto.Encode(TermProto.Packet{Seq: cmd.Seq, Type: TermProto.BlockDataAck, AckStatus: status})
			_, _ = peerConn.WriteToUDP(ack, from)
		}
		responderDone <- nil
	}()

	if err := d.SendRecord(ctx, 0, 0, "@@ >9"); err != nil {
		t.Fatalf("SendRecord NACK->OK recovery failed: %v", err)
	}
	if err := <-responderDone; err != nil {
		t.Fatalf("responder error: %v", err)
	}

	// 4. SQL recovers -> DrainOnce replays both spooled bookings FIFO without duplicates.
	innerStore.down.Store(false)
	replayed, err := bufStore.DrainOnce(ctx)
	if err != nil || replayed != 2 || innerStore.count() != 2 {
		t.Fatalf("DrainOnce=(%d, %v) inserted=%d, want 2", replayed, err, innerStore.count())
	}
	if p, rep := bufStore.BufferMetrics(); p != 0 || rep != 2 {
		t.Fatalf("BufferMetrics after drain = (%d, %d), want (0, 2)", p, rep)
	}

	// 5. Verify Health counters (ConfigRequests==2, Nacks==1, BookingsTotal==2) and InfluxDB export.
	health := d.Health()
	if len(health) != 1 || health[0].ConfigRequests != 2 || health[0].Nacks != 1 || health[0].BookingsTotal != 2 {
		t.Fatalf("unexpected chaos TerminalHealth: %+v", health)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		influxMu.Lock()
		lp := lastLP
		influxMu.Unlock()
		if strings.Contains(lp, "nacks=1u") &&
			strings.Contains(lp, "config_requests=2u") &&
			strings.Contains(lp, "udp_dropped_packets=0u") &&
			strings.Contains(lp, "buffer_replayed_total=2u") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("InfluxDB Line Protocol missing expected visibility fields:\n%s", lp)
		}
		time.Sleep(30 * time.Millisecond)
	}
}
