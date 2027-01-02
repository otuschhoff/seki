// Package web provides the HTTP/TLS backend-for-frontend (BFF) and embedded
// Svelte admin UI for seki.
package web

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	adkrb "github.com/otuschhoff/adkit/kerberos"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/logging"
)

// AuthMode selects which admin authentication provider(s) sekiweb enables.
type AuthMode string

const (
	// AuthModeOIDC authenticates admins via Microsoft Entra ID OIDC (Authorization Code + PKCE).
	AuthModeOIDC AuthMode = "oidc"
	// AuthModeSPNEGO authenticates admins via Active Directory Kerberos HTTP Negotiate (SPNEGO).
	AuthModeSPNEGO AuthMode = "spnego"
	// AuthModeOIDCAndSPNEGO enables Entra ID OIDC as primary with AD Kerberos SPNEGO fallback.
	AuthModeOIDCAndSPNEGO AuthMode = "oidc+spnego"
)

const (
	// DefaultListenAddr is the default loopback HTTPS bind address for sekiweb.
	DefaultListenAddr = "127.0.0.1:8443"
	// DefaultExternalURL is the default externally visible origin used for OIDC callbacks and CSRF checks.
	DefaultExternalURL = "https://seki.corp.example.com"
	// DefaultOIDCRedirectPath is the default OIDC callback path appended to ExternalURL.
	//nolint:gosec // G101: OIDC callback URL path, not a hardcoded credential
	DefaultOIDCRedirectPath = "/auth/oidc/callback"
	// DefaultOIDCClientSecretEnv is the environment variable name holding the OIDC client secret.
	//nolint:gosec // G101: environment variable name, not a hardcoded credential
	DefaultOIDCClientSecretEnv = "SEKIWEB_OIDC_CLIENT_SECRET"
	// DefaultSessionIdleTimeout is the default sliding inactivity timeout for admin sessions.
	DefaultSessionIdleTimeout = 30 * time.Minute
	// DefaultSessionMaxLifetime is the default absolute maximum lifetime of an admin session.
	DefaultSessionMaxLifetime = 8 * time.Hour
	// DefaultMaxSessions is the default cap on concurrent server-side admin sessions.
	DefaultMaxSessions = 512
	// DefaultSecureCookieName is the default RFC 6265bis __Host- cookie name used under TLS.
	DefaultSecureCookieName = "__Host-seki_session"
	// DefaultInsecureCookieName is the fallback cookie name when allow_insecure_http is true.
	DefaultInsecureCookieName = "seki_session"

	maxConfigFileBytes    = 4 << 20 // 4 MiB safety cap for sekiweb config files
	maxTCPPort            = 65535
	defaultLogLevel       = "info"
	defaultLogFormat      = "json"
	minRotatedPasswordLen = 12
	maxRotatedPasswordLen = 128
)

// Config configures the standalone sekiweb HTTP/TLS server, auth providers,
// session limits, and local IPC connection to sekid.
type Config struct {
	ListenAddr     string               `json:"listen_addr"`
	ControlSocket  string               `json:"control_socket,omitempty"`
	ExternalURL    string               `json:"external_url"`
	TLS            TLSConfig            `json:"tls"`
	TrustedProxies []string             `json:"trusted_proxies,omitempty"`
	Session        SessionConfig        `json:"session"`
	Auth           AuthConfig           `json:"auth"`
	Logging        config.LoggingConfig `json:"logging"`
}

// TLSConfig configures native HTTPS serving for sekiweb.
type TLSConfig struct {
	CertFile          string `json:"cert_file,omitempty"`
	KeyFile           string `json:"key_file,omitempty"`
	AllowInsecureHTTP bool   `json:"allow_insecure_http,omitempty"`
}

// SessionConfig configures bounded server-side session lifetimes and cookie settings.
type SessionConfig struct {
	IdleTimeout config.Duration `json:"idle_timeout"`
	MaxLifetime config.Duration `json:"max_lifetime"`
	MaxSessions int             `json:"max_sessions"`
	CookieName  string          `json:"cookie_name,omitempty"`
}

// AuthConfig configures Entra ID OIDC and/or AD Kerberos SPNEGO authentication
// plus optional automatic RFC 3244 principal password & keytab rotation.
type AuthConfig struct {
	Mode           AuthMode             `json:"mode"`
	OIDC           OIDCConfig           `json:"oidc"`
	SPNEGO         SPNEGOConfig         `json:"spnego"`
	KeytabRotation KeytabRotationConfig `json:"keytab_rotation,omitzero"`
}

