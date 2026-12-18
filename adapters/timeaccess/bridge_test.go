package TimeAccess

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/sim"
)

func TestParseBooking(t *testing.T) {
	t.Parallel()
	layout := DefaultBookingLayout()

	// 1-based positions:
	// 1-2: "@@" | 3: " " | 4-5: "B1" | 6: " " | 7-16: "2612180830" | 17: "0" | 18-24: "0000001" | 25-26: "00" | 27-31: "00113"
	timeRec := "@@ B1 2612180830000000010000113"
	got, err := ParseBooking(timeRec, layout, time.UTC)
	if err != nil {
		t.Fatalf("ParseBooking time: %v", err)
	}
	if got.Kind != BookingKindTime || got.Code != "B1" || got.BadgeID != "00113" || got.CompanyID != "0000001" || got.GID != 0 || got.DID != 0 {
		t.Fatalf("unexpected time booking: %+v", got)
	}
	if got.Timestamp.Year() != 2026 || got.Timestamp.Month() != 12 || got.Timestamp.Day() != 18 || got.Timestamp.Hour() != 8 || got.Timestamp.Minute() != 30 {
		t.Fatalf("unexpected timestamp: %v", got.Timestamp)
	}

	accessRec := "A@ A0 2612181903000000010000402"
	gotAcc, err := ParseBooking(accessRec, layout, time.UTC)
	if err != nil {
		t.Fatalf("ParseBooking access: %v", err)
	}
	if gotAcc.Kind != BookingKindAccess || gotAcc.TerminalIdx != 256 || gotAcc.BadgeID != "00402" {
		t.Fatalf("unexpected access booking: %+v", gotAcc)
	}

	statusRec := "A@0SV12612181903666-00-X-001Build 2005.10.10"
	gotSt, err := ParseBooking(statusRec, layout, time.UTC)
	if err != nil {
		t.Fatalf("ParseBooking status: %v", err)
	}
	if gotSt.Kind != BookingKindStatus {
		t.Fatalf("expected status kind, got %+v", gotSt)
	}
}

func sampleStore() *MemoryStore {
	s := NewMemoryStore()
	s.Terminals = []Terminal{
		{Index: 0, Name: "SiteA-AC-0000", Line: "@", Number: "@", Type: "9290 AC", Active: true, AccessEnabled: true, Com: "Netz"},
	}
	s.Employees = []Employee{
		{CompanyID: 1, EmployeeNo: 100, BadgeID: "113", SequenceNo: "01", AccessGroup: "1", Active: true},
		{CompanyID: 1, EmployeeNo: 101, BadgeID: "402", SequenceNo: "00", AccessGroup: "0", Active: false, DeletedBadge: true},
	}
	s.AccessRules = []AccessRule{
		{GroupID: 1, GroupCode: "1", TerminalIdx: 0, FromHHMM: "06:00", ToHHMM: "22:00", DayMask: "1111100"},
	}
	return s
}

