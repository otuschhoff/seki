package timeaccess

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/internal/fsutil"
	"github.com/otuschhoff/seki/sim"
)

func TestParseBooking(t *testing.T) {
	t.Parallel()
	layout := DefaultBookingLayout()

	// Exact 30-byte live wire format (1-based positions):
	// 1-2: "@@" | 3: "0" | 4-5: "B1" | 6: "1" | 7-16: "2612180830" | 17: "0" | 18-24: "02001>?" | 25: "6" | 26-30: "00113"
	timeRec := "@@0B112612180830002001>?600113"
	got, err := ParseBooking(timeRec, layout, time.UTC)
	if err != nil {
		t.Fatalf("ParseBooking time: %v", err)
	}
	if got.Kind != BookingKindTime || got.Code != "B1" || got.BadgeID != "00113" || got.CompanyID != "02001>?" || got.GID != 0 || got.DID != 0 {
		t.Fatalf("unexpected time booking: %+v", got)
	}
	if got.Timestamp.Year() != 2026 || got.Timestamp.Month() != 12 || got.Timestamp.Day() != 18 || got.Timestamp.Hour() != 8 || got.Timestamp.Minute() != 30 {
		t.Fatalf("unexpected timestamp: %v", got.Timestamp)
	}

	accessRec := "A@0A012612181903002001>?600402"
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
// sim.Terminal <-> embedded seki.Daemon <-> timeaccess.Bridge <-> MemoryStore.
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

	inmem, ok := bridge.Transport().(*InMemoryTransport)
	if !ok {
		t.Fatalf("expected *InMemoryTransport, got %T", bridge.Transport())
	}
	udpAddr := inmem.Daemon().UDPAddr()
	if udpAddr == nil {
		t.Fatal("inmem UDPAddr returned nil")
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

	// 1. Live booking from terminal -> in-memory BookingSink -> MemoryStore.
	swipe := "@@0B112612180830002001>?600113"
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
	for _, want := range []string{"@@ Y0000011300401FFFFFFFF00", "@@ Y10000402", "@@ Y9", "@@ >9", "@@ >3p0106002200F800000000"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected terminal to receive %q, got:\n%s", want, joined)
		}
	}

	// Verify zero LegacyBridge staging, order-store, or apppush spool files were created in direct native mode.
	for _, forbidden := range []string{"SEND.REC", "PARA.rec", "orders.json", "stream01.booking"} {
		if _, err := os.Stat(filepath.Join(tmpDir, forbidden)); err == nil {
			t.Fatalf("direct native in-memory mode should not write %s on disk", forbidden)
		}
	}
	// Verify sub-terminal commit "@A Y9" was also dispatched on full sync.
	if !strings.Contains(joined, "@A Y9") {
		t.Fatalf("expected RS-485 sub-terminal commit @A Y9, got:\n%s", joined)
	}
}

// TestBridgeNetworkEndToEnd verifies file + UTF-16BE TCP (:3001 & :3005) operation:
// sim.Terminal <-> standalone seki.Daemon <-> UTF-16BE TCP + StagingDir <-> timeaccess.Bridge.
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
	bookingAddr := nt.BookingAddr()
	if bookingAddr == nil {
		t.Fatal("BookingAddr returned nil")
	}
	sekiCfg := testSekiConfig(sekiDir, bookingAddr.String(), "127.0.0.1:0")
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
	helperAddr := daemon.HelperAddr()
	if helperAddr == nil {
		t.Fatal("HelperAddr returned nil")
	}
	nt.cfg.HelperAddr = helperAddr.String()

	daemonUDP := daemon.UDPAddr()
	if daemonUDP == nil {
		t.Fatal("daemon UDPAddr returned nil")
	}
	term, err := sim.NewTerminal("127.0.0.1:0", daemonUDP.String(), logger)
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
	swipe := "@@0A012612181905002001>?600113"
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
	for _, want := range []string{"@@ Y0000011300401FFFFFFFF00", "@@ >9", "@@ >3p0106002200F800000000"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected terminal to receive %q over network mode, got:\n%s", want, joined)
		}
	}
	if _, err := os.Stat(filepath.Join(stagingDir, "Fehler.dat")); err != nil {
		t.Fatalf("expected Fehler.dat to be written in network mode: %v", err)
	}
}