// KeytabRotationConfig configures automatic and on-demand RFC 3244 (kpasswd)
// principal password and keytab rotation via adkit. When enabled, the keytab's
// parent directory must be writable by the seki service account for atomic
// rename and <keytab>.lock advisory locking.
type KeytabRotationConfig struct {
	Enabled             bool            `json:"enabled,omitempty"`
	Domain              string          `json:"domain,omitempty"`
	KeytabFile          string          `json:"keytab_file,omitempty"`
	Principal           string          `json:"principal,omitempty"`
	Interval            config.Duration `json:"interval,omitempty"`
	PasswordLength      int             `json:"password_length,omitempty"`
	RetainPreviousKVNOs int             `json:"retain_previous_kvnos,omitempty"`
	DropPreviousKVNOs   bool            `json:"drop_previous_kvnos,omitempty"`
	AdditionalSPNs      []string        `json:"additional_spns,omitempty"`
	Strict              bool            `json:"strict,omitempty"`
}

// OIDCConfig configures Microsoft Entra ID OIDC (Authorization Code + PKCE).
// Either IssuerURL or TenantID (which derives
// https://login.microsoftonline.com/<tenant_id>/v2.0) may be supplied.
type OIDCConfig struct {
	TenantID        string   `json:"tenant_id,omitempty"`
	IssuerURL       string   `json:"issuer_url,omitempty"`
	ClientID        string   `json:"client_id,omitempty"`
	ClientSecretEnv string   `json:"client_secret_env,omitempty"`
	RedirectPath    string   `json:"redirect_path,omitempty"`
	AdminRoles      []string `json:"admin_roles,omitempty"`
	OperatorRoles   []string `json:"operator_roles,omitempty"`
	ViewerRoles     []string `json:"viewer_roles,omitempty"`
}

// SPNEGOConfig configures Active Directory Kerberos HTTP Negotiate authentication.
type SPNEGOConfig struct {
	Enabled          bool     `json:"enabled,omitempty"`
	ServicePrincipal string   `json:"service_principal,omitempty"`
	KeytabFile       string   `json:"keytab_file,omitempty"`
	Domain           string   `json:"domain,omitempty"`
	AdminGroups      []string `json:"admin_groups,omitempty"`
	OperatorGroups   []string `json:"operator_groups,omitempty"`
	ViewerGroups     []string `json:"viewer_groups,omitempty"`
}

// DefaultConfig returns a valid ready-to-edit Config using Entra ID OIDC
// and TLS on localhost:8443.
func DefaultConfig() Config {
	return Config{
		ListenAddr:  DefaultListenAddr,
		ExternalURL: DefaultExternalURL,
		TLS: TLSConfig{
			CertFile: "/etc/seki/sekiweb.crt",
			KeyFile:  "/etc/seki/sekiweb.key",
		},
		Session: SessionConfig{
			IdleTimeout: config.Duration(DefaultSessionIdleTimeout),
			MaxLifetime: config.Duration(DefaultSessionMaxLifetime),
			MaxSessions: DefaultMaxSessions,
			CookieName:  DefaultSecureCookieName,
		},
		Auth: AuthConfig{
			Mode: AuthModeOIDC,
			OIDC: OIDCConfig{
				IssuerURL:       "https://login.microsoftonline.com/00000000-0000-0000-0000-000000000000/v2.0",
				ClientID:        "00000000-0000-0000-0000-000000000000",
				ClientSecretEnv: DefaultOIDCClientSecretEnv,
				RedirectPath:    DefaultOIDCRedirectPath,
				AdminRoles:      []string{"Seki.Admin"},
				OperatorRoles:   []string{"Seki.Operator"},
				ViewerRoles:     []string{"Seki.Viewer"},
			},
		},
		Logging: config.LoggingConfig{
			Level:  defaultLogLevel,
			Format: defaultLogFormat,
		},
	}
}

