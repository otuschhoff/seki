package control

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/recorder"
	"github.com/otuschhoff/seki/termproto"
)

type fullFakeDaemon struct {
	fakeDaemon
	rec   *recorder.Recorder
	audit *audit.Trail
}

func (f *fullFakeDaemon) Recorder() *recorder.Recorder { return f.rec }
func (f *fullFakeDaemon) AuditTrail() *audit.Trail     { return f.audit }

type fullFakeDB struct {
	fakeDB
	badgeCalls atomic.Int32
	panicNext  atomic.Bool
	gate       chan struct{}
	badges     []timeaccess.BadgeDirectoryEntry
	sqlTerms   []timeaccess.Terminal
	groups     []timeaccess.AccessGroup
	rules      []timeaccess.AccessRule
}

func (f *fullFakeDB) ListBadges(_ context.Context) ([]timeaccess.BadgeDirectoryEntry, error) {
	if f.panicNext.Swap(false) {
		panic("simulated DB panic")
	}
	f.badgeCalls.Add(1)
	if f.gate != nil {
		<-f.gate
	}
	return f.badges, nil
}

func (f *fullFakeDB) ListSQLTerminals(_ context.Context) ([]timeaccess.Terminal, error) {
	return f.sqlTerms, nil
}

func (f *fullFakeDB) ListAccessGroups(_ context.Context) ([]timeaccess.AccessGroup, error) {
	return f.groups, nil
}

func (f *fullFakeDB) ListAccessRules(_ context.Context) ([]timeaccess.AccessRule, error) {
	return f.rules, nil
}

