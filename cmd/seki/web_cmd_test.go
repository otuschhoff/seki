package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/web"
)

func execWebCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := newWebCmd()
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func TestSekiwebCLI_VersionInitAndValidateConfig(t *testing.T) {
	t.Parallel()

	// 1. --version prints binary version.
	out, _, err := execWebCLI(t, "--version")
	if err != nil || !strings.HasPrefix(strings.TrimSpace(out), "seki ") {
		t.Fatalf("--version = (%q, %v)", out, err)
	}

	// 2. init-config -> YAML file -> validate-config passes.
	tmp := t.TempDir()
	yamlPath := filepath.Join(tmp, "sekiweb.yaml")
	if _, _, err := execWebCLI(t, "init-config", "--out", yamlPath); err != nil {
		t.Fatalf("init-config yaml: %v", err)
	}
	out, _, err = execWebCLI(t, "validate-config", "-c", yamlPath)
	if err != nil || !strings.Contains(out, "OK: sekiweb ") || !strings.Contains(out, "auth=oidc") {
		t.Fatalf("validate-config yaml = (%q, %v)", out, err)
	}

	// 3. init-config -> JSON file -> validate-config passes.
	jsonPath := filepath.Join(tmp, "sekiweb.json")
	if _, _, err := execWebCLI(t, "init-config", "--out", jsonPath); err != nil {
		t.Fatalf("init-config json: %v", err)
	}
	out, _, err = execWebCLI(t, "validate-config", "-c", jsonPath)
	if err != nil || !strings.Contains(out, "OK: sekiweb ") {
		t.Fatalf("validate-config json = (%q, %v)", out, err)
	}

	// 4. init-config to stdout defaults to YAML; unsupported format fails closed.
	out, _, err = execWebCLI(t, "init-config")
	if err != nil || !strings.Contains(out, "listen_addr:") {
		t.Fatalf("init-config stdout = (%q, %v)", out, err)
	}
	if _, _, err := execWebCLI(t, "init-config", "--format", "toml"); err == nil {
		t.Fatal("expected error for unsupported format toml")
	}

	// 5. Invalid config fails validate-config.
	badPath := filepath.Join(tmp, "bad.yaml")
	if err := os.WriteFile(badPath, []byte("auth:\n  mode: \"invalid\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := execWebCLI(t, "validate-config", "-c", badPath); err == nil {
		t.Fatal("expected validate-config to reject invalid config")
	}

	// 6. web keytab status prints resolved keytab_rotation JSON.
	ktYAML := `
external_url: "https://seki.corp.example.com"
tls:
  cert_file: "/etc/seki/sekiweb.crt"
  key_file: "/etc/seki/sekiweb.key"
auth:
  mode: "spnego"
  spnego:
    enabled: true
    service_principal: "HTTP/seki.corp.example.com"
    keytab_file: "/etc/seki/http_sekiweb.keytab"
    domain: "corp.example.com"
    admin_groups:
      - "CN=GG-Seki-Admins,DC=corp,DC=example,DC=com"
  keytab_rotation:
    enabled: true
    principal: "svc_sekiweb"
`
	ktCfgPath := filepath.Join(tmp, "sekiweb-kt.yaml")
	if err := os.WriteFile(ktCfgPath, []byte(ktYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	ktOut, _, err := execWebCLI(t, "keytab", "status", "-c", ktCfgPath)
	if err != nil || !strings.Contains(ktOut, `"enabled": true`) || !strings.Contains(ktOut, `"svc_sekiweb"`) || !strings.Contains(ktOut, `"HTTP/seki.corp.example.com"`) {
		t.Fatalf("web keytab status = (%q, %v)", ktOut, err)
	}
}

func TestRunWebServer_HealthzAndGracefulShutdown(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	cfg := web.DefaultConfig()
	cfg.ListenAddr = "127.0.0.1:0"
	cfg.ExternalURL = "http://127.0.0.1"
	cfg.TLS = web.TLSConfig{AllowInsecureHTTP: true}
	cfg.Session.CookieName = web.DefaultInsecureCookieName

	cfgPath := filepath.Join(tmp, "sekiweb.json")
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal cfg: %v", err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("write cfg: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	addrCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		errCh <- runWebServer(ctx, webFlags{
			cfgPath:    cfgPath,
			foreground: true,
			logLevel:   "error",
			logFormat:  "text",
		}, func(status string, check func(context.Context) error) {
			if check == nil || check(ctx) != nil {
				t.Errorf("expected passing readiness check")
			}
			// Extract bound addr from "sekiweb listening on <addr> (ipc=...)"
			if _, rest, ok := strings.Cut(status, "listening on "); ok {
				if addr, _, ok2 := strings.Cut(rest, " "); ok2 {
					addrCh <- addr
				}
			}
		})
	}()

	var boundAddr string
	select {
	case boundAddr = <-addrCh:
	case err := <-errCh:
		t.Fatalf("runWebServer exited early: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("timed out waiting for sekiweb ready")
	}

	// GET /healthz responds 200 OK JSON.
	client := &http.Client{Timeout: 3 * time.Second}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+boundAddr+"/healthz", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200 (body=%q)", resp.StatusCode, string(body))
	}
	var hz struct {
		Status      string `json:"status"`
		Version     string `json:"version"`
		AssetsBuilt bool   `json:"assets_built"`
	}
	if err := json.Unmarshal(body, &hz); err != nil || hz.Status != "ok" {
		t.Fatalf("unexpected /healthz body: %q err=%v", string(body), err)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runWebServer shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for sekiweb shutdown")
	}
}