// LoadConfig reads, applies defaults to, and strictly validates a JSON or YAML
// sekiweb configuration file.
func LoadConfig(path string) (Config, error) {
	//nolint:gosec // G304: path is an operator-supplied sekiweb configuration file path
	f, err := os.Open(path)
	if err != nil {
		return Config{}, fmt.Errorf("open sekiweb config %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	raw, err := io.ReadAll(io.LimitReader(f, maxConfigFileBytes+1))
	if err != nil {
		return Config{}, fmt.Errorf("read sekiweb config %q: %w", path, err)
	}
	if len(raw) > maxConfigFileBytes {
		return Config{}, fmt.Errorf("sekiweb config %q exceeds %d byte limit", path, maxConfigFileBytes)
	}

	var cfg Config
	if err := config.UnmarshalConfig(path, raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse sekiweb config %q: %w", path, err)
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, fmt.Errorf("validate sekiweb config %q: %w", path, err)
	}
	return cfg, nil
}

// ApplyDefaults populates omitted optional fields on c with safe defaults.
func (c *Config) ApplyDefaults() {
	if strings.TrimSpace(c.ListenAddr) == "" {
		c.ListenAddr = DefaultListenAddr
	}
	if c.Session.IdleTimeout == 0 {
		c.Session.IdleTimeout = config.Duration(DefaultSessionIdleTimeout)
	}
	if c.Session.MaxLifetime == 0 {
		c.Session.MaxLifetime = config.Duration(DefaultSessionMaxLifetime)
	}
	if c.Session.MaxSessions == 0 {
		c.Session.MaxSessions = DefaultMaxSessions
	}
	if strings.TrimSpace(c.Session.CookieName) == "" {
		if c.TLS.AllowInsecureHTTP {
			c.Session.CookieName = DefaultInsecureCookieName
		} else {
			c.Session.CookieName = DefaultSecureCookieName
		}
	}
	if c.Auth.Mode == "" {
		c.Auth.Mode = AuthModeOIDC
	}
	if strings.TrimSpace(c.Auth.OIDC.IssuerURL) == "" {
		if tid := strings.TrimSpace(c.Auth.OIDC.TenantID); tid != "" && !strings.ContainsAny(tid, "/\\?#@ \t\r\n\x00") {
			c.Auth.OIDC.IssuerURL = "https://login.microsoftonline.com/" + tid + "/v2.0"
		}
	}
	if strings.TrimSpace(c.Auth.OIDC.RedirectPath) == "" {
		c.Auth.OIDC.RedirectPath = DefaultOIDCRedirectPath
	}
	if strings.TrimSpace(c.Auth.OIDC.ClientSecretEnv) == "" {
		c.Auth.OIDC.ClientSecretEnv = DefaultOIDCClientSecretEnv
	}
	if strings.TrimSpace(c.Logging.Level) == "" {
		c.Logging.Level = defaultLogLevel
	}
	if strings.TrimSpace(c.Logging.Format) == "" {
		c.Logging.Format = defaultLogFormat
	}
}

// IsLoopbackListenAddr reports whether c.ListenAddr binds strictly to a loopback
// interface (127.0.0.0/8, ::1, or "localhost").
func (c Config) IsLoopbackListenAddr() bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(c.ListenAddr))
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// Validate enforces fail-closed security, network, session, auth, and logging
// invariants on c.
func (c Config) Validate() error {
	if err := validateListenAddr(c.ListenAddr); err != nil {
		return err
	}
	if err := validateExternalURL(c.ExternalURL, c.TLS.AllowInsecureHTTP); err != nil {
		return err
	}
	if err := c.validateTLSAndProxies(); err != nil {
		return err
	}
	if err := c.validateSession(); err != nil {
		return err
	}
	if err := c.validateAuth(); err != nil {
		return err
	}
	return c.validateLogging()
}

func validateListenAddr(raw string) error {
	addr := strings.TrimSpace(raw)
	if addr == "" {
		return errors.New("listen_addr is required")
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid listen_addr %q: %w", raw, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > maxTCPPort {
		return fmt.Errorf("invalid listen_addr port %q (want 0..%d)", portStr, maxTCPPort)
	}
	return nil
}

func validateExternalURL(raw string, allowHTTP bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("external_url is required")
	}
	if strings.HasSuffix(trimmed, "/") {
		return fmt.Errorf("external_url %q must not have a trailing slash", raw)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("invalid external_url %q: %w", raw, err)
	}
	validScheme := u.Scheme == "https" || (allowHTTP && u.Scheme == "http")
	if !validScheme {
		return fmt.Errorf("external_url %q must use https:// (or http:// only when tls.allow_insecure_http is true)", raw)
	}
	if u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("external_url %q must be a clean origin (scheme://host[:port]) without path, userinfo, query, or fragment", raw)
	}
	return nil
}

