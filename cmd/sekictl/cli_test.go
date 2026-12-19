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
			BadgeID:     "00113",
			CompanyID:   1,
			EmployeeNo:  1042,
			DisplayName: "Mustermann",
			FirstName:   "Max",
			LoginName:   "mmuster",
			Email:       "max.mustermann@example.com",
			AccessGroup: "01",
			Active:      true,
		},
		{
			BadgeID:     "00402",
			CompanyID:   1,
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

	// 1. ping
	out, _, err := execCLI(t, "--socket", sock, "ping")
	if err != nil {
		t.Fatalf("ping: %v", err)
	}
	if !strings.Contains(out, "0.4.0-test") || !strings.Contains(out, "EXAMPLE/STREAM01") {
		t.Fatalf("unexpected ping output:\n%s", out)
	}

	// 2. terminals list + CSV, JSON, and XLSX exports via tblx
	csvPath := filepath.Join(tmp, "terms.csv")
	jsonPath := filepath.Join(tmp, "terms.json")
	xlsxPath := filepath.Join(tmp, "terms.xlsx")
	out, _, err = execCLI(t, "--socket", sock, "terminals", "list",
		"--output-csv="+csvPath,
		"--output-json="+jsonPath,
		"--output-xlsx="+xlsxPath,
	)
	if err != nil {
		t.Fatalf("terminals list with exports: %v", err)
	}
	if !strings.Contains(out, cfg.Terminals[0].Name) || !strings.Contains(out, "online") {
		t.Fatalf("unexpected terminals list output:\n%s", out)
	}
	for _, p := range []string{csvPath, jsonPath, xlsxPath} {
		info, statErr := os.Stat(p)
		if statErr != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty export file %q: err=%v", p, statErr)
		}
	}

	// 3. terminals show
	out, _, err = execCLI(t, "--socket", sock, "terminals", "show", cfg.Terminals[0].TerminalID())
	if err != nil {
		t.Fatalf("terminals show: %v", err)
	}
	if !strings.Contains(out, cfg.Terminals[0].IP) || !strings.Contains(out, "100 / 99") {
		t.Fatalf("unexpected terminals show output:\n%s", out)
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

	// 7. raw I/O recorder runtime enable, set-max-size, list, show, disable
	out, _, err = execCLI(t, "--socket", sock, "record", "enable", "--max-size", "128KB")
	if err != nil || !strings.Contains(out, "true") {
		t.Fatalf("record enable: err=%v out=%s", err, out)
	}
	rec.Record(recorder.DirectionRX, netip.MustParseAddrPort("192.0.2.11:30464"), 0x0008, 7, []byte{0xDE, 0xAD, 0xBE, 0xEF})
	out, _, err = execCLI(t, "--socket", sock, "record", "list")
	if err != nil || !strings.Contains(out, "rawio-") {
		t.Fatalf("record list: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "record", "show", "--dir", "rx")
	if err != nil || !strings.Contains(out, "deadbeef") {
		t.Fatalf("record show: err=%v out=%s", err, out)
	}
	if _, _, err = execCLI(t, "--socket", sock, "record", "disable"); err != nil {
		t.Fatalf("record disable: %v", err)
	}

	// 8. audit trail runtime enable, changes, bookings, list, disable
	out, _, err = execCLI(t, "--socket", sock, "audit", "enable", "--stream", "all")
	if err != nil || !strings.Contains(out, "true") {
		t.Fatalf("audit enable: err=%v out=%s", err, out)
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
	out, _, err = execCLI(t, "--socket", sock, "audit", "list")
	if err != nil || !strings.Contains(out, "config-") || !strings.Contains(out, "terminal-") {
		t.Fatalf("audit list: err=%v out=%s", err, out)
	}
	if _, _, err = execCLI(t, "--socket", sock, "audit", "disable", "--stream", "config"); err != nil {
		t.Fatalf("audit disable: %v", err)
	}

	// 9. db badges & doors (live IPC)
	out, _, err = execCLI(t, "--socket", sock, "db", "badges", "--badge", "113")
	if err != nil || !strings.Contains(out, "Mustermann") || !strings.Contains(out, "mmuster") || strings.Contains(out, "Erika") {
		t.Fatalf("db badges --badge 113: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "doors", "list", "--terminal", "0000")
	if err != nil || !strings.Contains(out, "SiteA Haupteingang") || !strings.Contains(out, "192.0.2.101") || strings.Contains(out, "SiteA Serverraum") {
		t.Fatalf("doors list --terminal 0000: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "doors", "by-terminal", "0100")
	if err != nil || !strings.Contains(out, "SiteA Serverraum") || !strings.Contains(out, "192.0.2.102") {
		t.Fatalf("doors by-terminal 0100: err=%v out=%s", err, out)
	}
	out, _, err = execCLI(t, "--socket", sock, "doors", "show", "@A")
	if err != nil || !strings.Contains(out, "SiteA Haupteingang") || !strings.Contains(out, "0000") {
		t.Fatalf("doors show @A: err=%v out=%s", err, out)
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

	// 1. Explicit --offline: terminals list shows daemon-stopped.
	out, _, err := execCLI(t, "--offline", "--config", cfgPath, "terminals", "list")
	if err != nil || !strings.Contains(out, "daemon-stopped") || !strings.Contains(out, cfg.Terminals[0].Name) {
		t.Fatalf("offline terminals list: err=%v out=%s", err, out)
	}

	// 2. Automatic fallback when sekid socket is unreachable and --config is supplied.
	out, stderr, err := execCLI(t, "--socket", deadSock, "--config", cfgPath, "record", "show")
	if err != nil || !strings.Contains(out, "cafe") || !strings.Contains(stderr, "falling back to offline") {
		t.Fatalf("fallback record show: err=%v stderr=%s out=%s", err, stderr, out)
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

	// 6. YAML config init + config validate + config convert round-trip.
	yamlPath := filepath.Join(tmp, "seki.yaml")
	if _, _, err = execCLI(t, "config", "init", "--out", yamlPath); err != nil {
		t.Fatalf("config init yaml: %v", err)
	}
	out, _, err = execCLI(t, "config", "validate", "--config", yamlPath)
	if err != nil || !strings.Contains(out, "OK:") {
		t.Fatalf("config validate yaml: err=%v out=%s", err, out)
	}

	// 8. Offline config-only doors mapping (no SQL DB needed).
	out, _, err = execCLI(t, "--offline", "--config", yamlPath, "doors", "by-terminal", "0000")
	if err != nil || !strings.Contains(out, "192.0.2.101") || !strings.Contains(out, "0008") {
		t.Fatalf("offline doors by-terminal 0000: err=%v out=%s", err, out)
	}
	convertedJSON := filepath.Join(tmp, "converted.json")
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
