package timeaccess

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/microsoft/go-mssqldb/integratedauth"
	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/otuschhoff/adkit/adcli"
	"github.com/otuschhoff/adkit/hostinfo"
	adkrb "github.com/otuschhoff/adkit/kerberos"
)

const (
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
	mssqlSPNPrefix          = "MSSQLSvc/"

	krb5MinAuthTimeout     = 1 * time.Second
	krb5DefaultAuthTimeout = 10 * time.Second
	krb5MaxAuthTimeout     = 60 * time.Second
	krb5CloseTimeout       = 2 * time.Second
)

//nolint:gochecknoinits // registers the adkit Kerberos provider with go-mssqldb integratedauth at import time
func init() {
	if err := integratedauth.SetIntegratedAuthenticationProvider(dsnAuthKrb5, newKrb5AuthProvider()); err != nil {
		panic(fmt.Errorf("register %s integratedauth provider: %w", dsnAuthKrb5, err))
	}
}

type krb5Login struct {
	configFile      string
	keytabFile      string
	credCache       string
	realm           string
	domain          string
	username        string
	password        string
	serverSPN       string
	dnsLookupKDC    bool
	dnsLookupKDCSet bool
	authTimeout     time.Duration
}

// krb5AuthProvider implements [integratedauth.Provider] backed by a bounded,
// singleflight-coalesced [*adcli.GSSAPIPool] so pooled database/sql connections
// share AD-DNS discovery, cached canonical SPNs, and TGT/service tickets.
type krb5AuthProvider struct {
	pool *adcli.GSSAPIPool
}

var _ integratedauth.Provider = (*krb5AuthProvider)(nil)

func newKrb5AuthProvider() *krb5AuthProvider {
	return &krb5AuthProvider{pool: adcli.NewGSSAPIPool(adcli.GSSAPIPoolOptions{})}
}

//nolint:ireturn // implements go-mssqldb integratedauth.Provider signature
func (p *krb5AuthProvider) GetIntegratedAuthenticator(cfg msdsn.Config) (integratedauth.IntegratedAuthenticator, error) {
	login, err := parseKrb5Login(cfg)
	if err != nil {
		return nil, err
	}
	return &krb5Auth{pool: p.pool, login: login}, nil
}

type krb5Auth struct {
	pool  *adcli.GSSAPIPool
	login krb5Login

	mu        sync.Mutex
	initiator *adcli.GSSAPIInitiator
}

var _ integratedauth.IntegratedAuthenticator = (*krb5Auth)(nil)

func parseKrb5Login(cfg msdsn.Config) (krb5Login, error) {
	login := krb5Login{
		configFile:   strings.TrimSpace(cfg.Parameters[krb5ParamConfigFile]),
		keytabFile:   strings.TrimSpace(cfg.Parameters[krb5ParamKeytabFile]),
		credCache:    strings.TrimSpace(cfg.Parameters[krb5ParamCredCacheFile]),
		realm:        strings.TrimSpace(cfg.Parameters[krb5ParamRealm]),
		username:     strings.TrimSpace(cfg.User),
		password:     cfg.Password,
		serverSPN:    deriveServerSPN(cfg),
		dnsLookupKDC: true,
		authTimeout:  clampAuthTimeout(cfg.DialTimeout),
	}

	if login.realm == "" {
		if user, rlm, ok := strings.Cut(login.username, "@"); ok {
			login.username = strings.TrimSpace(user)
			login.realm = strings.TrimSpace(rlm)
		}
	}
	if login.realm != "" {
		normRealm, err := adkrb.ValidateRealm(login.realm)
		if err != nil {
			return krb5Login{}, fmt.Errorf("invalid kerberos realm %q: %w", login.realm, err)
		}
		login.realm = normRealm
	}
	if dom, err := hostinfo.ResolveDomain(login.realm, cfg.Host); err == nil {
		login.domain = dom
	}

	if v, ok := cfg.Parameters[krb5ParamDNSLookupKDC]; ok {
		parsed, err := strconv.ParseBool(strings.TrimSpace(v))
		if err != nil {
			return krb5Login{}, fmt.Errorf("invalid %q parameter %q: %w", krb5ParamDNSLookupKDC, v, err)
		}
		login.dnsLookupKDC = parsed
		login.dnsLookupKDCSet = true
	}
	if login.dnsLookupKDCSet && !login.dnsLookupKDC && login.configFile == "" {
		return krb5Login{}, fmt.Errorf("%s=false requires %s to specify static KDCs", krb5ParamDNSLookupKDC, krb5ParamConfigFile)
	}
	// Validate legacy krb5-udppreferencelimit for DSN backwards compatibility;
	// adkit/kerberos uses RFC 4120 TCP KDC transport by design to avoid UDP PAC fragmentation.
	if v, ok := cfg.Parameters[krb5ParamUDPPreferenceLimit]; ok {
		parsed, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || parsed < 0 {
			return krb5Login{}, fmt.Errorf("invalid %q parameter %q (expected non-negative integer)", krb5ParamUDPPreferenceLimit, v)
		}
	}
	return login, nil
}

