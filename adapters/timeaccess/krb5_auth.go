package timeaccess

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/microsoft/go-mssqldb/integratedauth"
	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/otuschhoff/adkit/adcli"
	"github.com/otuschhoff/adkit/hostinfo"
	adkrb "github.com/otuschhoff/adkit/kerberos"
)

const (
	// Shared go-mssqldb DSN authentication parameter names and values (also used by ad_lookup.go).
	dsnParamAuthenticator = "authenticator"
	dsnAuthKrb5           = "krb5"
	dsnAuthWinSSPI        = "winsspi"

	krb5ParamConfigFile = "krb5-configfile"
	krb5ParamKeytabFile = "krb5-keytabfile"
	//nolint:gosec // G101: DSN parameter name, not a hardcoded credential
	krb5ParamCredCacheFile      = "krb5-credcachefile"
	krb5ParamRealm              = "krb5-realm"
	krb5ParamDNSLookupKDC       = "krb5-dnslookupkdc"
	krb5ParamUDPPreferenceLimit = "krb5-udppreferencelimit"

	mssqlDefaultPort uint64 = 1433
	mssqlSPNService         = "MSSQLSvc"

	krb5MinAuthTimeout     = 1 * time.Second
	krb5DefaultAuthTimeout = 10 * time.Second
	krb5MaxAuthTimeout     = 60 * time.Second
)

// krb5Error is a constant sentinel error type compatible with gochecknoglobals.
type krb5Error string

func (e krb5Error) Error() string { return string(e) }

const (
	errKrb5NilAuth    krb5Error = "krb5: authenticator is nil"
	errKrb5MissingSPN krb5Error = "krb5: SQL server SPN or host is required"
)

// kdcLookupMode encodes the three valid states of the optional
// krb5-dnslookupkdc DSN parameter without a dead default boolean.
type kdcLookupMode uint8

const (
	kdcLookupDefault kdcLookupMode = iota // static [realms] KDCs when configured, else AD DNS
	kdcLookupDNS                          // krb5-dnslookupkdc=true: force AD DNS KDC discovery
	kdcLookupStatic                       // krb5-dnslookupkdc=false: static KDCs only, fail closed
)

//nolint:gochecknoinits // registers the adkit Kerberos provider with go-mssqldb integratedauth at import time
func init() {
	provider := &krb5AuthProvider{pool: adcli.NewGSSAPIPool(adcli.GSSAPIPoolOptions{})}
	if err := integratedauth.SetIntegratedAuthenticationProvider(dsnAuthKrb5, provider); err != nil {
		panic(fmt.Errorf("register %s integratedauth provider: %w", dsnAuthKrb5, err))
	}
}

type krb5Login struct {
	configFile  string
	keytabFile  string
	credCache   string
	realm       string
	domain      string
	username    string
	password    string
	serverSPN   string
	kdcLookup   kdcLookupMode
	authTimeout time.Duration
}

// krb5AuthProvider implements [integratedauth.Provider] backed by a bounded,
// singleflight-coalesced [*adcli.GSSAPIPool] so pooled database/sql connections
// share AD-DNS discovery, cached canonical SPNs, and TGT/service tickets.
// Because go-mssqldb's global integratedauth registry has no unregister or
// shutdown hook, the registered pool is intentionally process-scoped.
type krb5AuthProvider struct {
	pool *adcli.GSSAPIPool
}

var _ integratedauth.Provider = (*krb5AuthProvider)(nil)

//nolint:ireturn // implements go-mssqldb integratedauth.Provider signature
func (p *krb5AuthProvider) GetIntegratedAuthenticator(cfg msdsn.Config) (integratedauth.IntegratedAuthenticator, error) {
	login, err := parseKrb5Login(cfg)
	if err != nil {
		return nil, fmt.Errorf("krb5: %w", err)
	}
	if login.serverSPN == "" {
		return nil, errKrb5MissingSPN
	}
	var pool *adcli.GSSAPIPool
	if p != nil {
		pool = p.pool
	}
	return &krb5Auth{exchange: pool.NewExchange(login.gssapiOptions(), login.serverSPN)}, nil
}

