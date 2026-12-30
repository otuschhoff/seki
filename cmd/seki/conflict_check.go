package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
)

const (
	legacyBookingDefaultPort = "3005"
	conflictDialTimeout      = 200 * time.Millisecond
)

// ErrLegacyBridgeConflict is returned when sekid is configured with an active
// TimeAccess SQL bridge while a local legacy LegacyBridge service/process or
// conflicting TCP :3005 booking listener is running on the same host.
var ErrLegacyBridgeConflict = errors.New("conflicting local LegacyBridge detected")

// conflictProbeDeps allows unit tests to inject deterministic OS process
// and TCP listener probes without requiring real services on port 3005.
type conflictProbeDeps struct {
	detectProcesses func(patterns []string) []string
	probeTCP        func(ctx context.Context, addr string) bool
}

func defaultConflictProbeDeps() conflictProbeDeps {
	return conflictProbeDeps{
		detectProcesses: detectLocalConflictingProcesses,
		probeTCP:        probeTCPListenerOpen,
	}
}

func probeTCPListenerOpen(ctx context.Context, addr string) bool {
	dialCtx, cancel := context.WithTimeout(ctx, conflictDialTimeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(dialCtx, "tcp", addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func matchesConflictProcess(name string, patterns []string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	for _, pat := range patterns {
		if p := strings.ToLower(strings.TrimSpace(pat)); p != "" && strings.Contains(low, p) {
			return true
		}
	}
	return false
}

func conflictProbeAddrs(cfg config.Config, accCfg timeaccess.Config) []string {
	seen := make(map[string]struct{}, 4)
	var out []string
	add := func(addr string) {
		addr = strings.TrimSpace(addr)
		if addr == "" {
			return
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil || port == "" {
			return
		}
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		norm := net.JoinHostPort(host, port)
		if _, dup := seen[norm]; dup {
			return
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}

	add(net.JoinHostPort("127.0.0.1", legacyBookingDefaultPort))
	if hip := strings.TrimSpace(cfg.HostIP); hip != "" {
		add(net.JoinHostPort(hip, legacyBookingDefaultPort))
	}
	if bl := strings.TrimSpace(accCfg.BookingListen); bl != "" {
		add(bl)
	}
	return out
}

// checkLocalLegacyBridgeConflict refuses starting sekid with an active TimeAccess
// SQL bridge when a local LegacyBridge service/process or active TCP :3005
// booking listener is running on the same host. Running both concurrently
// against TimeAccess causes destructive split-brain consumption of
// dbo.FLAGS and dbo.AUSWEISWARTESCHLANGE.
func checkLocalLegacyBridgeConflict(ctx context.Context, cfg config.Config, accCfg timeaccess.Config, deps conflictProbeDeps) error {
	var reasons []string
	if deps.detectProcesses != nil && len(accCfg.ConflictProcesses) > 0 {
		for _, proc := range deps.detectProcesses(accCfg.ConflictProcesses) {
			reasons = append(reasons, fmt.Sprintf("active local service/process %q", proc))
		}
	}
	if deps.probeTCP != nil {
		for _, addr := range conflictProbeAddrs(cfg, accCfg) {
			if deps.probeTCP(ctx, addr) {
				reasons = append(reasons, "active TCP booking listener on "+addr)
			}
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	return fmt.Errorf("%w (%s): stop LegacyBridge before starting sekid with --bridge-config to prevent split-brain dbo.FLAGS / dbo.AUSWEISWARTESCHLANGE consumption (or pass --allow-legacy-conflict to override)",
		ErrLegacyBridgeConflict, strings.Join(reasons, "; "))
}
