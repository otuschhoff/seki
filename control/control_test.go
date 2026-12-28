package control

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/termproto"
)

type fakeDaemon struct {
	cfg    config.Config
	health []termproto.TerminalHealth
	ords   []orders.Order
}

func (f *fakeDaemon) Config() config.Config              { return f.cfg }
func (f *fakeDaemon) Health() []termproto.TerminalHealth { return f.health }
func (f *fakeDaemon) ListOrders() []orders.Order         { return f.ords }
func (f *fakeDaemon) DroppedPackets() uint64             { return 2 }

type fakeDB struct {
	synced bool
}

func (f *fakeDB) DBConfig() DBConfigResponse {
	return DBConfigResponse{
		Configured:  true,
		Mode:        "inmem",
		Driver:      "sqlserver",
		Server:      "sql01.corp.example.com",
		Port:        "1433",
		Database:    "TimeAccess",
		Username:    "timeaccess",
		Encrypt:     "true",
		RedactedDSN: "sqlserver://timeaccess:***@sql01.corp.example.com:1433?database=TimeAccess&encrypt=true",
	}
}

func (f *fakeDB) DBHealth(_ context.Context) DBHealthResponse {
	return DBHealthResponse{
		Configured:      true,
		Reachable:       true,
		LatencyMS:       3.4,
		CheckedAt:       time.Now().UTC(),
		BufferedPending: 0,
		ReplayedTotal:   5,
	}
}

func (f *fakeDB) TriggerSync(_ context.Context) error {
	f.synced = true
	return nil
}

func TestControlServerAndClientRoundTrip(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sock := filepath.Join(t.TempDir(), "sekid.sock")
	cfg := config.DefaultConfig()
	fd := &fakeDaemon{
		cfg: cfg,
		health: []termproto.TerminalHealth{
			{
				Name:          cfg.Terminals[0].Name,
				TerminalID:    cfg.Terminals[0].TerminalID(),
				IP:            cfg.Terminals[0].IP,
				Configured:    true,
				Online:        true,
				PacketsIn:     42,
				PacketsOut:    40,
				BookingsTotal: 7,
			},
		},
	}
	fdb := &fakeDB{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	srv := NewServer(sock, "0.4.0-test", fd, fdb, logger)
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop(context.Background()) }()

	cli := NewClient(sock)
	defer cli.Close()

	ping, err := cli.Ping(ctx)
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if ping.Status != "ok" || ping.Version != "0.4.0-test" || ping.DroppedPackets != 2 {
		t.Fatalf("unexpected ping: %+v", ping)
	}

	terms, err := cli.ListTerminals(ctx)
	if err != nil {
		t.Fatalf("ListTerminals: %v", err)
	}
	if len(terms) != len(cfg.Terminals) || !terms[0].Online || terms[0].BookingsTotal != 7 {
		t.Fatalf("unexpected terminals: len=%d first=%+v", len(terms), terms[0])
	}

	one, err := cli.GetTerminal(ctx, terms[0].TerminalID)
	if err != nil || one.Name != terms[0].Name {
		t.Fatalf("GetTerminal: %+v err=%v", one, err)
	}

	dbCfg, err := cli.DBConfig(ctx)
	if err != nil || !dbCfg.Configured || dbCfg.Database != "TimeAccess" {
		t.Fatalf("DBConfig: %+v err=%v", dbCfg, err)
	}

	dbHealth, err := cli.DBHealth(ctx)
	if err != nil || !dbHealth.Reachable || dbHealth.ReplayedTotal != 5 {
		t.Fatalf("DBHealth: %+v err=%v", dbHealth, err)
	}

	if err := cli.TriggerDBSync(ctx); err != nil || !fdb.synced {
		t.Fatalf("TriggerDBSync: err=%v synced=%v", err, fdb.synced)
	}

	// Stream events: publish one historical event via LogHandler, then one live event.
	hub := srv.EventHub()
	evLogger := slog.New(hub.LogHandler(slog.LevelDebug)).With("component", "termproto")
	evLogger.Debug("ignored debug event")
	evLogger.Info("terminal connected", "tid", "0100")

	streamCtx, streamCancel := context.WithCancel(ctx)
	var gotEvents []Event
	errCh := make(chan error, 1)
	go func() {
		errCh <- cli.StreamEvents(streamCtx, EventStreamOptions{
			History:   10,
			MinLevel:  "info",
			Component: "termproto",
		}, func(ev Event) error {
			gotEvents = append(gotEvents, ev)
			if len(gotEvents) == 1 {
				evLogger.Warn("booking retry", "seq", 42)
			}
			if len(gotEvents) >= 2 {
				streamCancel()
			}
			return nil
		})
	}()

	if serr := <-errCh; serr != nil && !errors.Is(serr, context.Canceled) {
		t.Fatalf("StreamEvents: %v", serr)
	}
	if len(gotEvents) != 2 {
		t.Fatalf("expected 2 filtered events, got %d: %+v", len(gotEvents), gotEvents)
	}
	if gotEvents[0].Message != "terminal connected" || gotEvents[0].Component != "termproto" || gotEvents[1].Message != "booking retry" {
		t.Fatalf("unexpected streamed events: %+v", gotEvents)
	}
}

func TestEventHubRingWraparound(t *testing.T) {
	t.Parallel()
	hub := NewEventHub(3)
	for i := 1; i <= 5; i++ {
		hub.Publish(Event{Message: "ev", Attrs: map[string]any{"n": i}})
	}
	replay, _, unsub, err := hub.Subscribe(10)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	defer unsub()
	if len(replay) != 3 {
		t.Fatalf("expected 3 replayed events, got %d", len(replay))
	}
	if replay[0].Seq != 3 || replay[1].Seq != 4 || replay[2].Seq != 5 {
		t.Fatalf("expected seqs 3,4,5 in FIFO order, got %d,%d,%d", replay[0].Seq, replay[1].Seq, replay[2].Seq)
	}
}

