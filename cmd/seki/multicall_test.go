package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/web"
)

func TestRewriteMulticallArgs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		argv0 string
		args  []string
		want  []string
	}{
		{"seki", []string{"terminal", "list"}, []string{"terminal", "list"}},
		{"C:\\Program Files\\seki\\seki.exe", []string{"serve", "-c", "seki.yaml"}, []string{"serve", "-c", "seki.yaml"}},
		{"/usr/local/bin/sekictl", []string{"jobs", "list"}, []string{"jobs", "list"}},
		{"sekictl.exe", []string{"check", "daemon"}, []string{"check", "daemon"}},
		{"/usr/local/bin/sekid", []string{"-c", "seki.yaml", "-f"}, []string{"serve", "-c", "seki.yaml", "-f"}},
		{"sekid.exe", []string{"serve", "-c", "seki.yaml"}, []string{"serve", "-c", "seki.yaml"}},
		{"sekid.exe", []string{"--help"}, []string{"--help"}},
		{"sekiweb", []string{"-c", "sekiweb.yaml"}, []string{"web", "-c", "sekiweb.yaml"}},
		{"sekiweb.exe", []string{"init-config"}, []string{"web", "init-config"}},
		{"sekiweb.exe", []string{"web", "-c", "sekiweb.yaml"}, []string{"web", "-c", "sekiweb.yaml"}},
	}
	for _, tc := range cases {
		got := rewriteMulticallArgs(tc.argv0, tc.args)
		if !slices.Equal(got, tc.want) {
			t.Errorf("rewriteMulticallArgs(%q, %v) = %v, want %v", tc.argv0, tc.args, got, tc.want)
		}
	}
}

func TestRunDaemonWithEmbeddedWebUI(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()

	cfg := config.DefaultConfig()
	cfg.UDPListen = "127.0.0.1:0"
	cfg.HelperListen = "127.0.0.1:0"
	cfg.AppPush.Enabled = false
	cfg.DataDir = tmp
	cfg.StagingDir = tmp
	cfg.ControlSocket = filepath.Join(tmp, "seki.sock")
	cfgPath := filepath.Join(tmp, "seki.json")
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal daemon cfg: %v", err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("write daemon cfg: %v", err)
	}

	wcfg := web.DefaultConfig()
	wcfg.ListenAddr = "127.0.0.1:0"
	wcfg.ExternalURL = "http://127.0.0.1"
	wcfg.ControlSocket = cfg.ControlSocket
	wcfg.TLS = web.TLSConfig{AllowInsecureHTTP: true}
	wcfg.Session.CookieName = web.DefaultInsecureCookieName
	wcfgPath := filepath.Join(tmp, "sekiweb.json")
	wraw, err := json.Marshal(wcfg)
	if err != nil {
		t.Fatalf("marshal web cfg: %v", err)
	}
	if err := os.WriteFile(wcfgPath, wraw, 0o600); err != nil {
		t.Fatalf("write web cfg: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	webAddrCh := make(chan string, 1)
	errCh := make(chan error, 1)

	go func() {
		errCh <- runDaemon(ctx, daemonFlags{
			cfgPath:    cfgPath,
			webCfgPath: wcfgPath,
			foreground: true,
			logLevel:   "error",
			logFormat:  "text",
		}, func(status string, _ func(context.Context) error) {
			if _, rest, ok := strings.Cut(status, "web="); ok {
				webAddrCh <- strings.TrimSuffix(rest, ")")
			}
		})
	}()

	var webAddr string
	select {
	case webAddr = <-webAddrCh:
	case runErr := <-errCh:
		t.Fatalf("runDaemon exited early: %v", runErr)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for embedded web UI")
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+webAddr+"/healthz", nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("embedded /healthz status = %d, want 200", resp.StatusCode)
	}

	cancel()
	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("runDaemon shutdown error: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for graceful shutdown")
	}
}