// krb5Auth adapts [*adcli.GSSAPIExchange] to go-mssqldb's
// [integratedauth.IntegratedAuthenticator] interface (whose InitialBytes,
// NextBytes, and Free method names are mandated by go-mssqldb). Lock-free KDC
// I/O, instant Free() cancellation, overlapping-start generation guards,
// password cleanup, and single-line panic recovery are handled by adkit.
type krb5Auth struct {
	exchange *adcli.GSSAPIExchange
}

var _ integratedauth.IntegratedAuthenticator = (*krb5Auth)(nil)

func (k *krb5Auth) InitialBytes() ([]byte, error) {
	if k == nil || k.exchange == nil {
		return nil, errKrb5NilAuth
	}
	tok, err := k.exchange.Start()
	if err != nil {
		return nil, fmt.Errorf("krb5: %w", err)
	}
	return tok, nil
}

func (k *krb5Auth) NextBytes(in []byte) ([]byte, error) {
	if k == nil || k.exchange == nil {
		return nil, errKrb5NilAuth
	}
	out, err := k.exchange.Step(in)
	if err != nil {
		return nil, fmt.Errorf("krb5: %w", err)
	}
	return out, nil
}

func (k *krb5Auth) Free() {
	if k == nil || k.exchange == nil {
		return
	}
	k.exchange.Close()
}

func parseKrb5Login(cfg msdsn.Config) (krb5Login, error) {
	// Keep Kerberos KDC auth bounded even when msdsn.Config.DialTimeout is zero
	// or negative (go-mssqldb uses negative DialTimeout to disable dial timeouts).
	authTimeout := krb5DefaultAuthTimeout
	if cfg.DialTimeout > 0 {
		authTimeout = min(max(cfg.DialTimeout, krb5MinAuthTimeout), krb5MaxAuthTimeout)
	}
	serverSPN, err := buildSQLServerSPN(cfg)
	if err != nil {
		return krb5Login{}, err
	}
	login := krb5Login{
		configFile:  strings.TrimSpace(cfg.Parameters[krb5ParamConfigFile]),
		keytabFile:  strings.TrimSpace(cfg.Parameters[krb5ParamKeytabFile]),
		credCache:   strings.TrimSpace(cfg.Parameters[krb5ParamCredCacheFile]),
		serverSPN:   serverSPN,
		kdcLookup:   kdcLookupDefault,
		authTimeout: authTimeout,
	}

	for _, pf := range []struct{ name, val string }{
		{krb5ParamConfigFile, login.configFile},
		{krb5ParamKeytabFile, login.keytabFile},
		{krb5ParamCredCacheFile, login.credCache},
	} {
		if strings.ContainsRune(pf.val, '\x00') {
			return krb5Login{}, fmt.Errorf("invalid %q parameter: contains NUL byte", pf.name)
		}
	}

	// Parse transport options before domain resolution so krb5-dnslookupkdc=true
	// enforces strict AD DNS realm syntax even when krb5-configfile is also set.
	if tpErr := parseKrb5TransportParams(cfg.Parameters, &login); tpErr != nil {
		return krb5Login{}, tpErr
	}

	user, normRealm, err := adkrb.NormalizePrincipalAndRealm(cfg.User, cfg.Parameters[krb5ParamRealm])
	if err != nil {
		return krb5Login{}, fmt.Errorf("parse kerberos identity: %w", err)
	}
	login.username = user
	login.realm = normRealm
	login.password = cfg.Password

	dom, domErr := hostinfo.ResolveDomain(login.realm, cfg.Host)
	requiresDNSRealm := login.configFile == "" || login.kdcLookup == kdcLookupDNS
	switch {
	case domErr == nil:
		login.domain = dom
	case login.realm != "" && requiresDNSRealm && !errors.Is(domErr, hostinfo.ErrHostDomainUnavailable):
		// Fail fast on syntactically invalid explicit AD realms (e.g. IP literals
		// or "localhost") when DNS KDC discovery will be used, while permitting
		// non-DNS realms backed by an explicit static krb5-configfile.
		return krb5Login{}, fmt.Errorf("invalid kerberos realm %q: %w", login.realm, domErr)
	}

	return login, nil
}

