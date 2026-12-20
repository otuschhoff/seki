package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/recorder"
)

type stubDaemon struct {
	cfg    config.Config
	health []TermProto.TerminalHealth
	rec    *recorder.Recorder
	aud    *audit.Trail
}

func (s *stubDaemon) Config() config.Config            { return s.cfg }
func (s *stubDaemon) Health() []TermProto.TerminalHealth { return s.health }
func (s *stubDaemon) ListOrders() []orders.Order       { return nil }
func (s *stubDaemon) DroppedPackets() uint64           { return 0 }
func (s *stubDaemon) Recorder() *recorder.Recorder     { return s.rec }
func (s *stubDaemon) AuditTrail() *audit.Trail         { return s.aud }

type stubDB struct{}

func (s *stubDB) DBConfig() control.DBConfigResponse {
	return control.DBConfigResponse{
		Configured:  true,
		Mode:        "inmem",
		Driver:      "sqlserver",
		Server:      "sql01.corp.example.com",
		Port:        "1433",
		Database:    "TimeAccess",
		Username:    "TimeAccess",
		Encrypt:     "true",
		RedactedDSN: "sqlserver://TimeAccess:***@sql01.corp.example.com:1433?database=TimeAccess&encrypt=true",
	}
}

func (s *stubDB) DBHealth(_ context.Context) control.DBHealthResponse {
	return control.DBHealthResponse{
		Configured:      true,
		Reachable:       true,
		LatencyMS:       2.5,
		CheckedAt:       time.Now().UTC(),
		BufferedPending: 3,
		ReplayedTotal:   12,
	}
}

func (s *stubDB) TriggerSync(_ context.Context) error { return nil }

func (s *stubDB) ListBadges(_ context.Context) ([]TimeAccess.BadgeDirectoryEntry, error) {
	return []TimeAccess.BadgeDirectoryEntry{
		{
			BadgeID:         "00113",
			CompanyID:       1,
			CompanyName:     "Example Corp",
			EmployeeNo:      1042,
			DisplayName:     "Mustermann",
			FirstName:       "Max",
			LoginName:       "mmuster",
			Email:           "max.mustermann@example.com",
			AccessGroup:     "12",
			AccessGroupName: "CORP IT with server room",
			Active:          true,
		},
		{
			BadgeID:     "00402",
			CompanyID:   4,
			EmployeeNo:  1099,
			DisplayName: "Example",
			FirstName:   "Erika",
			LoginName:   "eexample",
			Email:       "erika@example.com",
			AccessGroup: "20",
			Active:      false,
		},
	}, nil
}

func (s *stubDB) ListSQLTerminals(_ context.Context) ([]TimeAccess.Terminal, error) {
	return []TimeAccess.Terminal{
		{Index: 1, Name: "SiteA Haupteingang", Line: "@", Number: "A", Type: "Tuer", Active: true, AccessEnabled: true},
		{Index: 257, Name: "SiteA Serverraum", Line: "A", Number: "A", Type: "Tuer", Active: true, AccessEnabled: true},
		{Index: 9999, Name: "All Doors", Line: "Z", Number: "A", Type: "Gruppe", Active: true, AccessEnabled: true},
	}, nil
}

func (s *stubDB) ListAccessGroups(_ context.Context) ([]TimeAccess.AccessGroup, error) {
	return []TimeAccess.AccessGroup{
		{ID: 12, Code: "12", Name: "CORP IT with server room"},
		{ID: 66, Code: "89", Name: "Legacy Group", Deleted: true},
	}, nil
}

func (s *stubDB) ListAccessRules(_ context.Context) ([]TimeAccess.AccessRule, error) {
	return []TimeAccess.AccessRule{
		{GroupID: 12, GroupCode: "12", TerminalIdx: 1, FromHHMM: "00:00", ToHHMM: "23:59", DayMask: "1111111", ValidFrom: "2025-03-13"},
		{GroupID: 12, GroupCode: "12", TerminalIdx: 257, FromHHMM: "00:00", ToHHMM: "23:59", DayMask: "1111111", ValidFrom: "2025-03-13"},
	}, nil
}

func execCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	opts := &rootOpts{}
	cmd := newRootCmd(opts)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func TestSekictlDaemonCommandsAndExports(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tmp := t.TempDir()
	sock := filepath.Join(tmp, "sekid.sock")
	cfg := config.DefaultConfig()
	sd := &stubDaemon{
		cfg: cfg,
		health: []TermProto.TerminalHealth{
			{
				Name:          cfg.Terminals[0].Name,
				TerminalID:    cfg.Terminals[0].TerminalID(),
				IP:            cfg.Terminals[0].IP,
				Configured:    true,
				Online:        true,
				PacketsIn:     100,
				PacketsOut:    99,
				BookingsTotal: 5,
			},
		},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rec, err := recorder.New(filepath.Join(tmp, "recordings"), false, 256*1024, 64*1024, logger)
	if err != nil {
		t.Fatalf("recorder.New: %v", err)
	}
	defer rec.Close()
	aud, err := audit.New(filepath.Join(tmp, "audit"), false, false, audit.DefaultMaxBytes, logger)
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	defer aud.Close()
	sd.rec = rec
	sd.aud = aud

	srv := control.NewServer(sock, "0.4.0-test", sd, &stubDB{}, logger)
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop(context.Background()) }()

	// 1. check daemon (alias: ping)
	out, _, err := execCLI(t, "--socket", sock, "check", "daemon")
	if err != nil {
		t.Fatalf("check daemon: %v", err)
	}
	if !strings.Contains(out, "0.4.0-test") || !strings.Contains(out, "EXAMPLE/STREAM01") {
		t.Fatalf("unexpected check daemon output:\n%s", out)
	}

	// 2. terminal list + CSV, JSON, and XLSX exports via tblx
	csvPath := filepath.Join(tmp, "terms.csv")
	jsonPath := filepath.Join(tmp, "terms.json")
	xlsxPath := filepath.Join(tmp, "terms.xlsx")
	out, _, err = execCLI(t, "--socket", sock, "terminal", "list",
		"--output-csv="+csvPath,
		"--output-json="+jsonPath,
		"--output-xlsx="+xlsxPath,
	)
	if err != nil {
		t.Fatalf("terminal list with exports: %v", err)
	}
	if !strings.Contains(out, cfg.Terminals[0].Name) || !strings.Contains(out, "online") {
		t.Fatalf("unexpected terminal list output:\n%s", out)
	}
	for _, p := range []string{csvPath, jsonPath, xlsxPath} {
		info, statErr := os.Stat(p)
		if statErr != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty export file %q: err=%v", p, statErr)
		}
	}

	// 3. terminal show
	out, _, err = execCLI(t, "--socket", sock, "terminal", "show", cfg.Terminals[0].TerminalID())
	if err != nil {
		t.Fatalf("terminal show: %v", err)
	}
	if !strings.Contains(out, cfg.Terminals[0].IP) || !strings.Contains(out, "100 / 99") {
		t.Fatalf("unexpected terminal show output:\n%s", out)
	}

	// 4. db config
	out, _, err = execCLI(t, "--socket", sock, "db", "config")
	if err != nil {
		t.Fatalf("db config: %v", err)
	}
	if !strings.Contains(out, "TimeAccess") || !strings.Contains(out, "sql01.corp.example.com") {
		t.Fatalf("unexpected db config output:\n%s", out)
	}

	// 5. db health
	out, _, err = execCLI(t, "--socket", sock, "db", "health")
	if err != nil {
		t.Fatalf("db health: %v", err)
	}
	if !strings.Contains(out, "2.50") || !strings.Contains(out, "Buffered Bookings") {
		t.Fatalf("unexpected db health output:\n%s", out)
	}

	// 6. monitor (replay history event, cancel context cleanly)
	srv.EventHub().Publish(control.Event{
		Level:     "INFO",
		Component: "TermProto",
		Message:   "booking persisted",
		Attrs:     map[string]any{"tid": "0100"},
	})
	monCtx, monCancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer monCancel()
	var monOut, monErr bytes.Buffer
	monCmd := newRootCmd(&rootOpts{})
	monCmd.SetOut(&monOut)
	monCmd.SetErr(&monErr)
	monCmd.SetArgs([]string{"--socket", sock, "monitor", "--history", "5", "--level", "info"})
	_ = monCmd.ExecuteContext(monCtx)
	if !strings.Contains(monOut.String(), "booking persisted") || !strings.Contains(monOut.String(), "tid=0100") {
		t.Fatalf("unexpected monitor output:\n%s", monOut.String())
	}

	// 7. debug record runtime config (--enable, --max-size), files, show, config --disable
	out, _, err = execCLI(t, "--socket", sock, "debug", "record", "config", "--enable", "--max-size", "128KB")
	if err != nil || !strings.Contains(out, "true") {
		t.Fatalf("debug record config --enable: err=%v out=%s", err, out)
	}
	rec.Record(recorder.DirectionRX, netip.MustParseAddrPort("192.0.2.11:30464"), 0x0008, 7, []byte{0xDE, 0xAD, 0xBE, 0xEF})
	out, _, err = execCLI(t, "--socket", sock, "debug", "record", "files")
	if err != nil || !strings.Contains(out, "rawio-") {
		t.Fatalf("debug record files: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "debug", "record", "show", "--dir", "rx")
	if err != nil || !strings.Contains(out, "deadbeef") {
		t.Fatalf("debug record show: err=%v out=%s", err, out)
	}
	if _, _, err = execCLI(t, "--socket", sock, "debug", "record", "config", "--disable"); err != nil {
		t.Fatalf("debug record config --disable: %v", err)
	}

	// 8. audit trail runtime config (--enable), changes, bookings, files, config --config-disable
	out, _, err = execCLI(t, "--socket", sock, "audit", "config", "--enable", "--stream", "all")
	if err != nil || !strings.Contains(out, "true") {
		t.Fatalf("audit config --enable: err=%v out=%s", err, out)
	}
	aud.RecordConfigChange("0000", "SiteA", "@@", "@@ Y0001130101", "ok", nil)
	aud.RecordTerminalEvent(time.Now().UTC(), "0000", "192.0.2.11", 9, "@@ B1 2612180830000000010000113")

	out, _, err = execCLI(t, "--socket", sock, "audit", "changes", "--badge", "113")
	if err != nil || !strings.Contains(out, "badge_authorize") || !strings.Contains(out, "00113") {
		t.Fatalf("audit changes: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "audit", "bookings", "--badge", "113")
	if err != nil || !strings.Contains(out, "time_booking") || !strings.Contains(out, "B1") {
		t.Fatalf("audit bookings: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "audit", "files")
	if err != nil || !strings.Contains(out, "config-") || !strings.Contains(out, "terminal-") {
		t.Fatalf("audit files: err=%v out=%s", err, out)
	}
	if _, _, err = execCLI(t, "--socket", sock, "audit", "config", "--config-disable"); err != nil {
		t.Fatalf("audit config --config-disable: %v", err)
	}

	// 9. badge list & door (live IPC)
	out, _, err = execCLI(t, "--socket", sock, "badge", "list", "--badge", "113")
	if err != nil || !strings.Contains(out, "Mustermann") || !strings.Contains(out, "mmuster") || !strings.Contains(out, "Example Corp") || !strings.Contains(out, "CORP IT with server room") || strings.Contains(out, "Erika") {
		t.Fatalf("badge list --badge 113: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "door", "list", "--terminal", "0000")
	if err != nil || !strings.Contains(out, "SiteA Haupteingang") || !strings.Contains(out, "192.0.2.101") || strings.Contains(out, "SiteA Serverraum") {
		t.Fatalf("door list --terminal 0000: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "door", "by-terminal", "0100")
	if err != nil || !strings.Contains(out, "SiteA Serverraum") || !strings.Contains(out, "192.0.2.102") {
		t.Fatalf("door by-terminal 0100: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "door", "show", "@A")
	if err != nil || !strings.Contains(out, "SiteA Haupteingang") || !strings.Contains(out, "0000") || !strings.Contains(out, "CORP IT with server room") || strings.Contains(out, "Users in Assigned Groups") {
		t.Fatalf("door show @A: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "door", "show", "@A", "--show-users")
	if err != nil || !strings.Contains(out, "Users in Assigned Groups") || !strings.Contains(out, "Mustermann") {
		t.Fatalf("door show @A --show-users: err=%v out=%s", err, out)
	}

	// 10. group list & group show (live IPC)
	out, _, err = execCLI(t, "--socket", sock, "group", "list")
	if err != nil || !strings.Contains(out, "CORP IT with server room") || !strings.Contains(out, "1/1") || !strings.Contains(out, "deleted") {
		t.Fatalf("group list: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "group", "show", "12")
	if err != nil || !strings.Contains(out, "SiteA Haupteingang") || !strings.Contains(out, "SiteA Serverraum") || !strings.Contains(out, "Mustermann") || !strings.Contains(out, "Mon-Sun") {
		t.Fatalf("group show 12: err=%v out=%s", err, out)
	}
}

func TestParseByteSizeOverflow(t *testing.T) {
	t.Parallel()
	if got, err := parseByteSize("256MB"); err != nil || got != 256<<20 {
		t.Fatalf("parseByteSize(256MB) = %d, %v", got, err)
	}
	if _, err := parseByteSize("10000000000000000GB"); err == nil {
		t.Fatal("expected overflow error for huge GB value")
	}
}

func TestSekictlOfflineInspection(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	cfg := config.DefaultConfig()
	cfg.DataDir = tmp
	cfgPath := filepath.Join(tmp, "seki.json")
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal cfg: %v", err)
	}
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatalf("write cfg: %v", err)
	}

	accCfg := TimeAccess.DefaultConfig(TimeAccess.ModeInMemory)
	accCfg.Seki = &cfg
	accCfg.SQLDSN = "sqlserver://TimeAccess:secret@sql01.corp.example.com:1433?database=TimeAccess&encrypt=true"
	accCfgPath := filepath.Join(tmp, "TimeAccess.json")
	rawAcc, err := json.Marshal(accCfg)
	if err != nil {
		t.Fatalf("marshal accCfg: %v", err)
	}
	if err := os.WriteFile(accCfgPath, rawAcc, 0o600); err != nil {
		t.Fatalf("write accCfg: %v", err)
	}

	// Seed persistent recording, audit, and orders files on disk (with NO sekid running).
	rec, err := recorder.New(filepath.Join(tmp, "recordings"), true, 256*1024, 64*1024, logger)
	if err != nil {
		t.Fatalf("recorder.New: %v", err)
	}
	rec.Record(recorder.DirectionTX, netip.MustParseAddrPort("192.0.2.101:30464"), 0x0011, 3, []byte{0xCA, 0xFE})
	_ = rec.Close()

	aud, err := audit.New(filepath.Join(tmp, "audit"), true, true, audit.DefaultMaxBytes, logger)
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	aud.RecordConfigChange("0000", "SiteA", "@@", "@@ Y100402", "ok", nil)
	aud.RecordTerminalEvent(time.Now().UTC(), "0000", "192.0.2.101", 5, "@@ A0 2612190900000000010000402")
	_ = aud.Close()

	ordStore, err := orders.NewStore(filepath.Join(tmp, "orders.json"))
	if err != nil {
		t.Fatalf("orders.NewStore: %v", err)
	}
	if err := ordStore.Put(orders.Order{
		ID:        "ORDER_20261219090000000",
		Client:    cfg.ClientName,
		Stream:    cfg.StreamName,
		OrderType: "MasterRecordDownload",
		State:     orders.StateFinishedOK,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("ordStore.Put: %v", err)
	}

	deadSock := filepath.Join(tmp, "nonexistent.sock")

	// 1. Explicit --offline: terminal list shows daemon-stopped.
	out, _, err := execCLI(t, "--offline", "--config", cfgPath, "terminal", "list")
	if err != nil || !strings.Contains(out, "daemon-stopped") || !strings.Contains(out, cfg.Terminals[0].Name) {
		t.Fatalf("offline terminal list: err=%v out=%s", err, out)
	}

	// 2. Automatic fallback when sekid socket is unreachable and --config is supplied.
	out, stderr, err := execCLI(t, "--socket", deadSock, "--config", cfgPath, "debug", "record", "show")
	if err != nil || !strings.Contains(out, "cafe") || !strings.Contains(stderr, "falling back to offline") {
		t.Fatalf("fallback debug record show: err=%v stderr=%s out=%s", err, stderr, out)
	}

	// 3. Offline audit changes & bookings.
	out, _, err = execCLI(t, "--offline", "--config", cfgPath, "audit", "changes", "--badge", "402")
	if err != nil || !strings.Contains(out, "badge_revoke") {
		t.Fatalf("offline audit changes: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--offline", "--config", cfgPath, "audit", "bookings", "--badge", "402")
	if err != nil || !strings.Contains(out, "access_booking") {
		t.Fatalf("offline audit bookings: err=%v out=%s", err, out)
	}

	// 4. Offline orders.
	out, _, err = execCLI(t, "--offline", "--config", cfgPath, "orders")
	if err != nil || !strings.Contains(out, "ORDER_20261219090000000") {
		t.Fatalf("offline orders: err=%v out=%s", err, out)
	}

	// 5. Offline db config (password redacted).
	out, _, err = execCLI(t, "--offline", "--config", cfgPath, "--bridge-config", accCfgPath, "db", "config")
	if err != nil || !strings.Contains(out, "TimeAccess") || strings.Contains(out, "secret") {
		t.Fatalf("offline db config: err=%v out=%s", err, out)
	}

	// 6. YAML config init + config validate + config convert round-trip (isolated dir without sibling TimeAccess.json).
	yamlDir := filepath.Join(tmp, "yamlonly")
	if err := os.MkdirAll(yamlDir, 0o750); err != nil {
		t.Fatalf("mkdir yamlonly: %v", err)
	}
	yamlPath := filepath.Join(yamlDir, "seki.yaml")
	if _, _, err = execCLI(t, "config", "init", "--out", yamlPath); err != nil {
		t.Fatalf("config init yaml: %v", err)
	}
	out, _, err = execCLI(t, "config", "validate", "--config", yamlPath)
	if err != nil || !strings.Contains(out, "OK:") {
		t.Fatalf("config validate yaml: err=%v out=%s", err, out)
	}

	// 8. Offline config-only door mapping (no SQL DB needed).
	out, _, err = execCLI(t, "--offline", "--config", yamlPath, "door", "by-terminal", "0000")
	if err != nil || !strings.Contains(out, "192.0.2.101") || !strings.Contains(out, "0008") {
		t.Fatalf("offline door by-terminal 0000: err=%v out=%s", err, out)
	}
	convertedJSON := filepath.Join(yamlDir, "converted.json")
	if _, _, err = execCLI(t, "config", "convert", "--in", yamlPath, "--out", convertedJSON); err != nil {
		t.Fatalf("config convert: %v", err)
	}
	out, _, err = execCLI(t, "config", "validate", "--config", convertedJSON)
	if err != nil || !strings.Contains(out, "OK:") {
		t.Fatalf("config validate converted json: err=%v out=%s", err, out)
	}

	// 7. check preflight (offline mode) and debug pcap encode.
	out, _, err = execCLI(t, "--offline", "--config", yamlPath, "check", "preflight")
	if err != nil || !strings.Contains(out, "OK") {
		t.Fatalf("check preflight: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "debug", "pcap", "encode", "--type", "data11", "--seq", "7", "--payload", "@@ T8")
	if err != nil || !strings.HasPrefix(strings.TrimSpace(out), "00070011") {
		t.Fatalf("debug pcap encode: err=%v out=%s", err, out)
	}
}

func TestCLITerminalCRUDAndReload(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "seki.yaml")
	sockPath := filepath.Join(tmp, "sekid.sock")

	initCfg := config.DefaultConfig()
	initCfg.DataDir = filepath.Join(tmp, "data")
	initCfg.Terminals = []config.TerminalConfig{
		{Name: "MainGate", IP: "10.0.0.10", Port: 10001, GID: 0, DID: 0, Model: "AccessCtrl-9290"},
	}
	initCfg.ApplyDefaults()
	raw, err := config.MarshalYAML(initCfg)
	if err != nil {
		t.Fatalf("MarshalYAML: %v", err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	daemon := &stubDaemon{cfg: initCfg}
	srv := control.NewServer(sockPath, "test", daemon, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	reloadCalls := 0
	srv.SetTerminalReloader(func(_ context.Context) (control.TerminalReloadResponse, error) {
		reloadCalls++
		loaded, loadErr := config.Load(cfgPath)
		if loadErr != nil {
			return control.TerminalReloadResponse{}, loadErr
		}
		daemon.cfg = loaded
		return control.TerminalReloadResponse{
			Added: 1,
			Total: len(loaded.Terminals),
		}, nil
	})
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Stop(shutCtx)
	}()

	// 1. terminal add -> saves YAML and hot-reloads live sekid.
	out, _, err := execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"terminal", "add",
		"--name", "SideDoor",
		"--ip", "10.0.0.11",
		"--gid", "0",
		"--did", "1",
		"--model", "TimeTerm-9300",
	)
	if err != nil || !strings.Contains(out, "Added terminal 0001") || !strings.Contains(out, "reloaded sekid") {
		t.Fatalf("terminal add: err=%v out=%s", err, out)
	}
	if reloadCalls != 1 {
		t.Fatalf("reloadCalls after add = %d, want 1", reloadCalls)
	}

	// 2. terminal modify -> renames and disables SideDoor, hot-reloads sekid.
	out, _, err = execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"terminal", "modify", "SideDoor",
		"--name", "SideDoor2",
		"--disable",
	)
	if err != nil || !strings.Contains(out, "Modified terminal 0001") || !strings.Contains(out, "SideDoor2") {
		t.Fatalf("terminal modify: err=%v out=%s", err, out)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after modify: %v", err)
	}
	if len(loaded.Terminals) != 2 || loaded.Terminals[1].Name != "SideDoor2" || !loaded.Terminals[1].Disabled {
		t.Fatalf("unexpected terminals after modify: %+v", loaded.Terminals)
	}

	// 3. terminal reload --output json.
	out, _, err = execCLI(t, "--socket", sockPath, "terminal", "reload", "--output", "json")
	if err != nil {
		t.Fatalf("terminal reload json: err=%v out=%s", err, out)
	}
	var relResp control.TerminalReloadResponse
	if err := json.Unmarshal([]byte(out), &relResp); err != nil || relResp.Total != 2 {
		t.Fatalf("terminal reload json decode: err=%v resp=%+v raw=%s", err, relResp, out)
	}

	// 4. terminal delete by IP -> removes SideDoor2 and reloads.
	out, _, err = execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"terminal", "delete", "10.0.0.11",
	)
	if err != nil || !strings.Contains(out, "Deleted terminal 0001") {
		t.Fatalf("terminal delete: err=%v out=%s", err, out)
	}
	loaded, err = config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after delete: %v", err)
	}
	if len(loaded.Terminals) != 1 || loaded.Terminals[0].Name != "MainGate" {
		t.Fatalf("unexpected terminals after delete: %+v", loaded.Terminals)
	}
}

func TestCLIDoorCRUDAndReload(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "seki.yaml")
	sockPath := filepath.Join(tmp, "sekid.sock")

	initCfg := config.DefaultConfig()
	initCfg.DataDir = filepath.Join(tmp, "data")
	initCfg.Terminals = []config.TerminalConfig{
		{Name: "MainCtrl", IP: "10.0.0.10", Port: 10001, GID: 0, DID: 0, DeviceRangeStart: 1, DeviceRangeEnd: 2, Model: "AccessCtrl-9290"},
	}
	initCfg.ApplyDefaults()
	raw, err := config.MarshalYAML(initCfg)
	if err != nil {
		t.Fatalf("MarshalYAML: %v", err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	daemon := &stubDaemon{cfg: initCfg}
	srv := control.NewServer(sockPath, "test", daemon, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	reloadCalls := 0
	srv.SetDoorReloader(func(_ context.Context) (control.DoorReloadResponse, error) {
		reloadCalls++
		loaded, loadErr := config.Load(cfgPath)
		if loadErr != nil {
			return control.DoorReloadResponse{}, loadErr
		}
		daemon.cfg = loaded
		return control.DoorReloadResponse{
			Added: 1,
			Total: len(loaded.Doors),
		}, nil
	})
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Stop(shutCtx)
	}()

	// 1. door add -> adds door 0003 under controller 0000, expands range, and reloads sekid.
	out, _, err := execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"door", "add",
		"--controller", "0000",
		"--did", "3",
		"--name", "Server Room",
		"--access",
	)
	if err != nil || !strings.Contains(out, "Added door 0003") || !strings.Contains(out, "reloaded sekid") {
		t.Fatalf("door add: err=%v out=%s", err, out)
	}
	if reloadCalls != 1 {
		t.Fatalf("reloadCalls after door add = %d, want 1", reloadCalls)
	}

	// 2. door list & show reflect the newly added door.
	out, _, err = execCLI(t, "--socket", sockPath, "door", "list")
	if err != nil || !strings.Contains(out, "Server Room") || !strings.Contains(out, "0003") {
		t.Fatalf("door list: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sockPath, "door", "show", "0003")
	if err != nil || !strings.Contains(out, "Server Room") || !strings.Contains(out, "MainCtrl") {
		t.Fatalf("door show: err=%v out=%s", err, out)
	}

	// 3. door modify -> renames and disables door 0003.
	out, _, err = execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"door", "modify", "Server Room",
		"--name", "Server Room North",
		"--no-access",
		"--disable",
	)
	if err != nil || !strings.Contains(out, "Modified door 0003") || !strings.Contains(out, "Server Room North") {
		t.Fatalf("door modify: err=%v out=%s", err, out)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after door modify: %v", err)
	}
	if len(loaded.Doors) != 1 || loaded.Doors[0].Name != "Server Room North" || !loaded.Doors[0].Disabled || loaded.Doors[0].AccessEnabled == nil || *loaded.Doors[0].AccessEnabled {
		t.Fatalf("unexpected doors after modify: %+v", loaded.Doors)
	}

	// 4. door reload --output json.
	out, _, err = execCLI(t, "--socket", sockPath, "door", "reload", "--output", "json")
	if err != nil {
		t.Fatalf("door reload json: err=%v out=%s", err, out)
	}
	var relResp control.DoorReloadResponse
	if err := json.Unmarshal([]byte(out), &relResp); err != nil || relResp.Total != 1 {
		t.Fatalf("door reload json decode: err=%v resp=%+v raw=%s", err, relResp, out)
	}

	// 5. door delete -> removes door 0003 from config and reloads.
	out, _, err = execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"door", "delete", "0003",
	)
	if err != nil || !strings.Contains(out, "Deleted door 0003") {
		t.Fatalf("door delete: err=%v out=%s", err, out)
	}
	loaded, err = config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after door delete: %v", err)
	}
	if len(loaded.Doors) != 0 {
		t.Fatalf("unexpected doors after delete: %+v", loaded.Doors)
	}
}

func TestCLIGroupRuleCRUDAndReload(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "seki.yaml")
	sockPath := filepath.Join(tmp, "sekid.sock")

	initCfg := config.DefaultConfig()
	initCfg.DataDir = filepath.Join(tmp, "data")
	initCfg.Terminals = []config.TerminalConfig{
		{Name: "MainCtrl", IP: "10.0.0.10", Port: 10001, GID: 0, DID: 0, DeviceRangeStart: 1, DeviceRangeEnd: 3, Model: "AccessCtrl-9290"},
	}
	initCfg.ApplyDefaults()
	raw, err := config.MarshalYAML(initCfg)
	if err != nil {
		t.Fatalf("MarshalYAML: %v", err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	daemon := &stubDaemon{cfg: initCfg}
	srv := control.NewServer(sockPath, "test", daemon, &stubDB{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	reloadCalls := 0
	srv.SetGroupReloader(func(_ context.Context) (control.GroupReloadResponse, error) {
		reloadCalls++
		loaded, loadErr := config.Load(cfgPath)
		if loadErr != nil {
			return control.GroupReloadResponse{}, loadErr
		}
		daemon.cfg = loaded
		return control.GroupReloadResponse{
			Added: 1,
			Total: len(loaded.AccessRules),
		}, nil
	})
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Stop(shutCtx)
	}()

	// 1. group rule add -> persists YAML and hot-reloads sekid.
	out, _, err := execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"group", "rule", "add", "12",
		"--id", "it-night",
		"--door", "0002",
		"--from", "06:00",
		"--to", "22:00",
		"--days", "Mon-Fri",
		"--valid-from", "2026-12-20",
	)
	if err != nil || !strings.Contains(out, "Added access rule it-night") || !strings.Contains(out, "reloaded sekid") {
		t.Fatalf("group rule add: err=%v out=%s", err, out)
	}
	if reloadCalls != 1 {
		t.Fatalf("reloadCalls after group rule add = %d, want 1", reloadCalls)
	}

	// 2. group rule list & show reflect the newly added rule.
	out, _, err = execCLI(t, "--socket", sockPath, "group", "rule", "list", "12")
	if err != nil || !strings.Contains(out, "it-night") || !strings.Contains(out, "06:00-22:00") || !strings.Contains(out, "Mon-Fri") {
		t.Fatalf("group rule list 12: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sockPath, "group", "rule", "show", "it-night")
	if err != nil || !strings.Contains(out, "it-night") || !strings.Contains(out, "1111100") || !strings.Contains(out, "config") {
		t.Fatalf("group rule show it-night: err=%v out=%s", err, out)
	}

	// 3. group rule modify -> updates time window, days, and disables rule.
	out, _, err = execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"group", "rule", "modify", "it-night",
		"--from", "08:00",
		"--to", "18:00",
		"--days", "Mon,Wed,Fri",
		"--disable",
	)
	if err != nil || !strings.Contains(out, "Modified access rule it-night") {
		t.Fatalf("group rule modify: err=%v out=%s", err, out)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after group rule modify: %v", err)
	}
	if len(loaded.AccessRules) != 1 || loaded.AccessRules[0].FromHHMM != "08:00" || loaded.AccessRules[0].DayMask != "1010100" || !loaded.AccessRules[0].Disabled {
		t.Fatalf("unexpected access_rules after modify: %+v", loaded.AccessRules)
	}

	// 4. group rule reload --output json.
	out, _, err = execCLI(t, "--socket", sockPath, "group", "rule", "reload", "--output", "json")
	if err != nil {
		t.Fatalf("group rule reload json: err=%v out=%s", err, out)
	}
	var relResp control.GroupReloadResponse
	if err := json.Unmarshal([]byte(out), &relResp); err != nil || relResp.Total != 1 {
		t.Fatalf("group rule reload json decode: err=%v resp=%+v raw=%s", err, relResp, out)
	}

	// 5. group rule delete -> removes rule from config and reloads.
	out, _, err = execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"group", "rule", "delete", "it-night",
	)
	if err != nil || !strings.Contains(out, "Deleted access rule it-night") {
		t.Fatalf("group rule delete: err=%v out=%s", err, out)
	}
	loaded, err = config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after group rule delete: %v", err)
	}
	if len(loaded.AccessRules) != 0 {
		t.Fatalf("unexpected access_rules after delete: %+v", loaded.AccessRules)
	}
}

func TestCLIGroupCRUDDisableEnableAndReload(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "seki.yaml")
	sockPath := filepath.Join(tmp, "sekid.sock")

	initCfg := config.DefaultConfig()
	initCfg.DataDir = filepath.Join(tmp, "data")
	initCfg.Terminals = []config.TerminalConfig{
		{Name: "MainCtrl", IP: "10.0.0.10", Port: 10001, GID: 0, DID: 0, DeviceRangeStart: 1, DeviceRangeEnd: 2, Model: "AccessCtrl-9290"},
	}
	initCfg.ApplyDefaults()
	raw, err := config.MarshalYAML(initCfg)
	if err != nil {
		t.Fatalf("MarshalYAML: %v", err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	daemon := &stubDaemon{cfg: initCfg}
	srv := control.NewServer(sockPath, "test", daemon, &stubDB{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	reloadCalls := 0
	srv.SetGroupReloader(func(_ context.Context) (control.GroupReloadResponse, error) {
		reloadCalls++
		loaded, loadErr := config.Load(cfgPath)
		if loadErr != nil {
			return control.GroupReloadResponse{}, loadErr
		}
		daemon.cfg = loaded
		return control.GroupReloadResponse{
			Added: 1,
			Total: len(loaded.AccessGroups) + len(loaded.AccessRules),
		}, nil
	})
	if err := srv.Start(context.Background()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Stop(shutCtx)
	}()

	// 1. group add -> creates group 100 and hot-reloads sekid.
	out, _, err := execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"group", "add", "--id", "100", "--code", "G100", "--name", "Night Contractors",
	)
	if err != nil || !strings.Contains(out, "Added access group 100") || !strings.Contains(out, "reloaded sekid") {
		t.Fatalf("group add: err=%v out=%s", err, out)
	}
	if reloadCalls != 1 {
		t.Fatalf("reloadCalls after group add = %d, want 1", reloadCalls)
	}

	// 2. group modify -> renames group 100.
	out, _, err = execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"group", "modify", "100", "--name", "Night Contractors EU",
	)
	if err != nil || !strings.Contains(out, "Modified access group 100") {
		t.Fatalf("group modify: err=%v out=%s", err, out)
	}

	// 3. group disable -> disables group 100 (and verify state=disabled in group list).
	out, _, err = execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"group", "disable", "100",
	)
	if err != nil || !strings.Contains(out, "Disabled access group 100") {
		t.Fatalf("group disable: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sockPath, "group", "list", "--search", "Night Contractors")
	if err != nil || !strings.Contains(out, "disabled") {
		t.Fatalf("group list disabled: err=%v out=%s", err, out)
	}

	// 4. group enable -> re-enables group 100.
	out, _, err = execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"group", "enable", "100",
	)
	if err != nil || !strings.Contains(out, "Enabled access group 100") {
		t.Fatalf("group enable: err=%v out=%s", err, out)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after group enable: %v", err)
	}
	if len(loaded.AccessGroups) != 1 || loaded.AccessGroups[0].Name != "Night Contractors EU" || loaded.AccessGroups[0].Disabled == nil || *loaded.AccessGroups[0].Disabled {
		t.Fatalf("unexpected access_groups after enable: %+v", loaded.AccessGroups)
	}

	// 5. group delete -> removes group 100 from config.
	out, _, err = execCLI(t, "--socket", sockPath, "--config", cfgPath,
		"group", "delete", "100",
	)
	if err != nil || !strings.Contains(out, "Deleted access group 100") {
		t.Fatalf("group delete: err=%v out=%s", err, out)
	}
	loaded, err = config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after group delete: %v", err)
	}
	if len(loaded.AccessGroups) != 0 {
		t.Fatalf("unexpected access_groups after delete: %+v", loaded.AccessGroups)
	}
}
