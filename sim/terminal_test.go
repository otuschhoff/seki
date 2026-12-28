package sim

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/otuschhoff/seki/termproto"
)

func TestTerminalRoundTripAndAck(t *testing.T) {
	t.Parallel()
	srvConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer srvConn.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	term, err := NewTerminal("127.0.0.1:0", srvConn.LocalAddr().String(), logger)
	if err != nil {
		t.Fatalf("NewTerminal: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	term.Start(ctx)
	defer term.Stop()

	if err := term.SendConfigRequest(1); err != nil {
		t.Fatalf("SendConfigRequest: %v", err)
	}
	buf := make([]byte, 1024)
	_ = srvConn.SetReadDeadline(time.Now().Add(time.Second))
	n, from, err := srvConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("ReadFromUDP: %v", err)
	}
	pkt, err := termproto.Decode(buf[:n])
	if err != nil || pkt.Type != termproto.BlockConfigRequest || pkt.ConfigVersion != 1 {
		t.Fatalf("unexpected ConfigRequest: pkt=%+v err=%v", pkt, err)
	}

	// Send DataEleven to simulated terminal and verify DataAck with AckStatusOK (0x0003).
	rawCmd, err := termproto.Encode(termproto.Packet{
		Seq:        7,
		Type:       termproto.BlockDataEleven,
		HasPayload: true,
		RawPayload: []byte("@@ T8"),
	})
	if err != nil {
		t.Fatalf("Encode DataEleven: %v", err)
	}
	if _, err := srvConn.WriteToUDP(rawCmd, from); err != nil {
		t.Fatalf("WriteToUDP: %v", err)
	}
	n, _, err = srvConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("ReadFromUDP DataAck: %v", err)
	}
	ack, err := termproto.Decode(buf[:n])
	if err != nil || ack.Type != termproto.BlockDataAck || ack.Seq != 7 || ack.AckStatus != termproto.AckStatusOK {
		t.Fatalf("unexpected DataAck: pkt=%+v err=%v", ack, err)
	}

	_, recs, _, _ := term.Snapshot()
	if len(recs) != 1 || recs[0] != "@@ T8" {
		t.Fatalf("Snapshot recs=%v, want [@@ T8]", recs)
	}
}

func TestTerminalLifecycleBlocksAndBoundedHistory(t *testing.T) {
	t.Parallel()
	if _, err := NewTerminal("bad:addr:here", "127.0.0.1:30464", nil); err == nil {
		t.Fatal("expected error for invalid listenAddr")
	}
	if _, err := NewTerminal("127.0.0.1:0", "bad:addr:here", nil); err == nil {
		t.Fatal("expected error for invalid serverAddr")
	}

	srvConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer srvConn.Close()

	term, err := NewTerminal("127.0.0.1:0", srvConn.LocalAddr().String(), nil)
	if err != nil {
		t.Fatalf("NewTerminal: %v", err)
	}
	if term.LocalAddr() == nil {
		t.Fatal("expected non-nil LocalAddr")
	}

	ctx, cancel := context.WithCancel(t.Context())
	term.Start(ctx)
	term.Start(ctx) // idempotent second Start

	// Send Status and Booking and verify sequence increments.
	if err := term.SendStatus(); err != nil {
		t.Fatalf("SendStatus: %v", err)
	}
	seq, err := term.SendBooking("@@0B11261218083000200100113")
	if err != nil || seq != 2 {
		t.Fatalf("SendBooking seq=%d err=%v, want seq=2", seq, err)
	}

	// Deliver ConfigData, LivePulse, DataEightAck, DataTwelve, and corrupt packet directly.
	peer := term.LocalAddr().(*net.UDPAddr)
	sendPkt := func(pkt termproto.Packet) {
		t.Helper()
		raw, err := termproto.Encode(pkt)
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		if _, err := srvConn.WriteToUDP(raw, peer); err != nil {
			t.Fatalf("WriteToUDP: %v", err)
		}
	}
	sendPkt(termproto.Packet{Seq: 0, Type: termproto.BlockConfigData, Config: &termproto.ConfigData{BPS: 2, Mode: 123}})
	sendPkt(termproto.Packet{Seq: 1, Type: termproto.BlockLivePulse})
	sendPkt(termproto.Packet{Seq: 2, Type: termproto.BlockDataEightAck})
	sendPkt(termproto.Packet{Seq: 3, Type: termproto.BlockDataTwelve, HasPayload: true, RawPayload: []byte("@@ >9")})
	_, _ = srvConn.WriteToUDP([]byte{0x01}, peer) // malformed packet must not crash loop

	deadline := time.Now().Add(2 * time.Second)
	for {
		cfg, recs, acks, pulses := term.Snapshot()
		if cfg && len(recs) == 1 && len(acks) == 1 && pulses == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for snapshot: cfg=%v recs=%v acks=%v pulses=%d", cfg, recs, acks, pulses)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Context cancellation wakes ReadFromUDP cleanly; double Stop is idempotent.
	cancel()
	if err := term.Stop(); err != nil {
		t.Fatalf("first Stop: %v", err)
	}
	if err := term.Stop(); err != nil {
		t.Fatalf("second Stop: %v", err)
	}

	// Verify appendBounded ring shift.
	var s []int
	for i := range 5 {
		s = appendBounded(s, i, 3)
	}
	if len(s) != 3 || s[0] != 2 || s[2] != 4 {
		t.Fatalf("appendBounded got %v, want [2 3 4]", s)
	}
}

func TestTerminalConcurrentStartStop(t *testing.T) {
	t.Parallel()
	for range 8 {
		term, err := NewTerminal("127.0.0.1:0", "127.0.0.1:30464", slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatalf("NewTerminal: %v", err)
		}
		var wg sync.WaitGroup
		wg.Go(func() { term.Start(t.Context()) })
		wg.Go(func() { _ = term.Stop() })
		wg.Wait()
		_ = term.Stop()
	}
}