// buildSQLServerSPN delegates host normalization, loopback substitution, IPv6
// bracketing, and validation to [adkrb.BuildServiceSPN], applying only the
// MS-TDS endpoint precedence rule (named instance > TCP port, default 1433).
func buildSQLServerSPN(cfg msdsn.Config) (string, error) {
	if cfg.Port > math.MaxUint16 {
		return "", fmt.Errorf("invalid SQL server port %d (must be 0..%d)", cfg.Port, math.MaxUint16)
	}
	endpoint := strings.TrimSpace(cfg.Instance)
	if endpoint == "" {
		port := cfg.Port
		if port == 0 {
			port = mssqlDefaultPort
		}
		endpoint = strconv.FormatUint(port, 10)
	}
	spn, err := adkrb.BuildServiceSPN(cfg.ServerSPN, mssqlSPNService, cfg.Host, endpoint)
	if err != nil {
		return "", fmt.Errorf("invalid SQL server SPN: %w", err)
	}
	return spn, nil
}

func parseKrb5TransportParams(params map[string]string, login *krb5Login) error {
	if v, ok := params[krb5ParamDNSLookupKDC]; ok {
		parsed, err := strconv.ParseBool(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("invalid %q parameter %q: %w", krb5ParamDNSLookupKDC, v, err)
		}
		if parsed {
			login.kdcLookup = kdcLookupDNS
		} else {
			login.kdcLookup = kdcLookupStatic
		}
	}
	if login.kdcLookup == kdcLookupStatic && login.configFile == "" {
		return fmt.Errorf("%s=false requires %s to specify static KDCs", krb5ParamDNSLookupKDC, krb5ParamConfigFile)
	}
	// Validate legacy krb5-udppreferencelimit for DSN backwards compatibility;
	// adkit/kerberos uses RFC 4120 TCP KDC transport by design to avoid UDP PAC fragmentation.
	if v, ok := params[krb5ParamUDPPreferenceLimit]; ok {
		parsed, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || parsed < 0 {
			return fmt.Errorf("invalid %q parameter %q (expected non-negative integer)", krb5ParamUDPPreferenceLimit, v)
		}
	}
	return nil
}

// credentialConfig builds an adcli.CredentialConfig shared by both SQL Server
// Kerberos auth and AD user-enrichment lookups, honoring KRB5_CLIENT_KTNAME /
// KRB5_KTNAME when no explicit keytab is set.
func (l krb5Login) credentialConfig() adcli.CredentialConfig {
	ktPath := l.keytabFile
	if ktPath == "" {
		ktPath = adcli.ResolveEnvKeytab()
	}
	return adcli.CredentialConfig{
		Realm:                l.realm,
		Principal:            strings.TrimSpace(l.username),
		Keytab:               ktPath,
		CCache:               l.credCache,
		Password:             l.password,
		AllowFallback:        true,
		InferKeytabPrincipal: true,
	}
}

func (l krb5Login) gssapiOptions() adcli.GSSAPIOptions {
	timeout := l.authTimeout
	if timeout <= 0 {
		timeout = krb5DefaultAuthTimeout
	}
	return adcli.GSSAPIOptions{
		Client:             adcli.ClientConfig{Domain: l.domain},
		Credentials:        l.credentialConfig(),
		ConfigFile:         l.configFile,
		ForceDNSLookupKDC:  l.kdcLookup == kdcLookupDNS,
		DisableDNSFallback: l.kdcLookup == kdcLookupStatic,
		CanonicalizeSPN:    true,
		Timeout:            timeout,
	}
}