// deriveServerSPN returns cfg.ServerSPN when explicitly supplied, or derives
// the standard MS-TDS SQL Server SPN:
//   - Named instance: "MSSQLSvc/<host>:<instance>"
//   - TCP port (default 1433): "MSSQLSvc/<host>:<port>"
func deriveServerSPN(cfg msdsn.Config) string {
	if explicit := strings.TrimSpace(cfg.ServerSPN); explicit != "" {
		return explicit
	}
	host := strings.TrimSuffix(strings.TrimSpace(cfg.Host), ".")
	if host == "" {
		return ""
	}
	if inst := strings.TrimSpace(cfg.Instance); inst != "" {
		return mssqlSPNPrefix + host + ":" + inst
	}
	port := cfg.Port
	if port == 0 {
		port = mssqlDefaultPort
	}
	return mssqlSPNPrefix + net.JoinHostPort(host, strconv.FormatUint(port, 10))
}

func clampAuthTimeout(dialTimeout time.Duration) time.Duration {
	if dialTimeout <= 0 {
		return krb5DefaultAuthTimeout
	}
	return min(max(dialTimeout, krb5MinAuthTimeout), krb5MaxAuthTimeout)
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
		Client:            adcli.ClientConfig{Domain: l.domain},
		Credentials:       l.credentialConfig(),
		ConfigFile:        l.configFile,
		ForceDNSLookupKDC: l.dnsLookupKDCSet && l.dnsLookupKDC,
		CanonicalizeSPN:   true,
		Timeout:           timeout,
	}
}

func (k *krb5Auth) InitialBytes() ([]byte, error) {
	if k == nil {
		return nil, errors.New("krb5: authenticator is nil")
	}
	return recoverKrb5Error(func() ([]byte, error) {
		k.mu.Lock()
		defer k.mu.Unlock()

		k.closeInitiatorLocked()

		opts := k.login.gssapiOptions()
		initr, err := k.pool.NewInitiator(opts)
		if err != nil {
			return nil, fmt.Errorf("krb5: %w", err)
		}
		authCtx, cancel := context.WithTimeout(context.Background(), opts.Timeout)
		defer cancel()
		tok, err := initr.InitialToken(authCtx, k.login.serverSPN)
		if err != nil {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), krb5CloseTimeout)
			_ = initr.Close(closeCtx)
			closeCancel()
			return nil, fmt.Errorf("krb5: %w", err)
		}
		k.initiator = initr
		k.login.password = ""
		return tok, nil
	})
}

func (k *krb5Auth) NextBytes(in []byte) ([]byte, error) {
	if k == nil {
		return nil, errors.New("krb5: authenticator is nil")
	}
	return recoverKrb5Error(func() ([]byte, error) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.initiator == nil {
			return nil, nil
		}
		out, err := k.initiator.Step(in)
		if err != nil {
			return nil, fmt.Errorf("krb5: %w", err)
		}
		return out, nil
	})
}

func (k *krb5Auth) Free() {
	if k == nil {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.closeInitiatorLocked()
	k.login.password = ""
}

func (k *krb5Auth) closeInitiatorLocked() {
	if k.initiator != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), krb5CloseTimeout)
		_ = k.initiator.Close(closeCtx)
		cancel()
		k.initiator = nil
	}
}

func recoverKrb5Error(fn func() ([]byte, error)) ([]byte, error) {
	var (
		out []byte
		err error
	)
	func() {
		defer func() {
			if r := recover(); r != nil {
				out = nil
				err = fmt.Errorf("krb5: recovered panic: %v\n%s", r, string(debug.Stack()))
			}
		}()
		out, err = fn()
	}()
	return out, err
}
