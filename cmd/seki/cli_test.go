package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/recorder"
	"github.com/otuschhoff/seki/termproto"
)

type stubDaemon struct {
	cfg    config.Config
	health []termproto.TerminalHealth
	rec    *recorder.Recorder
	aud    *audit.Trail
}

func (s *stubDaemon) Config() config.Config              { return s.cfg }
func (s *stubDaemon) Health() []termproto.TerminalHealth { return s.health }
func (s *stubDaemon) ListOrders() []orders.Order         { return nil }
func (s *stubDaemon) DroppedPackets() uint64             { return 0 }
func (s *stubDaemon) Recorder() *recorder.Recorder       { return s.rec }
func (s *stubDaemon) AuditTrail() *audit.Trail           { return s.aud }

type stubDB struct{}

func (s *stubDB) DBConfig() control.DBConfigResponse {
	return control.DBConfigResponse{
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

func (s *stubDB) ListBadges(_ context.Context) ([]timeaccess.BadgeDirectoryEntry, error) {
	return []timeaccess.BadgeDirectoryEntry{
		{
			BadgeID:         "00113",
			CompanyID:       1,
			CompanyName:     "Example Corp",
			EmployeeNo:      1042,
			DisplayName:     "Mustermann",
			FirstName:       "Max",
			LoginName:       "mmuster",
			ADUsername:      "mmustermann",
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
		{
			BadgeID:     "0",
			CompanyID:   4,
			EmployeeNo:  1100,
			DisplayName: "NoBadge",
			FirstName:   "Nobody",
			LoginName:   "nnobody",
			AccessGroup: "20",
			Active:      false,
		},
	}, nil
}

func (s *stubDB) ListSQLTerminals(_ context.Context) ([]timeaccess.Terminal, error) {
	return []timeaccess.Terminal{
		{Index: 1, Name: "SiteA Haupteingang", Line: "@", Number: "A", Type: "Tuer", Active: true, AccessEnabled: true},
		{Index: 257, Name: "SiteA Serverraum", Line: "A", Number: "A", Type: "Tuer", Active: true, AccessEnabled: true},
		{Index: 9999, Name: "All Doors", Line: "Z", Number: "A", Type: "Gruppe", Active: true, AccessEnabled: true},
	}, nil
}

func (s *stubDB) ListAccessGroups(_ context.Context) ([]timeaccess.AccessGroup, error) {
	return []timeaccess.AccessGroup{
		{ID: 12, Code: "12", Name: "CORP IT with server room"},
		{ID: 66, Code: "89", Name: "Legacy Group", Deleted: true},
	}, nil
}

func (s *stubDB) ListAccessRules(_ context.Context) ([]timeaccess.AccessRule, error) {
	return []timeaccess.AccessRule{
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
		health: []termproto.TerminalHealth{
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
		Component: "termproto",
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
	out, _, err = execCLI(t, "--socket", sock, "badge", "list")
	if err != nil || !strings.Contains(out, "Mustermann") || !strings.Contains(out, "Example") || strings.Contains(out, "NoBadge") {
		t.Fatalf("badge list default (hide badge 0): err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "badge", "list", "--all")
	if err != nil || !strings.Contains(out, "NoBadge") {
		t.Fatalf("badge list --all: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "badge", "list", "--badge", "113")
	if err != nil || !strings.Contains(out, "Mustermann") || !strings.Contains(out, "mmustermann") || strings.Contains(out, "mmuster ") || strings.Contains(out, "max.mustermann@example.com") || !strings.Contains(out, "Example Corp") || !strings.Contains(out, "CORP IT with server room") || strings.Contains(out, "Erika") {
		t.Fatalf("badge list --badge 113 (default hides Login/Email): err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "badge", "list", "--badge", "113", "--wide")
	if err != nil || !strings.Contains(out, "mmuster") || !strings.Contains(out, "max.mustermann@example.com") {
		t.Fatalf("badge list --badge 113 --wide: err=%v out=%s", err, out)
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

	accCfg := timeaccess.DefaultConfig(timeaccess.ModeInMemory)
	accCfg.Seki = &cfg
	accCfg.SQLDSN = "sqlserver://timeaccess:secret@sql01.corp.example.com:1433?database=TimeAccess&encrypt=true"
	accCfgPath := filepath.Join(tmp, "timeaccess.json")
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

	// 6. YAML config init + config validate + config convert round-trip (isolated dir without sibling timeaccess.json).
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

	// 9. Canceled context on offlineReader.openSQLStore must NOT permanently cache
	//    context.Canceled and poison subsequent calls with a fresh context.
	reader := &offlineReader{cfgPath: cfgPath, bridgeCfgPath: ""}
	canceledCtx, cancelFn := context.WithCancel(t.Context())
	cancelFn()
	if _, serr := reader.openSQLStore(canceledCtx); !errors.Is(serr, context.Canceled) {
		t.Fatalf("expected context.Canceled on pre-canceled ctx, got %v", serr)
	}
	if _, serr := reader.openSQLStore(t.Context()); serr == nil || errors.Is(serr, context.Canceled) || !strings.Contains(serr.Error(), "--bridge-config") {
		t.Fatalf("expected fresh-context call to run normally (not return cached context.Canceled), got %v", serr)
	}
}
