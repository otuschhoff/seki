package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

func readTarGzEntries(t *testing.T, path string) map[string][]byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read bundle %q: %v", path, err)
	}
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = gr.Close() }()
	tr := tar.NewReader(gr)
	entries := make(map[string][]byte)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("tar read %q: %v", hdr.Name, err)
		}
		entries[hdr.Name] = data
	}
	return entries
}

func TestDebugBundleLiveAndPIIRedaction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sock := filepath.Join(dir, "sekid.sock")
	cfg := config.DefaultConfig()
	cfg.DataDir = dir

	trail, err := audit.New(filepath.Join(dir, "audit"), true, true, audit.DefaultMaxBytes, nil)
	if err != nil {
		t.Fatalf("audit.New: %v", err)
	}
	defer func() { _ = trail.Close() }()
	now := time.Now().UTC()
	trail.RecordConfigChange("0000", "SiteA-AC-0000", "@@", "@@ Y0000011300410FFFFFFFF00", "0x0003", nil)
	trail.RecordTerminalEvent(now, "0000", "192.0.2.101", 1, "@@0B11261218083000200100113")

	stub := &stubDaemon{cfg: cfg, aud: trail}
	srv := control.NewServer(sock, "test", stub, nil, nil)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("control.Start: %v", err)
	}
	defer func() { _ = srv.Stop(t.Context()) }()

	// 1. Default (--redact-pii=true) masks badges & raw records.
	bundlePath := filepath.Join(dir, "support.tar.gz")
	var out bytes.Buffer
	opts := &rootOpts{}
	root := newRootCmd(opts)
	root.SetOut(&out)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"--socket", sock, "debug", "bundle", "--out", bundlePath})
	if err := root.Execute(); err != nil {
		t.Fatalf("debug bundle failed: %v", err)
	}

	info, err := os.Stat(bundlePath)
	if err != nil {
		t.Fatalf("stat bundle: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != bundleFilePerm {
		t.Fatalf("bundle mode = %o, want %o", info.Mode().Perm(), bundleFilePerm)
	}

	entries := readTarGzEntries(t, bundlePath)
	for _, wantFile := range []string{"meta.json", "ping.json", "terminals.json", "orders.json", "audit_status.json", "audit_changes.json", "audit_bookings.json"} {
		if _, ok := entries[wantFile]; !ok {
			t.Fatalf("bundle missing %q; present=%v", wantFile, entries)
		}
	}
	if strings.Contains(string(entries["audit_changes.json"]), "00113") || !strings.Contains(string(entries["audit_changes.json"]), redactedPlaceholder) {
		t.Fatalf("expected redacted badge/record in audit_changes.json, got:\n%s", string(entries["audit_changes.json"]))
	}
	if strings.Contains(string(entries["audit_bookings.json"]), "00113") || !strings.Contains(string(entries["audit_bookings.json"]), redactedPlaceholder) {
		t.Fatalf("expected redacted badge/record in audit_bookings.json, got:\n%s", string(entries["audit_bookings.json"]))
	}
	var meta bundleMeta
	if err := json.Unmarshal(entries["meta.json"], &meta); err != nil {
		t.Fatalf("unmarshal meta.json: %v", err)
	}
	if meta.OfflineMode || !meta.RedactPII {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	// 2. --redact-pii=false preserves raw audit badges/records for local debugging.
	rawPath := filepath.Join(dir, "raw.tar.gz")
	opts2 := &rootOpts{}
	root2 := newRootCmd(opts2)
	root2.SetOut(io.Discard)
	root2.SetErr(io.Discard)
	root2.SetArgs([]string{"--socket", sock, "debug", "bundle", "--out", rawPath, "--redact-pii=false"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("debug bundle --redact-pii=false failed: %v", err)
	}
	rawEntries := readTarGzEntries(t, rawPath)
	if !strings.Contains(string(rawEntries["audit_changes.json"]), "00113") {
		t.Fatalf("expected unredacted badge in audit_changes.json, got:\n%s", string(rawEntries["audit_changes.json"]))
	}
}
