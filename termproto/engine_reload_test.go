package termproto

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
)

func TestEngineReloadTerminals(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.UDPListen = "127.0.0.1:0"
	cfg.HostIP = "127.0.0.1"
	cfg.Terminals = []config.TerminalConfig{
		{Name: "T1", IP: "127.0.0.10", Port: 10001, GID: 0, DID: 0, DeviceRangeStart: 0, DeviceRangeEnd: 0, Model: "AccessCtrl-9290"},
		{Name: "T2", IP: "127.0.0.11", Port: 10001, GID: 0, DID: 1, DeviceRangeStart: 1, DeviceRangeEnd: 1, Model: "AccessCtrl-9290"},
	}
	cfg.ApplyDefaults()

	eng, err := NewEngine(cfg, nil, nil)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	if err := eng.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		_ = eng.Stop(shutCtx)
	}()

	if got := len(eng.Health()); got != 2 {
		t.Fatalf("initial Health() len = %d, want 2", got)
	}

	// Reload: keep T1 unchanged, modify T2 name, remove nothing, add T3.
	next := []config.TerminalConfig{
		{Name: "T1", IP: "127.0.0.10", Port: 10001, GID: 0, DID: 0, DeviceRangeStart: 0, DeviceRangeEnd: 0, Model: "AccessCtrl-9290"},
		{Name: "T2-Renamed", IP: "127.0.0.11", Port: 10001, GID: 0, DID: 1, DeviceRangeStart: 1, DeviceRangeEnd: 1, Model: "AccessCtrl-9290"},
		{Name: "T3", IP: "127.0.0.12", Port: 10001, GID: 0, DID: 2, DeviceRangeStart: 2, DeviceRangeEnd: 2, Model: "TimeTerm-9300"},
	}
	added, updated, removed, err := eng.ReloadTerminals(next)
	if err != nil {
		t.Fatalf("ReloadTerminals(add+update): %v", err)
	}
	if added != 1 || updated != 1 || removed != 0 {
		t.Fatalf("ReloadTerminals counts = (%d, %d, %d), want (1, 1, 0)", added, updated, removed)
	}
	if got := len(eng.Health()); got != 3 {
		t.Fatalf("Health() len after add = %d, want 3", got)
	}
	if got := len(eng.Addresses()); got != 3 {
		t.Fatalf("Addresses() len after add = %d, want 3", got)
	}

	// Reload: disable T2 and delete T3 -> 2 removed from active actors.
	next2 := []config.TerminalConfig{
		{Name: "T1", IP: "127.0.0.10", Port: 10001, GID: 0, DID: 0, DeviceRangeStart: 0, DeviceRangeEnd: 0, Model: "AccessCtrl-9290"},
		{Name: "T2-Renamed", IP: "127.0.0.11", Port: 10001, GID: 0, DID: 1, DeviceRangeStart: 1, DeviceRangeEnd: 1, Model: "AccessCtrl-9290", Disabled: true},
	}
	added, updated, removed, err = eng.ReloadTerminals(next2)
	if err != nil {
		t.Fatalf("ReloadTerminals(disable+delete): %v", err)
	}
	if added != 0 || updated != 0 || removed != 2 {
		t.Fatalf("ReloadTerminals counts = (%d, %d, %d), want (0, 0, 2)", added, updated, removed)
	}
	if got := len(eng.Health()); got != 1 {
		t.Fatalf("Health() len after disable+delete = %d, want 1", got)
	}
	if got := eng.Health()[0].Name; got != "T1" {
		t.Fatalf("remaining terminal = %q, want T1", got)
	}

	// Stopping the engine must cause ReloadTerminals to return ErrEngineStopped.
	shutCtx, shutCancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer shutCancel()
	if err := eng.Stop(shutCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, _, _, err := eng.ReloadTerminals(next2); !errors.Is(err, ErrEngineStopped) {
		t.Fatalf("ReloadTerminals after Stop = %v, want ErrEngineStopped", err)
	}
}

func TestSaveTerminalSeqStateCreatesMissingDataDir(t *testing.T) {
	t.Parallel()
	missingDir := filepath.Join(t.TempDir(), "nested", "data")
	want := map[string]uint16{"0000": 42, "0100": 99}
	saveTerminalSeqState(missingDir, want, nil)

	got := loadTerminalSeqState(missingDir, nil)
	if len(got) != 2 || got["0000"] != 42 || got["0100"] != 99 {
		t.Fatalf("loadTerminalSeqState = %v, want %v", got, want)
	}
}
