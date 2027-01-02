package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
)

func TestDefaultConfigValidatesAndRoundTrips(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DefaultConfig().Validate() failed: %v", err)
	}
	if !cfg.IsLoopbackListenAddr() {
		t.Fatalf("expected DefaultListenAddr %q to be loopback", cfg.ListenAddr)
	}

	// JSON round-trip via LoadConfig.
	tmp := t.TempDir()
	jsonPath := filepath.Join(tmp, "sekiweb.json")
	rawJSON, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	if err := os.WriteFile(jsonPath, rawJSON, 0o600); err != nil {
		t.Fatalf("write json: %v", err)
	}
	loadedJSON, err := LoadConfig(jsonPath)
	if err != nil {
		t.Fatalf("LoadConfig(json): %v", err)
	}
	if loadedJSON.ListenAddr != cfg.ListenAddr || loadedJSON.Auth.Mode != AuthModeOIDC || loadedJSON.Session.CookieName != DefaultSecureCookieName {
		t.Fatalf("unexpected JSON round-trip config: %+v", loadedJSON)
	}

	// YAML round-trip via config.MarshalYAML + LoadConfig.
	yamlPath := filepath.Join(tmp, "sekiweb.yaml")
	rawYAML, err := config.MarshalYAML(cfg)
	if err != nil {
		t.Fatalf("MarshalYAML: %v", err)
	}
	if err := os.WriteFile(yamlPath, rawYAML, 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	loadedYAML, err := LoadConfig(yamlPath)
	if err != nil {
		t.Fatalf("LoadConfig(yaml): %v", err)
	}
	if loadedYAML.ExternalURL != cfg.ExternalURL || loadedYAML.Session.MaxSessions != DefaultMaxSessions {
		t.Fatalf("unexpected YAML round-trip config: %+v", loadedYAML)
	}

	// Minimal insecure loopback YAML populates defaults including non-__Host- cookie name.
	minYAML := `
external_url: "http://127.0.0.1:8443"
tls:
  allow_insecure_http: true
auth:
  mode: "spnego"
  spnego:
    service_principal: "HTTP/seki.corp.example.com"
    keytab_file: "/etc/seki/sekiweb.keytab"
    domain: "corp.example.com"
    admin_groups:
      - "CN=GG-Seki-Admins,OU=Groups,DC=corp,DC=example,DC=com"
`
	minPath := filepath.Join(tmp, "minimal.yaml")
	if err := os.WriteFile(minPath, []byte(minYAML), 0o600); err != nil {
		t.Fatalf("write minimal.yaml: %v", err)
	}
	loadedMin, err := LoadConfig(minPath)
	if err != nil {
		t.Fatalf("LoadConfig(minimal spnego): %v", err)
	}
	if loadedMin.ListenAddr != DefaultListenAddr ||
		loadedMin.Session.CookieName != DefaultInsecureCookieName ||
		loadedMin.Session.IdleTimeout.Std() != DefaultSessionIdleTimeout {
		t.Fatalf("unexpected defaulted minimal config: %+v", loadedMin)
	}
}