func (c Config) validateTLSAndProxies() error {
	if !c.TLS.AllowInsecureHTTP {
		cert := strings.TrimSpace(c.TLS.CertFile)
		key := strings.TrimSpace(c.TLS.KeyFile)
		if cert == "" || key == "" {
			return errors.New("tls.cert_file and tls.key_file are required unless tls.allow_insecure_http is true")
		}
		if strings.ContainsRune(cert, '\x00') || strings.ContainsRune(key, '\x00') {
			return errors.New("tls file paths must not contain NUL bytes")
		}
	}
	for _, entry := range c.TrustedProxies {
		trimmed := strings.TrimSpace(entry)
		if _, pErr := netip.ParsePrefix(trimmed); pErr == nil {
			continue
		}
		if _, aErr := netip.ParseAddr(trimmed); aErr == nil {
			continue
		}
		return fmt.Errorf("invalid trusted_proxies entry %q (want IP or CIDR)", entry)
	}
	return nil
}

func (c Config) validateSession() error {
	if c.Session.IdleTimeout <= 0 {
		return errors.New("session.idle_timeout must be > 0")
	}
	if c.Session.MaxLifetime <= 0 {
		return errors.New("session.max_lifetime must be > 0")
	}
	if c.Session.IdleTimeout > c.Session.MaxLifetime {
		return errors.New("session.idle_timeout must be <= session.max_lifetime")
	}
	if c.Session.MaxSessions <= 0 {
		return errors.New("session.max_sessions must be > 0")
	}
	name := strings.TrimSpace(c.Session.CookieName)
	if name == "" || strings.ContainsAny(name, " \t\r\n\x00;=,") {
		return fmt.Errorf("invalid session.cookie_name %q", c.Session.CookieName)
	}
	if c.TLS.AllowInsecureHTTP && strings.HasPrefix(name, "__Host-") {
		return errors.New("session.cookie_name with __Host- prefix requires TLS (disable tls.allow_insecure_http or use a non-__Host- cookie name)")
	}
	return nil
}

func (c Config) validateAuth() error {
	switch c.Auth.Mode {
	case AuthModeOIDC:
		if err := validateOIDCConfig(c.Auth.OIDC); err != nil {
			return err
		}
	case AuthModeSPNEGO:
		if err := validateSPNEGOConfig(c.Auth.SPNEGO); err != nil {
			return err
		}
	case AuthModeOIDCAndSPNEGO:
		if err := validateOIDCConfig(c.Auth.OIDC); err != nil {
			return err
		}
		if err := validateSPNEGOConfig(c.Auth.SPNEGO); err != nil {
			return err
		}
	default:
		return fmt.Errorf("invalid auth.mode %q (want %q, %q, or %q)",
			c.Auth.Mode, AuthModeOIDC, AuthModeSPNEGO, AuthModeOIDCAndSPNEGO)
	}
	return c.validateKeytabRotation()
}

// EffectiveKeytabRotation resolves keytab rotation settings by inheriting
// unspecified keytab_file, domain, and SPNEGO service_principal from
// auth.spnego so operators do not need to duplicate values.
func (c Config) EffectiveKeytabRotation() KeytabRotationConfig {
	kr := c.Auth.KeytabRotation
	kr.KeytabFile = strings.TrimSpace(kr.KeytabFile)
	if kr.KeytabFile == "" {
		kr.KeytabFile = strings.TrimSpace(c.Auth.SPNEGO.KeytabFile)
	}
	kr.Domain = strings.TrimSpace(kr.Domain)
	if kr.Domain == "" {
		kr.Domain = strings.TrimSpace(c.Auth.SPNEGO.Domain)
	}
	kr.Principal = strings.TrimSpace(kr.Principal)

	seen := make(map[string]struct{}, len(kr.AdditionalSPNs)+1)
	if kr.Principal != "" {
		seen[strings.ToLower(kr.Principal)] = struct{}{}
	}
	spns := make([]string, 0, len(kr.AdditionalSPNs)+1)
	addSPN := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return
		}
		key := strings.ToLower(s)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		spns = append(spns, s)
	}
	for _, s := range kr.AdditionalSPNs {
		addSPN(s)
	}
	spnegoActive := c.Auth.Mode == AuthModeSPNEGO || c.Auth.Mode == AuthModeOIDCAndSPNEGO
	if spnegoActive &&
		strings.TrimSpace(c.Auth.SPNEGO.KeytabFile) != "" &&
		strings.TrimSpace(c.Auth.SPNEGO.KeytabFile) == kr.KeytabFile {
		addSPN(c.Auth.SPNEGO.ServicePrincipal)
	}
	kr.AdditionalSPNs = spns
	return kr
}

