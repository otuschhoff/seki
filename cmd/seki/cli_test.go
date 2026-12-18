package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIHelpSeparatesUtilityCommands(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	root := newRootCmd(&rootOpts{})
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"--help"})

	if err := root.Execute(); err != nil {
		t.Fatalf("--help failed: %v", err)
	}
	help := out.String()
	idx := strings.Index(help, "Utility Commands:")
	if idx == -1 {
		t.Fatalf("expected 'Utility Commands:' section in help output:\n%s", help)
	}
	utilSection := help[idx:]
	for _, sub := range []string{"completion", "help", "version"} {
		if !strings.Contains(utilSection, sub) {
			t.Fatalf("expected %q inside Utility Commands section:\n%s", sub, utilSection)
		}
	}
}

func TestCLIVersionAndConfigRoundTrip(t *testing.T) {
	t.Parallel()
	// version subcommand
	var vOut bytes.Buffer
	root := newRootCmd(&rootOpts{})
	root.SetOut(&vOut)
	root.SetErr(&vOut)
	root.SetArgs([]string{"version"})
	if err := root.Execute(); err != nil {
		t.Fatalf("version failed: %v", err)
	}
	if !strings.HasPrefix(vOut.String(), "seki ") {
		t.Fatalf("unexpected version output: %q", vOut.String())
	}

	// init-config -> validate-config
	cfgPath := filepath.Join(t.TempDir(), "seki.json")
	root2 := newRootCmd(&rootOpts{})
	root2.SetArgs([]string{"init-config", "--out", cfgPath})
	if err := root2.Execute(); err != nil {
		t.Fatalf("init-config failed: %v", err)
	}

	var valOut bytes.Buffer
	root3 := newRootCmd(&rootOpts{})
	root3.SetOut(&valOut)
	root3.SetErr(&valOut)
	root3.SetArgs([]string{"validate-config", "--config", cfgPath, "--log-level", "debug", "--log-format", "text"})
	if err := root3.Execute(); err != nil {
		t.Fatalf("validate-config failed: %v", err)
	}
	if !strings.Contains(valOut.String(), "OK: EXAMPLE/STREAM01") {
		t.Fatalf("unexpected validate-config output: %q", valOut.String())
	}
}
