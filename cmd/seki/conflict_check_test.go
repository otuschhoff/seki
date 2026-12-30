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
	"strconv"
	"strings"
	"testing"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
)

func TestCheckLocalLegacyBridgeConflict(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.HostIP = "192.0.2.10"
	accCfg := timeaccess.DefaultConfig(timeaccess.ModeInMemory)
	accCfg.ConflictProcesses = []string{"legacysync"}

	// 1. Clean host: no processes, no listeners -> nil.
	cleanDeps := conflictProbeDeps{
		detectProcesses: func([]string) []string { return nil },
		probeTCP:        func(context.Context, string) bool { return false },
	}
	if err := checkLocalLegacyBridgeConflict(t.Context(), cfg, accCfg, cleanDeps); err != nil {
		t.Fatalf("expected nil on clean host, got %v", err)
	}

	// 2. Running conflicting service/process -> ErrLegacyBridgeConflict.
	procDeps := conflictProbeDeps{
		detectProcesses: func([]string) []string { return []string{"windows-service:LegacySyncSvc"} },
		probeTCP:        func(context.Context, string) bool { return false },
	}
	if err := checkLocalLegacyBridgeConflict(t.Context(), cfg, accCfg, procDeps); err == nil || !errors.Is(err, ErrLegacyBridgeConflict) || !strings.Contains(err.Error(), "LegacySyncSvc") {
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
	tcpDeps := conflictProbeDeps{
		detectProcesses: func([]string) []string { return nil },
		probeTCP:        probeTCPListenerOpen,
	}
	if err := checkLocalLegacyBridgeConflict(t.Context(), cfg, accCfg, tcpDeps); err == nil || !errors.Is(err, ErrLegacyBridgeConflict) || !strings.Contains(err.Error(), ln.Addr().String()) {
		t.Fatalf("expected ErrLegacyBridgeConflict for active TCP listener %s, got %v", ln.Addr().String(), err)
	}

	// 4. End-to-end startTimeAccessBridge refuses startup when BookingListen is already occupied.
	tmp := t.TempDir()
	accCfg.Mode = timeaccess.ModeNetwork
	accCfg.AuditDir = tmp
	accCfg.StagingDir = tmp
	rawAcc, err := json.Marshal(accCfg)
	if err != nil {
		t.Fatalf("marshal accCfg: %v", err)
	}
	accPath := filepath.Join(tmp, "timeaccess.json")
	if err := os.WriteFile(accPath, rawAcc, 0o600); err != nil {
		t.Fatalf("write timeaccess.json: %v", err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	_, err = startTimeAccessBridge(t.Context(), cfg, daemonFlags{bridgeCfgPath: accPath}, logger)
	if !errors.Is(err, ErrLegacyBridgeConflict) {
		t.Fatalf("expected startTimeAccessBridge to fail with ErrLegacyBridgeConflict, got %v", err)
	}
}

func TestLegacyBridgeHelpers(t *testing.T) {
	t.Parallel()
	patterns := []string{"legacysync", "oldbridge"}
	if !matchesConflictProcess("LegacySync.exe", patterns) || !matchesConflictProcess("OldBridgeSvc", patterns) {
		t.Fatal("expected configured conflict process patterns to match")
	}
	if matchesConflictProcess("sekid.exe", patterns) || matchesConflictProcess("sqlservr", patterns) {
		t.Fatal("unexpected match on unrelated process name")
	}
	if matchesConflictProcess("LegacySync.exe", nil) {
		t.Fatal("empty pattern list must not match")
	}

	cfg := config.DefaultConfig()
	cfg.HostIP = "127.0.0.1"
	accCfg := timeaccess.DefaultConfig(timeaccess.ModeNetwork)
	accCfg.BookingListen = ":3005"
	addrs := conflictProbeAddrs(cfg, accCfg)
	if len(addrs) != 1 || addrs[0] != "127.0.0.1:3005" {
		t.Fatalf("expected deduplicated [127.0.0.1:3005], got %v", addrs)
	}

	// Verify detectLocalConflictingProcesses excludes the current process PID
	// so sekid can never falsely block its own startup.
	if matches := detectLocalConflictingProcesses([]string{filepath.Base(os.Args[0])}); len(matches) > 0 {
		selfMarker := "(pid " + strconv.Itoa(os.Getpid()) + ")"
		for _, m := range matches {
			if strings.Contains(m, selfMarker) {
				t.Fatalf("detectLocalConflictingProcesses matched own PID: %v", matches)
			}
		}
	}
}
