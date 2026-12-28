package timeaccess

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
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
	mssqlSPNPrefix          = "MSSQLSvc/"

	krb5MinAuthTimeout     = 1 * time.Second
	krb5DefaultAuthTimeout = 10 * time.Second
	krb5MaxAuthTimeout     = 60 * time.Second
	krb5CloseTimeout       = 2 * time.Second
)

//nolint:gochecknoinits // registers the adkit Kerberos provider with go-mssqldb integratedauth at import time
func init() {
	provider := &krb5AuthProvider{pool: adcli.NewGSSAPIPool(adcli.GSSAPIPoolOptions{})}
	if err := integratedauth.SetIntegratedAuthenticationProvider(dsnAuthKrb5, provider); err != nil {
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
		return nil, err
	}
	return &krb5Auth{pool: p.pool, login: login}, nil
}

type krb5Auth struct {
	pool  *adcli.GSSAPIPool
	login krb5Login

	mu             sync.Mutex
	freed          bool
	handshakeGen   uint64
	cancelInFlight context.CancelFunc
	initiator      *adcli.GSSAPIInitiator
}

var _ integratedauth.IntegratedAuthenticator = (*krb5Auth)(nil)

func parseKrb5Login(cfg msdsn.Config) (krb5Login, error) {
	authTimeout := krb5DefaultAuthTimeout
	if cfg.DialTimeout > 0 {
		authTimeout = min(max(cfg.DialTimeout, krb5MinAuthTimeout), krb5MaxAuthTimeout)
	}
	login := krb5Login{
		configFile:   strings.TrimSpace(cfg.Parameters[krb5ParamConfigFile]),
		keytabFile:   strings.TrimSpace(cfg.Parameters[krb5ParamKeytabFile]),
		credCache:    strings.TrimSpace(cfg.Parameters[krb5ParamCredCacheFile]),
		serverSPN:    deriveServerSPN(cfg),
		dnsLookupKDC: true,
		authTimeout:  authTimeout,
	}

	for _, pf := range []struct{ name, val string }{
		{krb5ParamConfigFile, login.configFile},
		{krb5ParamKeytabFile, login.keytabFile},
		{krb5ParamCredCacheFile, login.credCache},
	} {
		if strings.ContainsRune(pf.val, 0) {
			return krb5Login{}, fmt.Errorf("invalid %q parameter: contains NUL byte", pf.name)
		}
	}
	if login.serverSPN != "" {
		if _, err := adkrb.ValidateSPN(login.serverSPN); err != nil {
			return krb5Login{}, fmt.Errorf("invalid SQL server SPN %q: %w", login.serverSPN, err)
		}
	}

	user, normRealm, err := adkrb.NormalizePrincipalAndRealm(cfg.User, cfg.Parameters[krb5ParamRealm])
	if err != nil {
		return krb5Login{}, fmt.Errorf("parse kerberos identity: %w", err)
	}
	login.username = user
	login.realm = normRealm
	login.password = cfg.Password
	if dom, domErr := hostinfo.ResolveDomain(login.realm, cfg.Host); domErr == nil {
		login.domain = dom
	}

	if err := parseKrb5TransportParams(cfg.Parameters, &login); err != nil {
		return krb5Login{}, err
	}
	return login, nil
}

func parseKrb5TransportParams(params map[string]string, login *krb5Login) error {
	if v, ok := params[krb5ParamDNSLookupKDC]; ok {
		parsed, err := strconv.ParseBool(strings.TrimSpace(v))
		if err != nil {
			return fmt.Errorf("invalid %q parameter %q: %w", krb5ParamDNSLookupKDC, v, err)
		}
		login.dnsLookupKDC = parsed
		login.dnsLookupKDCSet = true
	}
	if login.dnsLookupKDCSet && !login.dnsLookupKDC && login.configFile == "" {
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

// deriveServerSPN returns cfg.ServerSPN when explicitly supplied, or derives
// the standard MS-TDS SQL Server SPN matching go-mssqldb's generateSpn:
//   - Loopback IPs (127.0.0.1 / ::1) resolve to [os.Hostname]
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
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if hn, err := os.Hostname(); err == nil && strings.TrimSpace(hn) != "" {
			host = strings.TrimSpace(hn)
		}
	}
	if inst := strings.TrimSpace(cfg.Instance); inst != "" {
		return mssqlSPNPrefix + net.JoinHostPort(host, inst)
	}
	port := cfg.Port
	if port == 0 {
		port = mssqlDefaultPort
	}
	return mssqlSPNPrefix + net.JoinHostPort(host, strconv.FormatUint(port, 10))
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
		ForceDNSLookupKDC:  l.dnsLookupKDCSet && l.dnsLookupKDC,
		DisableDNSFallback: l.dnsLookupKDCSet && !l.dnsLookupKDC,
		CanonicalizeSPN:    true,
		Timeout:            timeout,
	}
}