// TestControlIPCFullSurfaceAndCoalescing verifies reload endpoints, DB read
// coalescing + cache invalidation + panic recovery, recording/audit IPC
// endpoints, door/group matching helpers, and EventHub WithGroup/replay.
func TestControlIPCFullSurfaceAndCoalescing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	rec, err := recorder.New(filepath.Join(dir, "rec"), true, 64*1024, 8*1024, logger)
	if err != nil {
		t.Fatalf("recorder.New: %v", err)
	}
	defer func() { _ = rec.Close() }()

	tr, err := audit.New(filepath.Join(dir, "audit"), true, true, audit.DefaultMaxBytes, logger)
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	defer func() { _ = tr.Close() }()
	tr.RecordConfigChange("0000", "Ctrl", "@@", "@@ Y0000011300410", "ok", nil)
	tr.RecordTerminalEvent(time.Now().UTC(), "0000", "127.0.0.1", 1, "@A0A01261227210000000000012345")

	cfg := config.DefaultConfig()
	disabled := true
	cfg.Doors = []config.DoorConfig{{GID: 0, DID: 1, Name: "Server Room Override"}}
	cfg.AccessGroups = []config.AccessGroupConfig{{ID: 2, Code: "02", Name: "DisabledCfg", Disabled: &disabled}}
	cfg.AccessRules = []config.AccessRuleConfig{{GroupID: 1, Door: "0001", FromHHMM: "08:00", ToHHMM: "18:00", DayMask: config.DayMaskWeekdays}}

	fd := &fullFakeDaemon{rec: rec, audit: tr}
	fd.cfg = cfg
	fd.ords = []orders.Order{{ID: "ORDER_20261227210000001", State: orders.StateFinishedOK}}
	fdb := &fullFakeDB{
		gate: make(chan struct{}),
		badges: []timeaccess.BadgeDirectoryEntry{
			{BadgeID: "00113", DisplayName: "Alice", AccessGroup: "1", Active: true},
		},
		sqlTerms: []timeaccess.Terminal{
			{Index: 1, Name: "Main Entry", Type: "Sub", Active: true, AccessEnabled: true},
		},
		groups: []timeaccess.AccessGroup{
			{ID: 1, Code: "01", Name: "Engineering"},
		},
		rules: []timeaccess.AccessRule{
			{RuleID: 10, GroupID: 1, TerminalIdx: 0, SubReader: "1000000000000000", FromHHMM: "00:00", ToHHMM: "23:59", DayMask: config.DayMaskAll},
		},
	}

	sock := filepath.Join(dir, "sekid.sock")
	srv := NewServer(sock, "0.5.25-test", fd, fdb, logger)
	if srv.Endpoint() != sock {
		t.Fatalf("Endpoint() = %q, want %q", srv.Endpoint(), sock)
	}
	hub := NewEventHub(16)
	srv.SetEventHub(hub)

	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop(context.Background()) }()

	cli := NewClient(sock)
	defer cli.Close()
	if cli.Endpoint() != sock {
		t.Fatalf("Client.Endpoint() = %q", cli.Endpoint())
	}

	// 1. Unconfigured reloaders return 501 apiError cleanly.
	if _, err := cli.ReloadTerminals(t.Context()); err == nil || !strings.Contains(err.Error(), "501") {
		t.Fatalf("expected 501 when terminal reloader unset, got %v", err)
	}

	// 2. Wire reloaders and verify 200 responses.
	srv.SetTerminalReloader(func(context.Context) (TerminalReloadResponse, error) {
		return TerminalReloadResponse{Added: 1, Total: 5}, nil
	})
	srv.SetDoorReloader(func(context.Context) (DoorReloadResponse, error) {
		return DoorReloadResponse{Updated: 1, Total: 1}, nil
	})
	srv.SetGroupReloader(func(context.Context) (GroupReloadResponse, error) {
		return GroupReloadResponse{Added: 1, Total: 2}, nil
	})
	if r, err := cli.ReloadTerminals(t.Context()); err != nil || r.Added != 1 {
		t.Fatalf("ReloadTerminals = (%+v, %v)", r, err)
	}
	if r, err := cli.ReloadDoors(t.Context()); err != nil || r.Updated != 1 {
		t.Fatalf("ReloadDoors = (%+v, %v)", r, err)
	}
	if r, err := cli.ReloadGroups(t.Context()); err != nil || r.Total != 2 {
		t.Fatalf("ReloadGroups = (%+v, %v)", r, err)
	}

	// 3. Coalesced DB reads: 3 concurrent ListBadges calls trigger only 1 backend SQL call.
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			_, _ = cli.ListBadges(t.Context())
		})
	}
	time.Sleep(40 * time.Millisecond)
	close(fdb.gate)
	wg.Wait()
	if got := fdb.badgeCalls.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced ListBadges call, got %d", got)
	}

	// 4. ListOrders, ListDoors (with MatchDoor/MatchDoorController), ListGroups (with FindAccessGroup).
	ords, err := cli.ListOrders(t.Context())
	if err != nil || len(ords.Orders) != 1 {
		t.Fatalf("ListOrders = (%+v, %v)", ords, err)
	}
	doors, err := cli.ListDoors(t.Context())
	if err != nil || len(doors) == 0 {
		t.Fatalf("ListDoors = (%+v, %v)", doors, err)
	}
	var foundOverride bool
	for _, d := range doors {
		if MatchDoor(d, "Server Room Override") && MatchDoorController(d, "0000") {
			foundOverride = true
		}
	}
	if !foundOverride {
		t.Fatalf("expected overridden door matching controller 0000 in %+v", doors)
	}
	groups, err := cli.ListGroups(t.Context())
	if err != nil || len(groups) < 2 {
		t.Fatalf("ListGroups = (%+v, %v)", groups, err)
	}
	engGrp, ok := FindAccessGroup(groups, "Engineering")
	if !ok || !MatchAccessGroup(*engGrp, "01") || engGrp.State != AccessGroupStateActive {
		t.Fatalf("FindAccessGroup(Engineering) = (%+v, %v)", engGrp, ok)
	}
	disGrp, ok := FindAccessGroup(groups, "2")
	if !ok || disGrp.State != AccessGroupStateDisabled {
		t.Fatalf("FindAccessGroup(2) = (%+v, %v)", disGrp, ok)
	}

	// 5. Recording & Audit IPC endpoints.
	if st, err := cli.RecordingStatus(t.Context()); err != nil || !st.Enabled {
		t.Fatalf("RecordingStatus = (%+v, %v)", st, err)
	}
	off := false
	if st, err := cli.SetRecordingConfig(t.Context(), RecordingConfigRequest{Enabled: &off}); err != nil || st.Enabled {
		t.Fatalf("SetRecordingConfig = (%+v, %v)", st, err)
	}
	if _, err := cli.RecordingFiles(t.Context()); err != nil {
		t.Fatalf("RecordingFiles: %v", err)
	}
	if _, err := cli.RecordingEntries(t.Context(), "", 10, ""); err != nil {
		t.Fatalf("RecordingEntries: %v", err)
	}
	if st, err := cli.AuditStatus(t.Context()); err != nil || !st.ConfigEnabled {
		t.Fatalf("AuditStatus = (%+v, %v)", st, err)
	}
	if _, err := cli.SetAuditConfig(t.Context(), AuditConfigRequest{}); err != nil {
		t.Fatalf("SetAuditConfig: %v", err)
	}
	if files, err := cli.AuditFiles(t.Context(), ""); err != nil || len(files) != 2 {
		t.Fatalf("AuditFiles = (%+v, %v)", files, err)
	}
	if entries, err := cli.AuditConfigEntries(t.Context(), "", 10, "0000", "113", "badge_authorize"); err != nil || len(entries) != 1 {
		t.Fatalf("AuditConfigEntries = (%+v, %v)", entries, err)
	}
	if entries, err := cli.AuditTerminalEntries(t.Context(), "", 10, "0000", "12345", "access_booking"); err != nil || len(entries) != 1 {
		t.Fatalf("AuditTerminalEntries = (%+v, %v)", entries, err)
	}

	// 6. EventHub WithGroup + grouped attr flattening.
	groupedLogger := slog.New(hub.LogHandler(slog.LevelDebug)).With("component", "test").WithGroup("net")
	groupedLogger.WarnContext(t.Context(), "grouped log", "port", 30464, slog.Group("peer", "ip", "10.0.0.1"))
	replay, _, unsub, err := hub.Subscribe(10)
	if err != nil || len(replay) == 0 {
		t.Fatalf("EventHub.Subscribe = (%d, %v)", len(replay), err)
	}
	unsub()
	last := replay[len(replay)-1]
	if last.Component != "test" || last.Attrs["net.port"] != int64(30464) || last.Attrs["net.peer.ip"] != "10.0.0.1" {
		t.Fatalf("unexpected grouped event: %+v", last)
	}

	// 7. recoverMiddleware converts handler panics into 500 JSON apiError cleanly.
	panicHandler := srv.recoverMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("handler boom")
	}))
	recW := httptest.NewRecorder()
	panicHandler.ServeHTTP(recW, httptest.NewRequest(http.MethodGet, "/panic", nil))
	if recW.Code != http.StatusInternalServerError || !strings.Contains(recW.Body.String(), "internal server error") {
		t.Fatalf("recoverMiddleware response = (%d, %q)", recW.Code, recW.Body.String())
	}

	// 8. Coalesced DB panic recovery after cache invalidation.
	srv.invalidateDBReadCache()
	fdb.panicNext.Store(true)
	if _, err := cli.ListBadges(t.Context()); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("expected recovered panic error from ListBadges, got %v", err)
	}
}

