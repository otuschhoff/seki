package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
)

func TestCheckLocalLegacyBridgeConflict(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.HostIP = "192.0.2.10"
	accCfg := TimeAccess.DefaultConfig(TimeAccess.ModeInMemory)

	// 1. Clean host: no processes, no listeners -> nil.
	cleanDeps := LegacyBridgeProbeDeps{
		detectProcesses: func() []string { return nil },
		probeTCP:        func(context.Context, string) bool { return false },
	}
	if err := checkLocalLegacyBridgeConflict(t.Context(), cfg, accCfg, cleanDeps); err != nil {
		t.Fatalf("expected nil on clean host, got %v", err)
	}

	// 2. Running LegacyBridge service/process -> ErrLegacyBridgeConflict.
	procDeps := LegacyBridgeProbeDeps{
		detectProcesses: func() []string { return []string{"windows-service:TimeAccessLegacyBridge"} },
		probeTCP:        func(context.Context, string) bool { return false },
	}
	if err := checkLocalLegacyBridgeConflict(t.Context(), cfg, accCfg, procDeps); err == nil || !errors.Is(err, ErrLegacyBridgeConflict) || !strings.Contains(err.Error(), "TimeAccessLegacyBridge") {
		t.Fatalf("expected ErrLegacyBridgeConflict for running service, got %v", err)
	}

	// 3. Real active TCP listener on accCfg.BookingListen -> ErrLegacyBridgeConflict via probeTCPListenerOpen.
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	defer func() { _ = ln.Close() }()

	accCfg.BookingListen = ln.Addr().String()
	tcpDeps := LegacyBridgeProbeDeps{
		detectProcesses: func() []string { return nil },
		probeTCP:        probeTCPListenerOpen,
	}
	if err := checkLocalLegacyBridgeConflict(t.Context(), cfg, accCfg, tcpDeps); err == nil || !errors.Is(err, ErrLegacyBridgeConflict) || !strings.Contains(err.Error(), ln.Addr().String()) {
		t.Fatalf("expected ErrLegacyBridgeConflict for active TCP listener %s, got %v", ln.Addr().String(), err)
	}

	// 4. End-to-end startTimeAccessBridge refuses startup when BookingListen is already occupied.
	tmp := t.TempDir()
	accCfg.Mode = TimeAccess.ModeNetwork
	accCfg.AuditDir = tmp
	accCfg.StagingDir = tmp
	rawAcc, err := json.Marshal(accCfg)
	if err != nil {
		t.Fatalf("marshal accCfg: %v", err)
	}
	accPath := filepath.Join(tmp, "TimeAccess.json")
	if err := os.WriteFile(accPath, rawAcc, 0o600); err != nil {
		t.Fatalf("write TimeAccess.json: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	_, err = startTimeAccessBridge(t.Context(), cfg, daemonFlags{TimeAccessCfgPath: accPath}, logger)
	if !errors.Is(err, ErrLegacyBridgeConflict) {
		t.Fatalf("expected startTimeAccessBridge to fail with ErrLegacyBridgeConflict, got %v", err)
	}
}

func TestLegacyBridgeHelpers(t *testing.T) {
	t.Parallel()
	if !isLegacyBridgeProcessName("TimeAccessLegacyBridge.exe") || !isLegacyBridgeProcessName("LegacySyncSvc") {
		t.Fatal("expected LegacyBridge/legacysync names to match")
	}
	if isLegacyBridgeProcessName("sekid.exe") || isLegacyBridgeProcessName("sqlservr") {
		t.Fatal("unexpected match on unrelated process name")
	}

	cfg := config.DefaultConfig()
	cfg.HostIP = "127.0.0.1"
	accCfg := TimeAccess.DefaultConfig(TimeAccess.ModeNetwork)
	accCfg.BookingListen = ":3005"
	addrs := LegacyBridgeProbeAddrs(cfg, accCfg)
	if len(addrs) != 1 || addrs[0] != "127.0.0.1:3005" {
		t.Fatalf("expected deduplicated [127.0.0.1:3005], got %v", addrs)
	}
}
