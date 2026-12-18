package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestTimeAccessCLIInitValidateAndVersion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "TimeAccess-seki.json")

	// 1. version
	var out, errBuf bytes.Buffer
	root := newRootCmd(&rootOpts{})
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"version"})
	if err := root.Execute(); err != nil {
		t.Fatalf("version failed: %v", err)
	}
	if !strings.Contains(out.String(), "TimeAccess-seki ") {
		t.Fatalf("unexpected version output: %q", out.String())
	}

	// 2. init-config (inmem)
	out.Reset()
	root = newRootCmd(&rootOpts{})
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"init-config", "--mode", "inmem", "--output", cfgPath})
	if err := root.Execute(); err != nil {
		t.Fatalf("init-config failed: %v", err)
	}

	// 3. validate-config
	out.Reset()
	root = newRootCmd(&rootOpts{})
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"validate-config", "--config", cfgPath})
	if err := root.Execute(); err != nil {
		t.Fatalf("validate-config failed: %v", err)
	}
	if !strings.Contains(out.String(), "config OK") {
		t.Fatalf("unexpected validate-config output: %q", out.String())
	}

	// 4. invalid --log-level rejected
	root = newRootCmd(&rootOpts{})
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"--log-level", "bogus", "version"})
	if err := root.Execute(); err == nil {
		t.Fatal("expected error for invalid --log-level")
	}
}