type resetStubDaemon struct {
	fakeDaemon
	resetAddrs []string
}

func (r *resetStubDaemon) ResetTerminal(_ context.Context, addr string) error {
	r.resetAddrs = append(r.resetAddrs, addr)
	return nil
}

func TestResetTerminalIPCEndpoint(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Terminals = []config.TerminalConfig{
		{Name: "ActiveCtrl", IP: "192.0.2.101", Port: 30464, GID: 0, DID: 0},
		{Name: "DisabledCtrl", IP: "192.0.2.102", Port: 30464, GID: 1, DID: 0, Disabled: true},
	}
	d := &resetStubDaemon{}
	d.cfg = cfg
	sock := filepath.Join(t.TempDir(), "reset.sock")
	srv := NewServer(sock, "test", d, nil, nil)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = srv.Stop(t.Context()) }()

	cli := NewClient(sock)
	defer cli.Close()

	res, err := cli.ResetTerminal(t.Context(), "0000")
	if err != nil || !res.ResetSent || res.ReadOnly || res.Address != "@@" || len(d.resetAddrs) != 1 || d.resetAddrs[0] != "@@" {
		t.Fatalf("ResetTerminal(0000) = (%+v, %v) addrs=%v", res, err, d.resetAddrs)
	}
	if _, err := cli.ResetTerminal(t.Context(), "DisabledCtrl"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled conflict error, got %v", err)
	}
	if _, err := cli.ResetTerminal(t.Context(), "nonexistent"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not found error, got %v", err)
	}
}