func TestLoadConfigRejectsUnknownFieldsMultiDocAndOversizedFile(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()

	unknownPath := filepath.Join(tmp, "unknown.yaml")
	if err := os.WriteFile(unknownPath, []byte("bogus_field: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(unknownPath); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("expected unknown field error, got %v", err)
	}

	multiDocPath := filepath.Join(tmp, "multi.yaml")
	if err := os.WriteFile(multiDocPath, []byte("listen_addr: \"127.0.0.1:8443\"\n---\nlisten_addr: \"127.0.0.1:8444\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(multiDocPath); err == nil || !strings.Contains(err.Error(), "trailing YAML") {
		t.Fatalf("expected multi-doc YAML error, got %v", err)
	}

	if _, err := LoadConfig(filepath.Join(tmp, "does-not-exist.yaml")); err == nil {
		t.Fatal("expected error for missing config file")
	}
}

func TestWebConfigValidateConformity(t *testing.T) {
	t.Parallel()

	// Valid oidc+spnego + trusted_proxies (IP + CIDR).
	both := DefaultConfig()
	both.TrustedProxies = []string{"127.0.0.1", "10.0.0.0/8", "::1"}
	both.Auth.Mode = AuthModeOIDCAndSPNEGO
	both.Auth.SPNEGO = SPNEGOConfig{
		Enabled:          true,
		ServicePrincipal: "HTTP/seki.corp.example.com",
		KeytabFile:       "/etc/seki/sekiweb.keytab",
		Domain:           "corp.example.com",
		ViewerGroups:     []string{"CN=GG-Seki-Viewers,OU=Groups,DC=corp,DC=example,DC=com"},
	}
	if err := both.Validate(); err != nil {
		t.Fatalf("valid oidc+spnego config rejected: %v", err)
	}

	// Valid tenant_id shorthand derives Entra v2.0 issuer_url and operator_roles alone satisfies role validation.
	tenantCfg := DefaultConfig()
	tenantCfg.Auth.OIDC.IssuerURL = ""
	tenantCfg.Auth.OIDC.TenantID = "11111111-2222-3333-4444-555555555555"
	tenantCfg.Auth.OIDC.AdminRoles = nil
	tenantCfg.Auth.OIDC.OperatorRoles = []string{"Seki.Operator"}
	tenantCfg.Auth.OIDC.ViewerRoles = nil
	tenantCfg.ApplyDefaults()
	if tenantCfg.Auth.OIDC.IssuerURL != "https://login.microsoftonline.com/11111111-2222-3333-4444-555555555555/v2.0" {
		t.Fatalf("derived IssuerURL = %q", tenantCfg.Auth.OIDC.IssuerURL)
	}
	if err := tenantCfg.Validate(); err != nil {
		t.Fatalf("valid tenant_id + operator_roles config rejected: %v", err)
	}

	// Valid SPNEGO operator_groups alone satisfies validation.
	spnegoOp := DefaultConfig()
	spnegoOp.Auth.Mode = AuthModeSPNEGO
	spnegoOp.Auth.SPNEGO = SPNEGOConfig{
		Enabled:          true,
		ServicePrincipal: "HTTP/seki.corp.example.com",
		KeytabFile:       "/etc/seki/sekiweb.keytab",
		Domain:           "corp.example.com",
		OperatorGroups:   []string{"CN=GG-Seki-Operators,OU=Groups,DC=corp,DC=example,DC=com"},
	}
	if err := spnegoOp.Validate(); err != nil {
		t.Fatalf("valid spnego operator_groups config rejected: %v", err)
	}

	// Loopback address classification.
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8443", true},
		{"[::1]:8443", true},
		{"localhost:8443", true},
		{"0.0.0.0:8443", false},
		{"192.0.2.10:8443", false},
		{":8443", false},
	} {
		c := DefaultConfig()
		c.ListenAddr = tc.addr
		if got := c.IsLoopbackListenAddr(); got != tc.want {
			t.Errorf("IsLoopbackListenAddr(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}

	badCases := []struct {
		name    string
		mutate  func(*Config)
		wantSub string
	}{
		{"external_url with path", func(c *Config) { c.ExternalURL = "https://seki.corp.example.com/seki" }, "without path"},
		{name: "empty listen_addr", mutate: func(c *Config) { c.ListenAddr = "" }, wantSub: "listen_addr is required"},
		{name: "bad listen_addr port", mutate: func(c *Config) { c.ListenAddr = "127.0.0.1:70000" }, wantSub: "listen_addr port"},
		{name: "trailing slash external_url", mutate: func(c *Config) { c.ExternalURL = "https://seki.corp.example.com/" }, wantSub: "trailing slash"},
		{name: "http external_url without allow_insecure_http", mutate: func(c *Config) { c.ExternalURL = "http://seki.corp.example.com" }, wantSub: "must use https"},
		{name: "external_url with query", mutate: func(c *Config) { c.ExternalURL = "https://seki.corp.example.com?x=1" }, wantSub: "clean origin"},
		{name: "external_url with userinfo", mutate: func(c *Config) { c.ExternalURL = "https://user:pw@seki.corp.example.com" }, wantSub: "clean origin"},
		{name: "missing TLS cert", mutate: func(c *Config) { c.TLS.CertFile = "" }, wantSub: "tls.cert_file"},
		{name: "NUL byte in TLS key", mutate: func(c *Config) { c.TLS.KeyFile = "bad\x00key" }, wantSub: "NUL"},
		{name: "__Host- cookie under allow_insecure_http", mutate: func(c *Config) { c.TLS.AllowInsecureHTTP = true }, wantSub: "__Host-"},
		{name: "invalid trusted_proxies entry", mutate: func(c *Config) { c.TrustedProxies = []string{"not-a-cidr"} }, wantSub: "trusted_proxies"},
		{name: "idle_timeout > max_lifetime", mutate: func(c *Config) { c.Session.IdleTimeout = config.Duration(9 * time.Hour) }, wantSub: "idle_timeout must be <="},
		{name: "zero max_sessions", mutate: func(c *Config) { c.Session.MaxSessions = 0 }, wantSub: "max_sessions"},
		{name: "invalid cookie_name semicolon", mutate: func(c *Config) { c.Session.CookieName = "bad;cookie" }, wantSub: "cookie_name"},
		{name: "unknown auth mode", mutate: func(c *Config) { c.Auth.Mode = "none" }, wantSub: "invalid auth.mode"},
		{name: "non-https oidc issuer", mutate: func(c *Config) { c.Auth.OIDC.IssuerURL = "http://login.example.com" }, wantSub: "issuer_url"},
		{name: "missing oidc client_id", mutate: func(c *Config) { c.Auth.OIDC.ClientID = "" }, wantSub: "client_id"},
		{name: "bad oidc redirect_path", mutate: func(c *Config) { c.Auth.OIDC.RedirectPath = "auth/cb" }, wantSub: "redirect_path"},
		{name: "oidc with no roles", mutate: func(c *Config) {
			c.Auth.OIDC.AdminRoles = nil
			c.Auth.OIDC.OperatorRoles = nil
			c.Auth.OIDC.ViewerRoles = nil
		}, wantSub: "admin_roles"},
		{name: "oidc invalid tenant_id", mutate: func(c *Config) { c.Auth.OIDC.IssuerURL = ""; c.Auth.OIDC.TenantID = "bad/tenant" }, wantSub: "tenant_id"},
		{name: "spnego missing keytab", mutate: func(c *Config) {
			c.Auth.Mode = AuthModeSPNEGO
			c.Auth.SPNEGO = SPNEGOConfig{ServicePrincipal: "HTTP/seki.corp.example.com", Domain: "corp.example.com", AdminGroups: []string{"CN=A,DC=corp,DC=example,DC=com"}}
		}, wantSub: "keytab_file"},
		{name: "spnego invalid SPN", mutate: func(c *Config) {
			c.Auth.Mode = AuthModeSPNEGO
			c.Auth.SPNEGO = SPNEGOConfig{ServicePrincipal: "HTTP/bad\nhost", KeytabFile: "/k", Domain: "corp.example.com", AdminGroups: []string{"CN=A,DC=corp,DC=example,DC=com"}}
		}, wantSub: "service_principal"},
		{name: "spnego no groups", mutate: func(c *Config) {
			c.Auth.Mode = AuthModeSPNEGO
			c.Auth.SPNEGO = SPNEGOConfig{ServicePrincipal: "HTTP/seki.corp.example.com", KeytabFile: "/k", Domain: "corp.example.com"}
		}, wantSub: "admin_groups"},
		{name: "invalid logging level", mutate: func(c *Config) { c.Logging.Level = "verbose" }, wantSub: "logging.level"},
		{name: "invalid logging format", mutate: func(c *Config) { c.Logging.Format = "xml" }, wantSub: "logging.format"},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := DefaultConfig()
			tc.mutate(&c)
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Validate() = %v, want substring %q", err, tc.wantSub)
			}
		})
	}
}

func TestKeytabRotationConfigInheritanceAndValidation(t *testing.T) {
	t.Parallel()

	// EffectiveKeytabRotation inherits domain, keytab_file, and merges SPNEGO service_principal cleanly.
	cfg := DefaultConfig()
	cfg.Auth.Mode = AuthModeOIDCAndSPNEGO
	cfg.Auth.SPNEGO = SPNEGOConfig{
		Enabled:          true,
		ServicePrincipal: "HTTP/seki.corp.example.com",
		KeytabFile:       "/etc/seki/sekiweb.keytab",
		Domain:           "corp.example.com",
		AdminGroups:      []string{"CN=Admins,DC=corp,DC=example,DC=com"},
	}
	cfg.Auth.KeytabRotation = KeytabRotationConfig{
		Enabled:        true,
		Principal:      "svc_sekiweb",
		Interval:       config.Duration(720 * time.Hour),
		AdditionalSPNs: []string{"http/seki.corp.example.com", "HTTP/seki-alt.corp.example.com", "svc_sekiweb"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid keytab_rotation config rejected: %v", err)
	}
	eff := cfg.EffectiveKeytabRotation()
	if eff.Domain != "corp.example.com" || eff.KeytabFile != "/etc/seki/sekiweb.keytab" || eff.Principal != "svc_sekiweb" {
		t.Fatalf("unexpected inherited EffectiveKeytabRotation: %+v", eff)
	}
	// Deduplicated case-insensitively and principal excluded from AdditionalSPNs.
	if len(eff.AdditionalSPNs) != 2 ||
		eff.AdditionalSPNs[0] != "http/seki.corp.example.com" ||
		eff.AdditionalSPNs[1] != "HTTP/seki-alt.corp.example.com" {
		t.Fatalf("unexpected AdditionalSPNs: %#v", eff.AdditionalSPNs)
	}

	// Negative/invalid/mutually exclusive keytab rotation settings fail closed.
	badRot := []struct {
		name    string
		kr      KeytabRotationConfig
		wantSub string
	}{
		{"negative interval", KeytabRotationConfig{Interval: config.Duration(-time.Hour)}, "non-negative"},
		{"drop + retain", KeytabRotationConfig{DropPreviousKVNOs: true, RetainPreviousKVNOs: 1}, "cannot combine"},
		{"password_length too small", KeytabRotationConfig{PasswordLength: 8}, "password_length"},
		{"password_length too large", KeytabRotationConfig{PasswordLength: 200}, "password_length"},
		{"enabled without keytab_file", KeytabRotationConfig{Enabled: true, Domain: "corp.example.com"}, "keytab_file"},
		{"enabled without domain", KeytabRotationConfig{Enabled: true, KeytabFile: "/etc/seki/k.keytab"}, "domain"},
	}
	for _, tc := range badRot {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := DefaultConfig()
			c.Auth.KeytabRotation = tc.kr
			err := c.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("Validate() = %v, want substring %q", err, tc.wantSub)
			}
		})
	}
}
