package seki_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/sim"
)

func testConfig(tmpDir, pushTarget string) config.Config {
	return config.Config{
		ClientName:   "EXAMPLE",
		StreamName:   "STREAM01",
		HostIP:       "127.0.0.1",
		UDPListen:    "127.0.0.1:0",
		HelperListen: "127.0.0.1:0",
		DataDir:      tmpDir,
		StagingDir:   tmpDir,
		ShutdownMode: config.ShutdownModeOffline,
		AppPush: config.AppPushConfig{
			Enabled:         pushTarget != "",
			TargetAddr:      pushTarget,
			RequireACK:      true,
			Blacklist:       []string{"X", "S", "Y", ">"},
			LineSeparator:   "\r\n",
			SpoolFile:       "stream01.booking",
			ReconnectDelay:  config.Duration(100 * time.Millisecond),
			ResponseTimeout: config.Duration(2 * time.Second),
		},
		Timings: config.TimingConfig{
			AckTimeout:        config.Duration(time.Second),
			MaxRetries:        2,
			AliveTimeout:      config.Duration(30 * time.Second),
			ConfigPollTimeout: 500,
		},
		Terminals: []config.TerminalConfig{
			{
				Name:             "Sim-Term-0000",
				IP:               "127.0.0.1",
				Port:             0,
				GID:              0,
				DID:              0,
				DeviceRangeStart: 0,
				DeviceRangeEnd:   1, // @@ (master) + @A (sub-terminal)
				BPS:              9600,
				Mode:             config.Mode7E1,
				Encoding:         charset.ISO88591,
			},
		},
	}
}