func TestRuntimeConfigEndpointsStrictJSONAndSizeLimit(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rec, err := recorder.New(tmp, false, 1<<20, 64<<10, logger)
	if err != nil {
		t.Fatalf("recorder.New: %v", err)
	}
	defer func() { _ = rec.Close() }()
	aud, err := audit.New(tmp, false, false, 1<<20, logger)
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	defer func() { _ = aud.Close() }()

	d := &fullFakeDaemon{rec: rec, audit: aud}
	d.cfg = config.DefaultConfig()
	srv := NewServer(filepath.Join(tmp, "strict.sock"), "test", d, nil, logger)

	cases := []struct {
		name       string
		handler    func(http.ResponseWriter, *http.Request)
		path       string
		body       string
		wantStatus int
	}{
		{
			name:       "recording trailing garbage rejected",
			handler:    srv.handleRecordingConfig,
			path:       "/v1/recording/config",
			body:       `{"enabled":false} trailing`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "recording second JSON object rejected",
			handler:    srv.handleRecordingConfig,
			path:       "/v1/recording/config",
			body:       `{"enabled":false}{"enabled":true}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "recording unknown field rejected",
			handler:    srv.handleRecordingConfig,
			path:       "/v1/recording/config",
			body:       `{"enabled":false,"unknown_field":1}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "recording oversized body returns 413",
			handler:    srv.handleRecordingConfig,
			path:       "/v1/recording/config",
			body:       `{"enabled":false}` + strings.Repeat(" ", maxConfigReqBytes+64),
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name:       "audit trailing garbage rejected",
			handler:    srv.handleAuditConfig,
			path:       "/v1/audit/config",
			body:       `{"config_enabled":false} garbage`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "audit oversized body returns 413",
			handler:    srv.handleAuditConfig,
			path:       "/v1/audit/config",
			body:       `{"config_enabled":false}` + strings.Repeat(" ", maxConfigReqBytes+64),
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name:       "valid recording JSON succeeds",
			handler:    srv.handleRecordingConfig,
			path:       "/v1/recording/config",
			body:       `{"enabled":false}`,
			wantStatus: http.StatusOK,
		},
	}

	for _, tc := range cases {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.path, strings.NewReader(tc.body))
		rr := httptest.NewRecorder()
		tc.handler(rr, req)
		if rr.Code != tc.wantStatus {
			t.Errorf("%s: status = %d, want %d (body=%q)", tc.name, rr.Code, tc.wantStatus, rr.Body.String())
		}
	}
}

type panickingHealthDaemon struct {
	fakeDaemon
}

func (p *panickingHealthDaemon) Health() []termproto.TerminalHealth {
	panic("simulated daemon health panic")
}

func TestProbeWavePanicReturnsHTTP500AndCleanupPreservesRegularFile(t *testing.T) {
	t.Parallel()

	// 1. A panic inside executeProbeWave must return HTTP 500 (never silent 200 OK).
	tmp := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := &panickingHealthDaemon{}
	d.cfg = config.DefaultConfig()
	srv := NewServer(filepath.Join(tmp, "panic.sock"), "test", d, nil, logger)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/terminals/probe", nil)
	rr := httptest.NewRecorder()
	srv.handleProbeTerminals(rr, req)
	if rr.Code != http.StatusInternalServerError || !strings.Contains(rr.Body.String(), "internal probe panic") {
		t.Fatalf("panicking probe wave = (%d, %q), want 500 with internal probe panic", rr.Code, rr.Body.String())
	}

	// 2. cleanupIPC must never unlink a regular file.
	regFile := filepath.Join(tmp, "important.dat")
	if err := os.WriteFile(regFile, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write regular file: %v", err)
	}
	cleanupIPC(regFile)
	if _, err := os.Stat(regFile); err != nil {
		t.Fatalf("cleanupIPC unexpectedly deleted regular file: %v", err)
	}
}