func TestNetworkTransportPositionalControlMatching(t *testing.T) {
	t.Parallel()

	nt := NewNetworkTransport(DefaultConfig(ModeNetwork), slog.New(slog.NewTextHandler(io.Discard, nil)))
	var delivered []string
	onBook := func(_ context.Context, raw string) error {
		delivered = append(delivered, raw)
		return nil
	}

	// Control frames are matched positionally (never forwarded to onBook).
	for _, ctrl := range []string{"", "<-c EXAMPLE -s STREAM01>", "@@0S7123456"} {
		clientConn, serverConn := net.Pipe()
		go func() {
			_, _ = io.Copy(io.Discard, clientConn)
		}()
		keepOpen := nt.handleBookingLine(t.Context(), serverConn, ctrl, onBook)
		_ = serverConn.Close()
		_ = clientConn.Close()
		if !keepOpen {
			t.Fatalf("control frame %q unexpectedly closed connection", ctrl)
		}
	}
	// Disconnect frame closes connection cleanly without invoking onBook.
	{
		clientConn, serverConn := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, clientConn) }()
		keepOpen := nt.handleBookingLine(t.Context(), serverConn, "<-e>", onBook)
		_ = serverConn.Close()
		_ = clientConn.Close()
		if keepOpen {
			t.Fatal("disconnect frame <-e> should close connection")
		}
	}
	if len(delivered) != 0 {
		t.Fatalf("control frames unexpectedly delivered as bookings: %v", delivered)
	}

	// Real bookings containing "0S7", "<-c", or "<-e" inside the payload MUST NOT be dropped.
	realBookings := []string{
		"@@0A0126121819050020010S70113",
		"@@0B112612181905002001<-c0113",
		"@@0B112612181905002001<-e0113",
	}
	for _, rec := range realBookings {
		clientConn, serverConn := net.Pipe()
		go func() { _, _ = io.Copy(io.Discard, clientConn) }()
		keepOpen := nt.handleBookingLine(t.Context(), serverConn, rec, onBook)
		_ = serverConn.Close()
		_ = clientConn.Close()
		if !keepOpen {
			t.Fatalf("real booking %q unexpectedly closed connection", rec)
		}
	}
	if len(delivered) != len(realBookings) {
		t.Fatalf("delivered %d bookings (%v), want %d", len(delivered), delivered, len(realBookings))
	}
}

func TestInMemoryTransportDefaultsTimeoutAndClearsDaemonOnStop(t *testing.T) {
	t.Parallel()

	sekiCfg := testSekiConfig(t.TempDir(), "", "")
	cfg := Config{Mode: ModeInMemory, Seki: &sekiCfg} // intentionally zero OrderPollTimeout
	tr := NewInMemoryTransport(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if tr.pollTimeout != defaultOrderPollTO {
		t.Fatalf("pollTimeout = %v, want default %v", tr.pollTimeout, defaultOrderPollTO)
	}
	if err := tr.Start(t.Context(), nil); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if tr.Daemon() == nil {
		t.Fatal("expected non-nil Daemon after Start")
	}
	if err := tr.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if tr.Daemon() != nil {
		t.Fatal("expected Daemon() == nil after Stop")
	}
	if err := tr.BroadcastCommit(t.Context()); err == nil || !strings.Contains(err.Error(), "not started") {
		t.Fatalf("expected 'not started' error after Stop, got %v", err)
	}
}

func TestBridgeReadOnlySuppressesSQLPollingAndSync(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	store := sampleStore()
	store.mu.Lock()
	store.Flags[flagRegenerateAndSend] = true
	store.BadgeQueue = append(store.BadgeQueue, BadgeQueueItem{CompanyID: 1, EmployeeNo: 100})
	store.mu.Unlock()

	sekiCfg := testSekiConfig(t.TempDir(), "", "")
	sekiCfg.ReadOnly = true
	cfg := DefaultConfig(ModeInMemory)
	cfg.Seki = &sekiCfg
	cfg.PollFlagsInterval = config.Duration(20 * time.Millisecond)
	cfg.BadgeQueueInterval = config.Duration(20 * time.Millisecond)

	tr := NewInMemoryTransport(cfg, logger, seki.WithReadOnly(true))
	bridge, err := NewBridge(cfg, store, tr, logger)
	if err != nil {
		t.Fatalf("NewBridge: %v", err)
	}
	if err := bridge.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = bridge.Stop(context.Background()) }()

	// Give what would have been several poll ticks; SQL flags & badge queue MUST remain untouched.
	time.Sleep(80 * time.Millisecond)
	store.mu.Lock()
	flagStillSet := store.Flags[flagRegenerateAndSend]
	queueLen := len(store.BadgeQueue)
	store.mu.Unlock()
	if !flagStillSet || queueLen != 1 {
		t.Fatalf("read-only bridge mutated SQL state: flagStillSet=%v queueLen=%d", flagStillSet, queueLen)
	}
	if err := bridge.SyncNow(t.Context(), nil); err == nil {
		t.Fatal("expected SyncNow to fail closed in read-only mode")
	}
}