func (c Config) validateKeytabRotation() error {
	kr := c.EffectiveKeytabRotation()
	if kr.Interval < 0 || kr.PasswordLength < 0 || kr.RetainPreviousKVNOs < 0 {
		return errors.New("auth.keytab_rotation interval, password_length, and retain_previous_kvnos must be non-negative")
	}
	if kr.DropPreviousKVNOs && kr.RetainPreviousKVNOs > 0 {
		return errors.New("auth.keytab_rotation cannot combine drop_previous_kvnos with retain_previous_kvnos > 0")
	}
	if kr.PasswordLength != 0 && (kr.PasswordLength < minRotatedPasswordLen || kr.PasswordLength > maxRotatedPasswordLen) {
		return fmt.Errorf("auth.keytab_rotation.password_length must be between %d and %d",
			minRotatedPasswordLen, maxRotatedPasswordLen)
	}
	if !kr.Enabled {
		return nil
	}
	if kr.KeytabFile == "" || strings.ContainsRune(kr.KeytabFile, '\x00') {
		return errors.New("auth.keytab_rotation requires a valid keytab_file (or auth.spnego.keytab_file)")
	}
	if kr.Domain == "" {
		return errors.New("auth.keytab_rotation requires domain (or auth.spnego.domain)")
	}
	return nil
}

func validateOIDCConfig(o OIDCConfig) error {
	if tid := strings.TrimSpace(o.TenantID); tid != "" && strings.ContainsAny(tid, "/\\?#@ \t\r\n\x00") {
		return fmt.Errorf("invalid auth.oidc.tenant_id %q", o.TenantID)
	}
	issuer := strings.TrimSpace(o.IssuerURL)
	if issuer == "" && strings.TrimSpace(o.TenantID) != "" {
		issuer = "https://login.microsoftonline.com/" + strings.TrimSpace(o.TenantID) + "/v2.0"
	}
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("invalid auth.oidc.issuer_url %q (want https://... or valid tenant_id)", o.IssuerURL)
	}
	if strings.TrimSpace(o.ClientID) == "" {
		return errors.New("auth.oidc.client_id is required")
	}
	redir := strings.TrimSpace(o.RedirectPath)
	if !strings.HasPrefix(redir, "/") || strings.ContainsAny(redir, " \t\r\n\x00") {
		return fmt.Errorf("invalid auth.oidc.redirect_path %q (must start with '/')", o.RedirectPath)
	}
	if !hasNonEmptyItem(o.AdminRoles) && !hasNonEmptyItem(o.OperatorRoles) && !hasNonEmptyItem(o.ViewerRoles) {
		return errors.New("auth.oidc requires at least one entry in admin_roles, operator_roles, or viewer_roles")
	}
	return nil
}

func validateSPNEGOConfig(s SPNEGOConfig) error {
	if _, err := adkrb.ValidateSPN(s.ServicePrincipal); err != nil {
		return fmt.Errorf("invalid auth.spnego.service_principal %q: %w", s.ServicePrincipal, err)
	}
	kt := strings.TrimSpace(s.KeytabFile)
	if kt == "" || strings.ContainsRune(kt, '\x00') {
		return errors.New("auth.spnego.keytab_file is required and must not contain NUL bytes")
	}
	if strings.TrimSpace(s.Domain) == "" {
		return errors.New("auth.spnego.domain is required")
	}
	if !hasNonEmptyItem(s.AdminGroups) && !hasNonEmptyItem(s.OperatorGroups) && !hasNonEmptyItem(s.ViewerGroups) {
		return errors.New("auth.spnego requires at least one entry in admin_groups, operator_groups, or viewer_groups")
	}
	return nil
}

func (c Config) validateLogging() error {
	if _, err := logging.ParseLevel(c.Logging.Level); err != nil {
		return fmt.Errorf("logging.level: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(c.Logging.Format)) {
	case "", defaultLogFormat, "text":
		return nil
	default:
		return fmt.Errorf("invalid logging.format %q (want json or text)", c.Logging.Format)
	}
}

func hasNonEmptyItem(items []string) bool {
	for _, s := range items {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}
