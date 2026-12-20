package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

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