type krb5HandshakeStart struct {
	gen       uint64
	cancel    context.CancelFunc
	opts      adcli.GSSAPIOptions
	serverSPN string
	pool      *adcli.GSSAPIPool
}

func (k *krb5Auth) beginHandshake() (context.Context, krb5HandshakeStart, error) {
	k.mu.Lock()
	if k.freed {
		k.mu.Unlock()
		return nil, krb5HandshakeStart{}, errors.New("krb5: authenticator already freed")
	}
	k.handshakeGen++
	gen := k.handshakeGen
	prevInitr := k.initiator
	k.initiator = nil
	prevCancel := k.cancelInFlight
	// go-mssqldb's IntegratedAuthenticator.InitialBytes takes no context;
	// adcli.GSSAPIInitiator enforces opts.Timeout internally while this
	// cancellable context lets Free() or a newer InitialBytes() abort an
	// in-flight exchange immediately.
	authCtx, cancel := context.WithCancel(context.Background())
	k.cancelInFlight = cancel
	start := krb5HandshakeStart{
		gen:       gen,
		cancel:    cancel,
		opts:      k.login.gssapiOptions(),
		serverSPN: k.login.serverSPN,
		pool:      k.pool,
	}
	// Drop password string reference for GC as soon as options are snapshotted
	// (Go strings are immutable and cannot be zeroed in-place).
	k.login.password = ""
	k.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	closeGSSAPIInitiator(prevInitr)
	return authCtx, start, nil
}

// InitialBytes acquires a Kerberos GSSAPI initial token without holding k.mu
// across blocking DNS/KDC network I/O, so concurrent [krb5Auth.Free] calls
// cancel an in-flight handshake immediately instead of blocking for the timeout.
// A monotonic handshakeGen counter prevents overlapping InitialBytes calls from
// clobbering each other's cancelInFlight handle or leaking an unclosed initiator.
func (k *krb5Auth) InitialBytes() ([]byte, error) {
	if k == nil {
		return nil, errors.New("krb5: authenticator is nil")
	}
	return recoverKrb5Error(func() ([]byte, error) {
		authCtx, start, err := k.beginHandshake()
		if err != nil {
			return nil, err
		}

		var (
			initr       *adcli.GSSAPIInitiator
			transferred bool
		)
		defer func() {
			start.cancel()
			k.mu.Lock()
			if k.handshakeGen == start.gen {
				k.cancelInFlight = nil
			}
			k.mu.Unlock()
			if !transferred {
				closeGSSAPIInitiator(initr)
			}
		}()

		initr, err = start.pool.NewInitiator(start.opts)
		var tok []byte
		if err == nil {
			tok, err = initr.InitialToken(authCtx, start.serverSPN)
		}

		k.mu.Lock()
		freed := k.freed
		superseded := k.handshakeGen != start.gen
		if err == nil && !freed && !superseded {
			k.initiator = initr
			transferred = true
		}
		k.mu.Unlock()

		if err != nil {
			return nil, fmt.Errorf("krb5: %w", err)
		}
		if freed {
			return nil, errors.New("krb5: authenticator freed during handshake")
		}
		if superseded {
			return nil, errors.New("krb5: handshake superseded by concurrent InitialBytes")
		}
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
		if k.freed {
			if len(in) == 0 {
				return nil, nil
			}
			return nil, errors.New("krb5: authenticator already freed")
		}
		if k.initiator == nil {
			if len(in) == 0 {
				return nil, nil
			}
			return nil, errors.New("krb5: NextBytes called without an active GSSAPI context")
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
	k.freed = true
	k.handshakeGen++
	cancel := k.cancelInFlight
	k.cancelInFlight = nil
	initr := k.initiator
	k.initiator = nil
	k.login.password = ""
	k.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	closeGSSAPIInitiator(initr)
}

func closeGSSAPIInitiator(initr *adcli.GSSAPIInitiator) {
	if initr == nil {
		return
	}
	defer func() { _ = recover() }()
	closeCtx, cancel := context.WithTimeout(context.Background(), krb5CloseTimeout)
	_ = initr.Close(closeCtx)
	cancel()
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
				// Keep the returned error single-line so stack paths are not leaked into CLI/API error tables.
				err = fmt.Errorf("krb5: recovered panic: %v", r)
			}
		}()
		out, err = fn()
	}()
	return out, err
}