func TestNetworkTransportIdempotentStartAndConcurrentStop(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig(ModeNetwork)
	cfg.StagingDir = t.TempDir()
	cfg.BookingListen = "127.0.0.1:0"
	nt := NewNetworkTransport(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))

	if err := nt.Start(t.Context(), nil); err != nil {
		t.Fatalf("first Start: %v", err)
	}
	addr1 := nt.BookingAddr()
	if addr1 == nil {
		t.Fatal("expected non-nil BookingAddr after Start")
	}
	// Second Start while running must be an idempotent no-op keeping the same listener.
	if err := nt.Start(t.Context(), nil); err != nil {
		t.Fatalf("second Start: %v", err)
	}
	if addr2 := nt.BookingAddr(); addr2 == nil || addr2.String() != addr1.String() {
		t.Fatalf("second Start replaced listener: got %v, want %v", addr2, addr1)
	}
	if err := nt.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if nt.BookingAddr() != nil {
		t.Fatal("expected nil BookingAddr after Stop")
	}

	// Concurrent Start/Stop cycles must never race WaitGroup.Add against WaitGroup.Wait.
	for range 6 {
		nt2 := NewNetworkTransport(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		done := make(chan struct{})
		go func() {
			_ = nt2.Start(t.Context(), nil)
			close(done)
		}()
		_ = nt2.Stop(t.Context())
		<-done
		_ = nt2.Stop(t.Context())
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

func TestMarshalHelperCmdWindowsPath(t *testing.T) {
	t.Parallel()
	winPath := `C:\ProgramData\TimeAccess\R&D\SEND.REC`
	out, err := marshalHelperCmd(helperCmdXML{
		Command: "WriteOrderDirect",
		Client:  "EXAMPLE",
		Stream:  "STREAM01",
		Order: &helperOrderXML{
			Command: "MasterRecordDownload",
			File:    winPath,
		},
	})
	if err != nil {
		t.Fatalf("marshalHelperCmd: %v", err)
	}
	if strings.Contains(out, `\\`) {
		t.Fatalf("backslashes must not be Go-escaped in XML: %s", out)
	}
	// Verify round-trip XML unmarshaling recovers the exact Windows path.
	idx := strings.Index(out, "<HelperCommand")
	var parsed helperCmdXML
	if err := xml.Unmarshal([]byte(out[idx:]), &parsed); err != nil {
		t.Fatalf("xml.Unmarshal: %v\nxml=%s", err, out)
	}
	if parsed.Order == nil || parsed.Order.File != winPath {
		t.Fatalf("round-trip File mismatch: got %+v, want %q", parsed.Order, winPath)
	}
}

func TestReadUTF16BELineBounds(t *testing.T) {
	t.Parallel()

	// Oversized line without newline must fail rather than allocate unbounded memory.
	oversized := bytes.Repeat([]byte{0x00, 'A'}, maxUTF16LineBytes/2+8)
	if _, err := charset.ReadUTF16BELine(bufio.NewReader(bytes.NewReader(oversized)), maxUTF16LineBytes, maxLeadingNULs, nil); err == nil {
		t.Fatal("expected error for oversized UTF-16BE line")
	}

	// Excessive leading NUL padding must fail.
	nulFlood := bytes.Repeat([]byte{0x00, 0x00}, maxLeadingNULs+2)
	if _, err := charset.ReadUTF16BELine(bufio.NewReader(bytes.NewReader(nulFlood)), maxUTF16LineBytes, maxLeadingNULs, nil); err == nil {
		t.Fatal("expected error for excessive leading NULs")
	}

	// Normal line with 1 leading NUL succeeds.
	valid := append([]byte{0x00, 0x00}, charset.EncodeUTF16BE("OK\r\n")...)
	line, err := charset.ReadUTF16BELine(bufio.NewReader(bytes.NewReader(valid)), maxUTF16LineBytes, maxLeadingNULs, nil)
	if err != nil || line != "OK\r\n" {
		t.Fatalf("unexpected valid line result: %q err=%v", line, err)
	}
}

func TestNetworkTransportACKAfterPersist(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cfg := DefaultConfig(ModeNetwork)
	cfg.BookingListen = "127.0.0.1:0"
	cfg.StagingDir = t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	nt := NewNetworkTransport(cfg, logger)
	if err := nt.Start(ctx, func(context.Context, string) error {
		return errors.New("simulated SQL failure")
	}); err != nil {
		t.Fatalf("nt.Start: %v", err)
	}
	defer nt.Stop(context.Background())

	bAddr := nt.BookingAddr()
	if bAddr == nil {
		t.Fatal("BookingAddr returned nil")
	}
	conn, err := net.DialTimeout("tcp", bAddr.String(), time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	// Handshake should still ACK.
	if _, err := conn.Write(charset.EncodeUTF16BE("<-c EXAMPLE -s STREAM01>\r\n")); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	reply := make([]byte, 16)
	if _, err := io.ReadFull(conn, reply); err != nil {
		t.Fatalf("read handshake reply: %v", err)
	}
	if !bytes.Equal(reply, []byte(bridgeACK16)) {
		t.Fatalf("expected ACK for handshake, got %x", reply)
	}

	// Booking whose handler fails must receive <NAK>, NOT <ACK>.
	if _, err := conn.Write(charset.EncodeUTF16BE("@@ B1 2612180830000000010000113\r\n")); err != nil {
		t.Fatalf("write booking: %v", err)
	}
	if _, err := io.ReadFull(conn, reply); err != nil {
		t.Fatalf("read booking reply: %v", err)
	}
	if !bytes.Equal(reply, []byte(bridgeNAK16)) {
		t.Fatalf("expected NAK when persistence fails, got %x", reply)
	}
}

func TestConfigInvalidTimezone(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig(ModeInMemory)
	cfg.Timezone = "Not/A_Real_Zone"
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected Validate to reject invalid timezone")
	}
}

func TestLoadConfigEnvSQLDSNOverride(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "timeaccess.json")
	cfg := DefaultConfig(ModeNetwork)
	cfg.SQLDSN = "sqlserver://placeholder"
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := fsutil.AtomicWriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("fsutil.AtomicWriteFile: %v", err)
	}
	const wantDSN = "sqlserver://envuser@db.example:1433?database=TimeAccess&encrypt=true"
	t.Setenv(EnvSQLDSN, wantDSN)
	loaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.SQLDSN != wantDSN {
		t.Fatalf("expected env override %q, got %q", wantDSN, loaded.SQLDSN)
	}
}

func TestSafeFloatToIntBounds(t *testing.T) {
	t.Parallel()
	if got, err := safeFloatToInt(12345.0); err != nil || got != 12345 {
		t.Fatalf("safeFloatToInt(12345) = %d, %v", got, err)
	}
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), float64(math.MaxInt32) + 100} {
		if _, err := safeFloatToInt(bad); err == nil {
			t.Fatalf("expected error for %v", bad)
		}
	}
}

func TestDedupBadgeQueue(t *testing.T) {
	t.Parallel()
	in := []BadgeQueueItem{
		{CompanyID: 1, EmployeeNo: 100},
		{CompanyID: 1, EmployeeNo: 101},
		{CompanyID: 1, EmployeeNo: 100},
		{CompanyID: 2, EmployeeNo: 100},
		{CompanyID: 1, EmployeeNo: 101},
	}
	got := dedupBadgeQueue(in)
	if len(got) != 3 {
		t.Fatalf("expected 3 unique items, got %d: %+v", len(got), got)
	}
	if got[0] != (BadgeQueueItem{1, 100}) || got[1] != (BadgeQueueItem{1, 101}) || got[2] != (BadgeQueueItem{2, 100}) {
		t.Fatalf("unexpected dedup order/values: %+v", got)
	}
}