func testSekiConfig(tmpDir, pushTarget, helperListen string) config.Config {
	return config.Config{
		ClientName:   "EXAMPLE",
		StreamName:   "STREAM01",
		HostIP:       "127.0.0.1",
		UDPListen:    "127.0.0.1:0",
		HelperListen: helperListen,
		DataDir:      tmpDir,
		StagingDir:   tmpDir,
		ShutdownMode: config.ShutdownModeOffline,
		AppPush: config.AppPushConfig{
			Enabled:         pushTarget != "",
			TargetAddr:      pushTarget,
			RequireACK:      true,
			WireEncoding:    config.WireEncodingUTF16BE,
			Blacklist:       []string{"X", "S", "Y", ">"},
			LineSeparator:   "\r\n",
			SpoolFile:       "stream01.booking",
			ReconnectDelay:  config.Duration(50 * time.Millisecond),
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
}

// TestBridgeInMemoryEndToEnd verifies zero-file, zero-TCP (:3001/:3005) operation:
// sim.Terminal <-> embedded seki.Daemon <-> TimeAccess.Bridge <-> MemoryStore.
func TestBridgeInMemoryEndToEnd(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store := sampleStore()

	sekiCfg := testSekiConfig(tmpDir, "", "")
	cfg := DefaultConfig(ModeInMemory)
	cfg.Seki = &sekiCfg
	cfg.AuditDir = tmpDir
	cfg.PollFlagsInterval = config.Duration(50 * time.Millisecond)
	cfg.BadgeQueueInterval = config.Duration(100 * time.Millisecond)
	cfg.OrderPollTimeout = config.Duration(5 * time.Second)

	bridge, err := NewBridge(cfg, store, nil, logger)
	if err != nil {
		t.Fatalf("NewBridge: %v", err)
	}
	if err := bridge.Start(ctx); err != nil {
		t.Fatalf("bridge.Start: %v", err)
	}
	defer bridge.Stop(context.Background())

	inmem := bridge.Transport().(*InMemoryTransport)
	term, err := sim.NewTerminal("127.0.0.1:0", inmem.Daemon().UDPAddr().String(), logger)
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

	// 1. Live booking from terminal -> in-memory BookingSink -> MemoryStore.
	swipe := "@@ B1 2612180830000000010000113"
	if _, err := term.SendBooking(swipe); err != nil {
		t.Fatalf("SendBooking: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		return len(store.RecordedBookings()) == 1
	}, "in-memory booking persisted")

	got := store.RecordedBookings()[0]
	if got.BadgeID != "00113" || got.Code != "B1" {
		t.Fatalf("unexpected persisted booking: %+v", got)
	}

	// 2. Full provisioning sync in-memory -> DataEleven records delivered to sim.Terminal.
	if err := bridge.SyncNow(ctx, nil); err != nil {
		t.Fatalf("SyncNow: %v", err)
	}
	_, recs, _, _ := term.Snapshot()
	joined := strings.Join(recs, "\n")
	for _, want := range []string{"@@ Y0001130101", "@@ Y100402", "@@ >9", "@@ >3p01060022001111100"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected terminal to receive %q, got:\n%s", want, joined)
		}
	}

	// Verify zero SEND.REC file was staged on disk in in-memory mode.
	if _, err := os.Stat(filepath.Join(tmpDir, "SEND.REC")); err == nil {
		t.Fatal("in-memory mode should not stage SEND.REC on disk")
	}
}

// TestBridgeNetworkEndToEnd verifies file + UTF-16BE TCP (:3001 & :3005) operation:
// sim.Terminal <-> standalone seki.Daemon <-> UTF-16BE TCP + StagingDir <-> TimeAccess.Bridge.
func TestBridgeNetworkEndToEnd(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	stagingDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store := sampleStore()

	// Start TimeAccess NetworkTransport first so we know its ephemeral :3005 port.
	netCfg := DefaultConfig(ModeNetwork)
	netCfg.HelperAddr = "127.0.0.1:1" // replaced once standalone seki starts
	netCfg.BookingListen = "127.0.0.1:0"
	netCfg.StagingDir = stagingDir
	netCfg.AuditDir = stagingDir
	netCfg.Streams = []string{"STREAM01"}
	netCfg.PollFlagsInterval = config.Duration(50 * time.Millisecond)
	netCfg.BadgeQueueInterval = config.Duration(50 * time.Millisecond)
	netCfg.OrderPollTimeout = config.Duration(5 * time.Second)

	nt := NewNetworkTransport(netCfg, logger)
	bridge, err := NewBridge(netCfg, store, nt, logger)
	if err != nil {
		t.Fatalf("NewBridge network: %v", err)
	}
	if err := bridge.Start(ctx); err != nil {
		t.Fatalf("bridge.Start network: %v", err)
	}
	defer bridge.Stop(context.Background())

	// Start standalone seki.Daemon pointing its :3005 AppPush at NetworkTransport's listener.
	sekiDir := t.TempDir()
	sekiCfg := testSekiConfig(sekiDir, nt.BookingAddr().String(), "127.0.0.1:0")
	sekiCfg.StagingDir = stagingDir

	daemon, err := seki.New(sekiCfg, seki.WithLogger(logger))
	if err != nil {
		t.Fatalf("seki.New: %v", err)
	}
	if err := daemon.Start(ctx); err != nil {
		t.Fatalf("daemon.Start: %v", err)
	}
	defer daemon.Stop(context.Background())

	// Wire NetworkTransport's HelperAddr to standalone daemon's bound :3001 port.
	nt.cfg.HelperAddr = daemon.HelperAddr().String()

	term, err := sim.NewTerminal("127.0.0.1:0", daemon.UDPAddr().String(), logger)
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

	// 1. Live booking: terminal -> standalone seki -> UTF-16BE TCP :3005 -> NetworkTransport -> MemoryStore.
	swipe := "@@ A0 2612181905000000010000113"
	if _, err := term.SendBooking(swipe); err != nil {
		t.Fatalf("SendBooking: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		return len(store.RecordedBookings()) == 1
	}, "network UTF-16BE booking persisted")

	if got := store.RecordedBookings()[0]; got.Kind != BookingKindAccess || got.BadgeID != "00113" {
		t.Fatalf("unexpected network booking: %+v", got)
	}

	// 2. Trigger full sync via SQL FLAGS 5555 -> stages files -> UTF-16BE TCP :3001 -> standalone seki -> sim.Terminal.
	store.mu.Lock()
	store.Flags[flagRegenerateAndSend] = true
	store.mu.Unlock()

	waitFor(t, 5*time.Second, func() bool {
		_, _, okCnt, _ := bridge.Metrics()
		return okCnt >= 1
	}, "FLAGS 5555 network sync completed")

	_, recs, _, _ := term.Snapshot()
	joined := strings.Join(recs, "\n")
	for _, want := range []string{"@@ Y0001130101", "@@ >9", "@@ >3p01060022001111100"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected terminal to receive %q over network mode, got:\n%s", want, joined)
		}
	}
	if _, err := os.Stat(filepath.Join(stagingDir, "Fehler.dat")); err != nil {
		t.Fatalf("expected Fehler.dat to be written in network mode: %v", err)
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}