// TestDaemonEndToEndFlow exercises the full unified Daemon in-process:
// LegacyBridge (:3001 XML) -> seki.Daemon -> sim.Terminal (UDP)
// and sim.Terminal (DataEight swipe) -> seki.Daemon -> mock LegacyBridge (:3005 <ACK>).
func TestDaemonEndToEndFlow(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	mock3005, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock3005: %v", err)
	}
	defer mock3005.Close()

	pushedCh := make(chan string, 4)
	go func() {
		conn, err := mock3005.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		ack16 := []byte{
			0x00, '<', 0x00, 'A', 0x00, 'C', 0x00, 'K', 0x00, '>', 0x00, '\r', 0x00, '\n', 0x00, 0x00,
		}
		for {
			var raw []byte
			var pair [2]byte
			for {
				if _, err := io.ReadFull(r, pair[:]); err != nil {
					return
				}
				raw = append(raw, pair[0], pair[1])
				if pair[0] == 0x00 && pair[1] == '\n' {
					break
				}
			}
			line := strings.TrimRight(charset.DecodeUTF16BE(raw), "\r\n\x00")
			if line == "<-e>" {
				_, _ = conn.Write(ack16)
				return
			}
			pushedCh <- line
			_, _ = conn.Write(ack16)
		}
	}()

	d, err := seki.New(testConfig(tmpDir, mock3005.Addr().String()), seki.WithLogger(logger))
	if err != nil {
		t.Fatalf("seki.New: %v", err)
	}
	if err := d.Start(ctx); err != nil {
		t.Fatalf("d.Start: %v", err)
	}
	defer d.Stop(context.Background())

	udpAddr := d.UDPAddr()
	if udpAddr == nil {
		t.Fatal("d.UDPAddr() returned nil")
	}
	term, err := sim.NewTerminal("127.0.0.1:0", udpAddr.String(), logger)
	if err != nil {
		t.Fatalf("sim.NewTerminal: %v", err)
	}
	term.Start(ctx)
	defer term.Stop()

	if err := term.SendConfigRequest(1); err != nil {
		t.Fatalf("SendConfigRequest: %v", err)
	}
	if err := term.SendStatus(); err != nil {
		t.Fatalf("SendStatus: %v", err)
	}
	// Real hardware status ("0" at index 2, "S" at index 3) and U8 clock request must NOT reach :3005.
	if _, err := term.SendBooking("@@0SV12612181720660-00-X-001"); err != nil {
		t.Fatalf("SendBooking SV status: %v", err)
	}
	if _, err := term.SendBooking("@@0U8"); err != nil {
		t.Fatalf("SendBooking U8 clock request: %v", err)
	}
	wantSwipe := "@@0B11261218083000200100113"
	if _, err := term.SendBooking(wantSwipe); err != nil {
		t.Fatalf("SendBooking swipe: %v", err)
	}

	for _, want := range []string{"<-c EXAMPLE -s STREAM01>", wantSwipe} {
		select {
		case got := <-pushedCh:
			if got != want {
				t.Fatalf("pushed frame=%q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for :3005 frame %q", want)
		}
	}

	sendRecPath := filepath.Join(tmpDir, "SEND.REC")
	sendRecContent := "000-00\r\n@@ Y0000011300410FFFFFFFF00\r\n@@ Y10000402\r\n@@ Y9\r\n"
	if err := os.WriteFile(sendRecPath, []byte(sendRecContent), 0o640); err != nil {
		t.Fatalf("write SEND.REC: %v", err)
	}

	helperAddr := d.HelperAddr()
	if helperAddr == nil {
		t.Fatal("d.HelperAddr() returned nil")
	}
	conn, err := net.Dial("tcp", helperAddr.String())
	if err != nil {
		t.Fatalf("dial helperxml: %v", err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)

	sendXML := func(req string) string {
		t.Helper()
		if _, err := conn.Write([]byte(req + "\r\n")); err != nil {
			t.Fatalf("write xml: %v", err)
		}
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read xml: %v", err)
		}
		return strings.TrimSpace(line)
	}

	ans := sendXML(`<HelperCommand Command="ReadClients"/>`)
	if !strings.Contains(ans, `Status="ACK"`) || !strings.Contains(ans, "EXAMPLE") {
		t.Fatalf("unexpected ReadClients answer: %s", ans)
	}

	travAns := sendXML(`<HelperCommand Command="WriteOrderDirect" Client="EXAMPLE" Stream="STREAM01" Type="MasterRecordDownload" File="/etc/passwd"/>`)
	if !strings.Contains(travAns, `Status="NACK"`) {
		t.Fatalf("expected NACK for path traversal outside staging_dir, got: %s", travAns)
	}

	ans = sendXML(`<HelperCommand Command="WriteOrderDirect" Client="EXAMPLE" Stream="STREAM01" Type="MasterRecordDownload" File="` + sendRecPath + `"/>`)
	if !strings.Contains(ans, `Status="ACK"`) {
		t.Fatalf("WriteOrderDirect failed: %s", ans)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		st := sendXML(`<HelperCommand Command="ReadOrderStatus" Client="EXAMPLE" Stream="STREAM01"/>`)
		if strings.Contains(st, "FinishedOK") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("order did not finish OK in time; last status: %s", st)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Verify graceful Offline-mode shutdown works even AFTER parent ctx is canceled.
	cancel()
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer shutCancel()
	if err := d.Stop(shutCtx); err != nil {
		t.Fatalf("d.Stop: %v", err)
	}

	configured, recs, acked, livePulses := term.Snapshot()
	if !configured {
		t.Fatal("expected simulated terminal to receive ConfigData")
	}
	if livePulses < 1 {
		t.Fatalf("expected >=1 LivePulse, got %d", livePulses)
	}
	if len(acked) < 3 {
		t.Fatalf("expected >=3 DataEightAcks, got %d", len(acked))
	}
	// Expected DataEleven commands received by simulated terminal:
	// 1) "@@ U1..." auto-reply to "@@0U8"
	// 2..5) MasterRecordDownload: "@@ Y0...", "@@ Y1...", "@@ Y9", "@A Y9"
	// 6..7) Graceful Offline shutdown: "@@ T1", "@A T1"
	if len(recs) != 7 ||
		!strings.HasPrefix(recs[0], "@@ U1") ||
		recs[1] != "@@ Y0000011300410FFFFFFFF00" ||
		recs[2] != "@@ Y10000402" ||
		recs[3] != "@@ Y9" ||
		recs[4] != "@A Y9" ||
		recs[5] != "@@ T1" ||
		recs[6] != "@A T1" {
		t.Fatalf("unexpected terminal DataEleven records: %#v", recs)
	}
}

// TestDaemonEmbeddedComposition verifies embedding seki into a host Go app
// without binding TCP :3001: receiving swipes via WithBookingSink, submitting
// orders in-process, and pushing metrics to an optional InfluxDB v2 endpoint.
func TestDaemonEmbeddedComposition(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	influxCh := make(chan string, 4)
	influxSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case influxCh <- string(body):
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer influxSrv.Close()

	cfg := testConfig(tmpDir, "")
	cfg.InfluxDB = config.InfluxDBConfig{
		Enabled:  true,
		URL:      influxSrv.URL,
		Org:      "example-org",
		Bucket:   "seki",
		Token:    "test-token",
		Interval: config.Duration(50 * time.Millisecond),
		Timeout:  config.Duration(2 * time.Second),
	}

	inProcCh := make(chan TermProto.BookingEvent, 4)
	d, err := seki.New(
		cfg,
		seki.WithLogger(logger),
		seki.WithHelperServer(false),
		seki.WithBookingSink(func(_ context.Context, ev TermProto.BookingEvent) error {
			inProcCh <- ev
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("seki.New: %v", err)
	}
	if err := d.Start(ctx); err != nil {
		t.Fatalf("d.Start: %v", err)
	}
	defer d.Stop(context.Background())

	if d.HelperAddr() != nil {
		t.Fatalf("expected nil HelperAddr when disabled, got %v", d.HelperAddr())
	}

	udpAddr := d.UDPAddr()
	if udpAddr == nil {
		t.Fatal("d.UDPAddr() returned nil")
	}
	term, err := sim.NewTerminal("127.0.0.1:0", udpAddr.String(), logger)
	if err != nil {
		t.Fatalf("sim.NewTerminal: %v", err)
	}
	term.Start(ctx)
	defer term.Stop()

	wantSwipe := "@@ B000099920261218190000"
	if _, err := term.SendBooking(wantSwipe); err != nil {
		t.Fatalf("SendBooking: %v", err)
	}
	select {
	case ev := <-inProcCh:
		if ev.Record != wantSwipe || ev.GID != 0 || ev.DID != 0 {
			t.Fatalf("unexpected in-process BookingEvent: %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for in-process BookingSink callback")
	}

	// Drive an order directly via Go API (no TCP :3001).
	ord, err := d.SubmitOrder(ctx, orders.OrderRequest{OrderType: "DaylightSavingTime", GID: 0, DID: 0})
	if err != nil {
		t.Fatalf("SubmitOrder: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if got, ok := d.ReadOrderStatus(ord.ID); ok && got.State == orders.StateFinishedOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("embedded order %s did not finish OK", ord.ID)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Verify optional InfluxDB v2 sender pushed terminal & daemon Line Protocol metrics.
	select {
	case lp := <-influxCh:
		if !strings.Contains(lp, "seki_terminal,") || !strings.Contains(lp, "Sim-Term-0000") {
			t.Fatalf("unexpected InfluxDB Line Protocol payload:\n%s", lp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for InfluxDB v2 metric push")
	}

	// Stop daemon before simulated terminal so Offline shutdown completes immediately.
	if err := d.Stop(ctx); err != nil {
		t.Fatalf("d.Stop: %v", err)
	}
}

func TestDaemonLifecycleAndSinkSafety(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Enabling Helper or InfluxDB with missing required config must fail fast.
	cfgNoHelper := testConfig(tmpDir, "")
	cfgNoHelper.HelperListen = ""
	if _, err := seki.New(cfgNoHelper, seki.WithHelperServer(true)); err == nil {
		t.Fatal("expected error when WithHelperServer(true) and HelperListen is empty")
	}
	cfgNoInflux := testConfig(tmpDir, "")
	if _, err := seki.New(cfgNoInflux, seki.WithInfluxDB(true)); err == nil {
		t.Fatal("expected error when WithInfluxDB(true) and InfluxDB config is empty")
	}

	// 2. Start() after Stop() must return ErrDaemonStopped.
	d1, err := seki.New(testConfig(t.TempDir(), ""), seki.WithLogger(logger))
	if err != nil {
		t.Fatalf("seki.New: %v", err)
	}
	if err := d1.Stop(context.Background()); err != nil {
		t.Fatalf("Stop before Start: %v", err)
	}
	if err := d1.Start(context.Background()); !errors.Is(err, seki.ErrDaemonStopped) {
		t.Fatalf("Start after Stop err=%v, want ErrDaemonStopped", err)
	}

	// 3. Panicking custom BookingSink must be recovered, withhold DataEightAck,
	// and NOT write a duplicate line to the spool file.
	spoolDir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	d2, err := seki.New(
		testConfig(spoolDir, ""),
		seki.WithLogger(logger),
		seki.WithHelperServer(false),
		seki.WithInfluxDB(false),
		seki.WithBookingSink(func(context.Context, TermProto.BookingEvent) error {
			panic("host sink boom")
		}),
	)
	if err != nil {
		t.Fatalf("seki.New d2: %v", err)
	}
	if err := d2.Start(ctx); err != nil {
		t.Fatalf("d2.Start: %v", err)
	}
	defer d2.Stop(context.Background())

	udpAddr2 := d2.UDPAddr()
	if udpAddr2 == nil {
		t.Fatal("d2.UDPAddr() returned nil")
	}
	term, err := sim.NewTerminal("127.0.0.1:0", udpAddr2.String(), logger)
	if err != nil {
		t.Fatalf("sim.NewTerminal: %v", err)
	}
	term.Start(ctx)
	defer term.Stop()

	if _, err := term.SendBooking("@@ B000012320261218193000"); err != nil {
		t.Fatalf("SendBooking: %v", err)
	}
	time.Sleep(150 * time.Millisecond)

	_, _, acked, _ := term.Snapshot()
	if len(acked) != 0 {
		t.Fatalf("expected DataEightAck withheld on panicking sink, got %d ACKs", len(acked))
	}
	rawSpool, err := os.ReadFile(filepath.Join(spoolDir, "stream01.booking"))
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	if len(rawSpool) != 0 {
		t.Fatalf("expected empty spool when custom sink panicked, got %q", string(rawSpool))
	}
}
