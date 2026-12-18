package main

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/internal/apppush"
	"github.com/otuschhoff/seki/internal/TermProto"
	"github.com/otuschhoff/seki/internal/charset"
	"github.com/otuschhoff/seki/internal/config"
	"github.com/otuschhoff/seki/internal/helperxml"
	"github.com/otuschhoff/seki/internal/orders"
	"github.com/otuschhoff/seki/internal/sim"
)

// TestEndToEndFlow exercises the full unified daemon in-process:
// LegacyBridge (:3001 XML) -> orders.Manager -> TermProto.Engine (UDP) <-> sim.Terminal
// and sim.Terminal (DataEight swipe) -> TermProto.Engine -> apppush -> mock LegacyBridge (:3005 <ACK>).
func TestEndToEndFlow(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 1. Start mock LegacyBridge TCP :3005 booking receiver.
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
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			pushedCh <- sc.Text()
			_, _ = conn.Write([]byte("<ACK>\r\n"))
		}
	}()

	// 2. Build config pointing at 127.0.0.1 simulated terminal.
	cfg := config.Config{
		ClientName:   "EXAMPLE",
		StreamName:   "STREAM01",
		HostIP:       "127.0.0.1",
		UDPListen:    "127.0.0.1:0",
		HelperListen: "127.0.0.1:0",
		DataDir:      tmpDir,
		StagingDir:   tmpDir,
		ShutdownMode: config.ShutdownModeOffline,
		AppPush: config.AppPushConfig{
			Enabled:         true,
			TargetAddr:      mock3005.Addr().String(),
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
				DeviceRangeEnd:   8,
				BPS:              9600,
				Mode:             config.Mode7E1,
				Encoding:         charset.ISO88591,
			},
		},
	}

	pushClient, err := apppush.NewClient(cfg.AppPush, tmpDir, logger)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	engine, err := TermProto.NewEngine(cfg, pushClient.HandleBooking, logger)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	store, err := orders.NewStore(filepath.Join(tmpDir, "orders.json"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	mgr := orders.NewManager(cfg, store, engine, logger)
	helperSrv := helperxml.NewServer(cfg.HelperListen, mgr, mgr, logger)

	pushClient.Start(ctx)
	defer pushClient.Stop()
	if err := engine.Start(ctx); err != nil {
		t.Fatalf("engine.Start: %v", err)
	}
	defer engine.Stop(context.Background())
	mgr.Start(ctx)
	defer mgr.Stop()
	if err := helperSrv.Start(ctx); err != nil {
		t.Fatalf("helperSrv.Start: %v", err)
	}
	defer helperSrv.Stop()

	// 3. Start simulated TermProto terminal and send ConfigRequest + Status + Booking swipe.
	term, err := sim.NewTerminal("127.0.0.1:0", engine.LocalAddr().String(), logger)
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
	// Send one blacklisted record ('X') and one real booking ('B').
	if _, err := term.SendBooking("@@ X00000000"); err != nil {
		t.Fatalf("SendBooking blacklisted: %v", err)
	}
	wantSwipe := "@@ B000011320261218083000"
	if _, err := term.SendBooking(wantSwipe); err != nil {
		t.Fatalf("SendBooking swipe: %v", err)
	}

	select {
	case got := <-pushedCh:
		if got != wantSwipe {
			t.Fatalf("pushed booking=%q, want %q", got, wantSwipe)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for booking push to mock :3005")
	}

	// 4. Stage a synthetic SEND.REC and submit WriteOrderDirect via TCP :3001 XML.
	sendRecPath := filepath.Join(tmpDir, "SEND.REC")
	sendRecContent := "000-00\r\n@@ Y0000011300410FFFFFFFF00\r\n@@ Y10000402\r\n"
	if err := os.WriteFile(sendRecPath, []byte(sendRecContent), 0o640); err != nil {
		t.Fatalf("write SEND.REC: %v", err)
	}

	conn, err := net.Dial("tcp", helperSrv.Addr().String())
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

	// Verify path traversal outside StagingDir is rejected with NACK.
	travAns := sendXML(`<HelperCommand Command="WriteOrderDirect" Client="EXAMPLE" Stream="STREAM01" Type="MasterRecordDownload" File="/etc/passwd"/>`)
	if !strings.Contains(travAns, `Status="NACK"`) {
		t.Fatalf("expected NACK for path traversal outside staging_dir, got: %s", travAns)
	}

	ans = sendXML(`<HelperCommand Command="WriteOrderDirect" Client="EXAMPLE" Stream="STREAM01" Type="MasterRecordDownload" File="` + sendRecPath + `"/>`)
	if !strings.Contains(ans, `Status="ACK"`) {
		t.Fatalf("WriteOrderDirect failed: %s", ans)
	}

	// Poll ReadOrderStatus until FinishedOK.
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
	if err := engine.Stop(shutCtx); err != nil {
		t.Fatalf("engine.Stop: %v", err)
	}

	configured, recs, acked, livePulses := term.Snapshot()
	if !configured {
		t.Fatal("expected simulated terminal to receive ConfigData")
	}
	if livePulses < 1 {
		t.Fatalf("expected >=1 LivePulse, got %d", livePulses)
	}
	if len(acked) < 2 {
		t.Fatalf("expected >=2 DataEightAcks, got %d", len(acked))
	}
	if len(recs) != 3 || recs[0] != "@@ Y0000011300410FFFFFFFF00" || recs[1] != "@@ Y10000402" || recs[2] != "@@ >0" {
		t.Fatalf("unexpected terminal DataEleven records (expected 2 order records + Offline '@@ >0'): %#v", recs)
	}
}