type probeDaemon struct {
	fakeDaemon
	calls atomic.Int32
	gate  chan struct{}
}

func (p *probeDaemon) ProbeTerminal(ctx context.Context, _ string) (uint16, error) {
	p.calls.Add(1)
	select {
	case <-p.gate:
		return termproto.AckStatusOK, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func TestProbeTerminalsCoalescingAndCaseSensitiveAddr(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cfg := config.DefaultConfig()
	cfg.ReadOnly = false
	cfg.Terminals = []config.TerminalConfig{
		{Name: "Upper-A", IP: "10.0.0.1", Port: 30464, GID: 1, DID: 0},  // TermProto addr "A@"
		{Name: "Lower-a", IP: "10.0.0.2", Port: 30464, GID: 33, DID: 0}, // TermProto addr "a@"
	}
	pd := &probeDaemon{gate: make(chan struct{})}
	pd.cfg = cfg
	pd.health = []termproto.TerminalHealth{
		{TerminalID: "0100", ObservedProgram: "751-LIVE", Online: true},
		{TerminalID: "3300", ObservedProgram: "660-LIVE", Online: true},
	}

	sock := filepath.Join(t.TempDir(), "sekid.sock")
	srv := NewServer(sock, "0.5.9-test", pd, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop(context.Background()) }()

	cli := NewClient(sock)
	defer cli.Close()

	// Fire two concurrent probes for the same terminal via different aliases ("A@" and "0100"),
	// plus one for the case-distinct TermProto address "a@" ("3300").
	var wg sync.WaitGroup
	res := make([][]TerminalProbeResult, 3)
	errs := make([]error, 3)
	queries := []string{"A@", "0100", "a@"}
	for i, q := range queries {
		wg.Go(func() {
			res[i], errs[i] = cli.ProbeTerminals(ctx, q)
		})
	}

	// Wait until both distinct terminal probes have entered the gated daemon
	// (plus a brief settle window so the coalesced alias joins the active flight
	// even on slower Windows Named Pipe scheduling).
	deadline := time.Now().Add(3 * time.Second)
	for pd.calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	close(pd.gate)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("probe[%d] (%q) failed: %v", i, queries[i], err)
		}
		if len(res[i]) != 1 || !res[i][0].Reachable {
			t.Fatalf("probe[%d] (%q) unexpected result: %+v", i, queries[i], res[i])
		}
	}
	// "A@" and "0100" must resolve to 0100 (751-LIVE); "a@" must resolve to 3300 (660-LIVE).
	if res[0][0].TerminalID != "0100" || res[0][0].ProgramNumber != "751-LIVE" {
		t.Fatalf("A@ returned wrong terminal: %+v", res[0][0])
	}
	if res[1][0].TerminalID != "0100" {
		t.Fatalf("0100 returned wrong terminal: %+v", res[1][0])
	}
	if res[2][0].TerminalID != "3300" || res[2][0].ProgramNumber != "660-LIVE" {
		t.Fatalf("a@ collided with A@: %+v", res[2][0])
	}
	// 2 distinct terminals -> at most 2 wire probes (A@ + 0100 coalesced into 1).
	if got := pd.calls.Load(); got != 2 {
		t.Fatalf("expected 2 wire probes (A@ and 0100 coalesced), got %d", got)
	}
}

func TestBuildDoorMappingsBidirectional(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	sqlTerms := []timeaccess.Terminal{
		{Index: 1, Name: "Haupteingang", Line: "@", Number: "A", Type: "Tuer", Active: true, AccessEnabled: true},
		{Index: 257, Name: "Serverraum", Line: "A", Number: "A", Type: "Tuer", Active: true, AccessEnabled: true},
		{Index: 900, Name: "Group Row", Line: "Z", Number: "A", Type: "Gruppe", Active: true, AccessEnabled: true},
	}
	doors := BuildDoorMappings(cfg, sqlTerms)
	var foundMain, foundSrv, foundGroup bool
	for _, d := range doors {
		if d.DoorID == "0001" && d.Address == "@A" {
			foundMain = true
			if d.Name != "Haupteingang" || d.ControllerID != "0000" || d.ControllerIP != "192.0.2.101" || d.Source != doorSourceSQLAndConfig {
				t.Fatalf("unexpected 0001 mapping: %+v", d)
			}
		}
		if d.DoorID == "0101" && d.Address == "AA" {
			foundSrv = true
			if d.Name != "Serverraum" || d.ControllerID != "0100" || d.ControllerIP != "192.0.2.102" || d.Source != doorSourceSQLAndConfig {
				t.Fatalf("unexpected 0101 mapping: %+v", d)
			}
		}
		if d.Name == "Group Row" {
			foundGroup = true
		}
	}
	if !foundMain || !foundSrv || foundGroup {
		t.Fatalf("foundMain=%v foundSrv=%v foundGroup=%v", foundMain, foundSrv, foundGroup)
	}

	// Standalone terminal (GID=3, DID=1, DeviceRange=0..0) must not emit a phantom DID=0 door (0300).
	standaloneCfg := config.Config{
		Terminals: []config.TerminalConfig{
			{Name: "SiteB-Term", IP: "198.51.100.11", Port: 30464, GID: 3, DID: 1},
		},
	}
	standaloneDoors := BuildDoorMappings(standaloneCfg, nil)
	if len(standaloneDoors) != 1 || standaloneDoors[0].DoorID != "0301" {
		t.Fatalf("expected only door 0301 for standalone terminal, got %+v", standaloneDoors)
	}
}
