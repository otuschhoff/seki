package TimeAccess

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/microsoft/go-mssqldb/integratedauth"
	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/otuschhoff/adkit/adcli"
	"github.com/otuschhoff/adkit/adclient"
	"github.com/otuschhoff/adkit/addns"
	adkrb "github.com/otuschhoff/adkit/kerberos"
	adkeytab "github.com/otuschhoff/adkit/kerberos/keytab"
	krbclient "github.com/otuschhoff/gokrb5/v9/client"
	krbconfig "github.com/otuschhoff/gokrb5/v9/config"
	"github.com/otuschhoff/gokrb5/v9/credentials"
	"github.com/otuschhoff/gokrb5/v9/gssapi"
	"github.com/otuschhoff/gokrb5/v9/keytab"
	"github.com/otuschhoff/gokrb5/v9/spnego"
)

const (
	krb5ParamConfigFile = "krb5-configfile"
	krb5ParamKeytabFile = "krb5-keytabfile"
	//nolint:gosec // G101: DSN parameter name, not a hardcoded credential
	krb5ParamCredCacheFile      = "krb5-credcachefile"
	krb5ParamRealm              = "krb5-realm"
	krb5ParamDNSLookupKDC       = "krb5-dnslookupkdc"
	krb5ParamUDPPreferenceLimit = "krb5-udppreferencelimit"
	krb5DNSTimeout              = 3 * time.Second
	krb5AuthTimeout             = 10 * time.Second
)

//nolint:gochecknoinits // registers the adkit/gokrb5 provider with go-mssqldb integratedauth at import time
func init() {
	if err := integratedauth.SetIntegratedAuthenticationProvider("krb5", integratedauth.ProviderFunc(newKrb5V9Auth)); err != nil {
		panic(fmt.Errorf("register krb5 v9 integratedauth provider: %w", err))
	}
}

type krb5V9Login struct {
	configFile            string
	keytabFile            string
	credCache             string
	realm                 string
	domain                string
	username              string
	password              string
	serverSPN             string
	dnsLookupKDC          bool
	dnsLookupKDCSet       bool
	udpPreferenceLimit    int
	udpPreferenceLimitSet bool
}

type krb5V9Auth struct {
	login      *krb5V9Login
	adClient   *adclient.Client
	lease      *adkrb.Lease
	secCtx     adkrb.SecurityContext
	krbClient  *krbclient.Client
	spnegoInit *spnego.SPNEGO
	spn        string
}

var _ integratedauth.IntegratedAuthenticator = (*krb5V9Auth)(nil)

func parseKrb5V9Login(cfg msdsn.Config) (*krb5V9Login, error) {
	login := &krb5V9Login{
		configFile:         strings.TrimSpace(cfg.Parameters[krb5ParamConfigFile]),
		keytabFile:         strings.TrimSpace(cfg.Parameters[krb5ParamKeytabFile]),
		credCache:          strings.TrimSpace(cfg.Parameters[krb5ParamCredCacheFile]),
		realm:              strings.TrimSpace(cfg.Parameters[krb5ParamRealm]),
		domain:             inferADDomain(cfg),
		username:           cfg.User,
		password:           cfg.Password,
		serverSPN:          cfg.ServerSPN,
		dnsLookupKDC:       true,
		udpPreferenceLimit: 1,
	}

	if login.realm == "" {
		if user, rlm, ok := strings.Cut(login.username, "@"); ok {
			login.username = user
			login.realm = rlm
		}
	}
	if login.realm != "" {
		normRealm, err := adkrb.ValidateRealm(login.realm)
		if err != nil {
			return nil, fmt.Errorf("invalid kerberos realm %q: %w", login.realm, err)
		}
		login.realm = normRealm
	}

	if v, ok := cfg.Parameters[krb5ParamDNSLookupKDC]; ok {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid %q parameter %q: %w", krb5ParamDNSLookupKDC, v, err)
		}
		login.dnsLookupKDC = parsed
		login.dnsLookupKDCSet = true
	}
	if v, ok := cfg.Parameters[krb5ParamUDPPreferenceLimit]; ok {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("invalid %q parameter %q: %w", krb5ParamUDPPreferenceLimit, v, err)
		}
		login.udpPreferenceLimit = parsed
		login.udpPreferenceLimitSet = true
	}
	return login, nil
}

//nolint:ireturn // implements go-mssqldb integratedauth.ProviderFunc signature
func newKrb5V9Auth(cfg msdsn.Config) (integratedauth.IntegratedAuthenticator, error) {
	login, err := parseKrb5V9Login(cfg)
	if err != nil {
		return nil, err
	}
	return &krb5V9Auth{login: login}, nil
}

func stripFilePrefix(raw string) string {
	s := strings.TrimSpace(raw)
	for _, prefix := range []string{"FILE:", "file:", "WRFILE:", "wrfile:"} {
		if strings.HasPrefix(s, prefix) {
			return strings.TrimSpace(s[len(prefix):])
		}
	}
	return s
}

func resolveAdkitKeytabPath(login *krb5V9Login) string {
	for _, candidate := range []string{
		login.keytabFile,
		os.Getenv("KRB5_CLIENT_KTNAME"),
		os.Getenv("KRB5_KTNAME"),
	} {
		if path := stripFilePrefix(candidate); path != "" {
			return path
		}
	}
	return ""
}

func inferKeytabRealm(entries []adkeytab.EntryMetadata, username string) string {
	if _, rlm, ok := strings.Cut(strings.TrimSpace(username), "@"); ok && rlm != "" {
		return strings.ToUpper(strings.TrimSpace(rlm))
	}
	for _, entry := range entries {
		if rlm := strings.TrimSpace(entry.Realm); rlm != "" {
			return strings.ToUpper(rlm)
		}
	}
	return ""
}

func selectKeytabPrincipal(entries []adkeytab.EntryMetadata, username, realm string) (string, error) {
	explicit := strings.TrimSpace(username)
	if explicit == "" {
		if accounts, err := adkeytab.AccountPrincipals(entries, realm); err == nil && len(accounts) == 1 {
			return accounts[0], nil
		}
		sel, err := adkeytab.SelectPrincipal(entries, "", "", realm)
		if err != nil {
			return "", fmt.Errorf("select default principal: %w", err)
		}
		return sel.Principal, nil
	}
	if !strings.Contains(explicit, "@") && realm != "" {
		if norm, err := adkeytab.NormalizePrincipal(explicit, realm); err == nil {
			explicit = norm
		}
	}
	sel, err := adkeytab.SelectPrincipal(entries, explicit, "", realm)
	if err != nil {
		return "", fmt.Errorf("select explicit principal %q: %w", explicit, err)
	}
	return sel.Principal, nil
}

func resolveAdkitKeytabOptions(ktPath, username, realm string) (adkrb.Options, error) {
	absKT, err := filepath.Abs(ktPath)
	if err != nil {
		return adkrb.Options{}, fmt.Errorf("krb5: resolve keytab %q: %w", ktPath, err)
	}
	entries, err := adkeytab.Inspect(absKT)
	if err != nil {
		return adkrb.Options{}, fmt.Errorf("krb5: inspect keytab %q: %w", absKT, err)
	}
	if realm == "" {
		realm = inferKeytabRealm(entries, username)
	}
	principal, err := selectKeytabPrincipal(entries, username, realm)
	if err != nil {
		return adkrb.Options{}, fmt.Errorf("krb5: keytab %q: %w", absKT, err)
	}
	if realm == "" {
		if _, rlm, ok := strings.Cut(principal, "@"); ok && rlm != "" {
			realm = rlm
		}
	}
	return adkrb.Options{
		Source:    adkrb.SourceKeytab,
		Keytab:    absKT,
		Principal: principal,
		Realm:     realm,
	}, nil
}

// buildAdkitKerberosOptions translates a parsed SQL DSN login into adkit
// kerberos.Options using adkit/kerberos/keytab principal inference (reading no
// external krb5.conf/krb5.ini file).
func buildAdkitKerberosOptions(login *krb5V9Login) (adkrb.Options, error) {
	realm := strings.ToUpper(strings.TrimSpace(login.realm))

	if ktPath := resolveAdkitKeytabPath(login); ktPath != "" {
		return resolveAdkitKeytabOptions(ktPath, login.username, realm)
	}
	if login.credCache != "" {
		ccPath, err := adkrb.ResolveFileCCacheFlag(login.credCache)
		if err != nil {
			return adkrb.Options{}, fmt.Errorf("krb5: resolve ccache %q: %w", login.credCache, err)
		}
		return adkrb.Options{
			Source: adkrb.SourceCCache,
			CCache: ccPath,
			Realm:  realm,
		}, nil
	}
	if login.username != "" && login.password != "" {
		principal := strings.TrimSpace(login.username)
		if realm != "" {
			norm, err := adkeytab.NormalizePrincipal(principal, realm)
			if err != nil {
				return adkrb.Options{}, fmt.Errorf("krb5: normalize principal %q: %w", principal, err)
			}
			principal = norm
		}
		return adkrb.Options{
			Source:    adkrb.SourcePassword,
			Principal: principal,
			Password:  login.password,
			Realm:     realm,
		}, nil
	}
	if ccPath, err := adkrb.ResolveFileCCacheFlag(""); err == nil && ccPath != "" {
		return adkrb.Options{
			Source: adkrb.SourceCCache,
			CCache: ccPath,
			Realm:  realm,
		}, nil
	}
	return adkrb.Options{
		Source: adkrb.SourceAuto,
		Realm:  realm,
	}, nil
}

// buildAdkitSQLOptions builds adkit ADOptions (AD-aware DNS bootstrap,
// site-aware KDC discovery, and Kerberos credential configuration) for SQL
// Server integrated authentication.
func buildAdkitSQLOptions(login *krb5V9Login) (adclient.ADOptions, error) {
	credOpts, err := buildAdkitKerberosOptions(login)
	if err != nil {
		return adclient.ADOptions{}, err
	}
	domain := strings.ToLower(strings.TrimSpace(credOpts.Realm))
	if domain == "" {
		domain = strings.ToLower(strings.TrimSpace(login.domain))
	}
	if domain == "" {
		return adclient.ADOptions{}, errors.New("krb5: Active Directory domain/realm could not be determined")
	}
	adOpts, err := adcli.ClientConfig{Domain: domain}.Build(credOpts)
	if err != nil {
		return adclient.ADOptions{}, fmt.Errorf("krb5: build adkit client options: %w", err)
	}
	return adOpts, nil
}

func (k *krb5V9Auth) InitialBytes() ([]byte, error) {
	// When an explicit krb5-configfile (e.g. krb5.ini) is configured, load it
	// directly so custom KDC/realm overrides are preserved.
	if k.login.configFile != "" {
		spn := canonicalizeKrb5SPN(k.login.serverSPN)
		k.spn = spn
		return k.initialBytesFromConfigFile(spn)
	}

	adOpts, err := buildAdkitSQLOptions(k.login)
	if err != nil {
		return nil, err
	}
	adClient, err := adclient.NewAD(adOpts)
	if err != nil {
		return nil, fmt.Errorf("krb5: init adkit client: %w", err)
	}
	authCtx, cancel := context.WithTimeout(context.Background(), krb5AuthTimeout)
	defer cancel()

	dnsCli, _ := adClient.DNS()
	spn := canonicalizeKrb5SPNWithDNS(authCtx, dnsCli, k.login.serverSPN)
	k.spn = spn

	lease, err := adClient.Credentials().Acquire(authCtx)
	if err != nil {
		_ = adClient.Close(authCtx)
		return nil, fmt.Errorf("krb5: acquire credentials: %w", err)
	}
	secCtx, err := lease.NewSecurityContext(authCtx, spn)
	if err != nil {
		lease.Release()
		_ = adClient.Close(authCtx)
		return nil, fmt.Errorf("krb5: init security context for %q: %w", spn, err)
	}
	tok, _, err := secCtx.InitSecContext(spn, nil)
	if err != nil {
		_ = secCtx.DeleteSecContext()
		lease.Release()
		_ = adClient.Close(authCtx)
		return nil, fmt.Errorf("krb5: build GSSAPI token for %q: %w", spn, err)
	}
	k.adClient = adClient
	k.lease = lease
	k.secCtx = secCtx
	return tok, nil
}

func (k *krb5V9Auth) initialBytesFromConfigFile(spn string) ([]byte, error) {
	krbCfg, err := loadKrb5V9Config(k.login)
	if err != nil {
		return nil, err
	}
	cl, err := buildKrb5V9Client(k.login, krbCfg)
	if err != nil {
		return nil, err
	}
	if err = cl.Login(); err != nil {
		cl.Destroy()
		return nil, fmt.Errorf("krb5 login: %w", err)
	}

	k.krbClient = cl
	k.spnegoInit = spnego.NewInitiator(cl, spn)
	tkn, err := k.spnegoInit.InitSecContext()
	if err != nil {
		k.Free()
		return nil, fmt.Errorf("krb5 SPNEGO InitSecContext: %w", err)
	}
	out, err := tkn.Marshal()
	if err != nil {
		k.Free()
		return nil, fmt.Errorf("krb5 SPNEGO marshal: %w", err)
	}
	return out, nil
}

// buildKrb5V9Client constructs a gokrb5/v9 client supporting all credential
// acquisition methods (keytab, credential cache, and username/password),
// preferring keytab whenever available.
func buildKrb5V9Client(login *krb5V9Login, krbCfg *krbconfig.Config) (*krbclient.Client, error) {
	realm := login.realm
	if realm == "" {
		realm = krbCfg.LibDefaults.DefaultRealm
	}

	// 1. Explicit keytab parameter (highest precedence).
	if login.keytabFile != "" {
		ktPath, _, err := keytab.ResolveName(login.keytabFile, krbCfg)
		if err != nil {
			return nil, fmt.Errorf("krb5: resolve keytab %q: %w", login.keytabFile, err)
		}
		kt, err := keytab.Load(ktPath)
		if err != nil {
			return nil, fmt.Errorf("krb5: load keytab %q: %w", ktPath, err)
		}
		return clientFromKeytab(kt, login.username, realm, krbCfg)
	}

	// 2. Explicit credential cache parameter (FILE, DIR, KCM, KEYRING, MEMORY).
	if login.credCache != "" {
		cc, err := credentials.LoadCCache(login.credCache)
		if err != nil {
			return nil, fmt.Errorf("krb5: load credential cache %q: %w", login.credCache, err)
		}
		cl, err := krbclient.NewFromCCache(cc, krbCfg)
		if err != nil {
			return nil, fmt.Errorf("krb5: client from ccache: %w", err)
		}
		return cl, nil
	}

	// 3. Explicit username + password.
	if login.username != "" && login.password != "" {
		if realm == "" {
			return nil, errors.New("krb5: realm is required with username/password")
		}
		cl, err := krbclient.NewWithPassword(login.username, realm, []byte(login.password), krbCfg)
		if err != nil {
			return nil, fmt.Errorf("krb5: client with password: %w", err)
		}
		return cl, nil
	}

	return buildImplicitKrb5V9Client(login.username, realm, krbCfg)
}

func buildImplicitKrb5V9Client(username, realm string, krbCfg *krbconfig.Config) (*krbclient.Client, error) {
	// 4a. Default client keytab (KRB5_CLIENT_KTNAME / default_client_keytab_name).
	if kt, err := keytab.LoadDefaultClient(krbCfg); err == nil && len(kt.Principals()) > 0 {
		if cl, cerr := clientFromKeytab(kt, username, realm, krbCfg); cerr == nil {
			return cl, nil
		}
	}
	// 4b. Default keytab when KRB5_KTNAME is explicitly configured in the environment.
	if strings.TrimSpace(os.Getenv("KRB5_KTNAME")) != "" {
		if kt, err := keytab.LoadDefault(krbCfg); err == nil && len(kt.Principals()) > 0 {
			if cl, cerr := clientFromKeytab(kt, username, realm, krbCfg); cerr == nil {
				return cl, nil
			}
		}
	}
	// 4c. Default credential cache (KRB5CCNAME / default_ccache_name / OS default).
	cl, err := krbclient.NewFromDefaultCCache(krbCfg)
	if err != nil {
		return nil, fmt.Errorf("krb5: no usable keytab or default credential cache found: %w", err)
	}
	return cl, nil
}

func resolveKeytabPrincipal(kt *keytab.Keytab, username, realm string) (string, string, error) {
	if username != "" && realm != "" {
		return username, realm, nil
	}
	principals := kt.Principals()
	if len(principals) == 0 {
		return "", "", errors.New("krb5: keytab contains no principals")
	}
	matched := principals[0]
	if username != "" {
		for _, p := range principals {
			if strings.EqualFold(strings.Join(p.Components, "/"), username) {
				matched = p
				break
			}
		}
	}
	if username == "" {
		username = strings.Join(matched.Components, "/")
	}
	if realm == "" {
		realm = matched.Realm
	}
	return username, realm, nil
}

func clientFromKeytab(kt *keytab.Keytab, username, realm string, krbCfg *krbconfig.Config) (*krbclient.Client, error) {
	username, realm, err := resolveKeytabPrincipal(kt, username, realm)
	if err != nil {
		return nil, err
	}
	if username == "" || realm == "" {
		return nil, errors.New("krb5: username and realm are required with keytab")
	}
	cl, err := krbclient.NewWithKeytab(username, realm, kt, krbCfg)
	if err != nil {
		return nil, fmt.Errorf("krb5: client with keytab: %w", err)
	}
	return cl, nil
}

func (k *krb5V9Auth) NextBytes(in []byte) ([]byte, error) {
	if k.secCtx != nil {
		if len(in) == 0 {
			return nil, nil
		}
		out, _, err := k.secCtx.InitSecContext(k.spn, in)
		if err != nil {
			return nil, fmt.Errorf("krb5 continue security context: %w", err)
		}
		return out, nil
	}
	var resp spnego.SPNEGOToken
	if err := resp.Unmarshal(in); err != nil {
		return nil, fmt.Errorf("krb5 SPNEGO unmarshal: %w", err)
	}
	ok, status := resp.Verify()
	if ok || status.Code == gssapi.StatusContinueNeeded {
		return nil, nil
	}
	return nil, fmt.Errorf("krb5 spnego verify failed: %w", status)
}

func (k *krb5V9Auth) Free() {
	if k.secCtx != nil {
		_ = k.secCtx.DeleteSecContext()
		k.secCtx = nil
	}
	if k.lease != nil {
		k.lease.Release()
		k.lease = nil
	}
	if k.adClient != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = k.adClient.Close(closeCtx)
		cancel()
		k.adClient = nil
	}
	if k.krbClient != nil {
		k.krbClient.Destroy()
		k.krbClient = nil
	}
}

// loadKrb5V9Config builds an in-memory Kerberos configuration using DNS SRV
// auto-discovery and modern Active Directory defaults by default (reading no
// external krb5.conf/krb5.ini file). When krb5-configfile is explicitly set in
// the SQL DSN, that file is loaded instead and its settings are preserved
// unless overridden by explicit DSN parameters.
func loadKrb5V9Config(login *krb5V9Login) (*krbconfig.Config, error) {
	if login.configFile != "" {
		cfg, err := krbconfig.Load(login.configFile)
		if err != nil {
			return nil, fmt.Errorf("krb5: load config %q: %w", login.configFile, err)
		}
		if login.dnsLookupKDCSet {
			cfg.LibDefaults.DNSLookupKDC = login.dnsLookupKDC
		}
		if login.udpPreferenceLimitSet {
			cfg.LibDefaults.UDPPreferenceLimit = login.udpPreferenceLimit
		}
		return cfg, nil
	}

	cfg := krbconfig.New()
	if rlm := strings.ToUpper(strings.TrimSpace(login.realm)); rlm != "" {
		cfg.LibDefaults.DefaultRealm = rlm
	}
	cfg.LibDefaults.DNSLookupKDC = login.dnsLookupKDC
	cfg.LibDefaults.DNSLookupRealm = true
	cfg.LibDefaults.UDPPreferenceLimit = login.udpPreferenceLimit
	cfg.LibDefaults.RDNS = false
	cfg.LibDefaults.Forwardable = true
	return cfg, nil
}

func canonicalizeKrb5SPNWithDNS(ctx context.Context, dnsCli *addns.Client, spn string) string {
	prefix, rest, ok := strings.Cut(spn, "/")
	if !ok {
		return spn
	}
	host, port, err := net.SplitHostPort(rest)
	if err != nil {
		return spn
	}
	if dnsCli != nil {
		dnsCtx, cancel := context.WithTimeout(ctx, krb5DNSTimeout)
		res, lookupErr := dnsCli.LookupHost(dnsCtx, strings.ToLower(host))
		cancel()
		if lookupErr == nil {
			if canonical := strings.TrimSuffix(strings.TrimSpace(res.Canonical), "."); canonical != "" {
				return prefix + "/" + net.JoinHostPort(canonical, port)
			}
		}
	}
	return canonicalizeKrb5SPNContext(ctx, spn)
}

func canonicalizeKrb5SPN(spn string) string {
	return canonicalizeKrb5SPNContext(context.Background(), spn)
}

func canonicalizeKrb5SPNContext(ctx context.Context, spn string) string {
	prefix, rest, ok := strings.Cut(spn, "/")
	if !ok {
		return spn
	}
	host, port, err := net.SplitHostPort(rest)
	if err != nil {
		return spn
	}
	dnsCtx, cancel := context.WithTimeout(ctx, krb5DNSTimeout)
	defer cancel()
	cname, err := net.DefaultResolver.LookupCNAME(dnsCtx, strings.ToLower(host))
	if err != nil || cname == "" {
		return spn
	}
	return prefix + "/" + net.JoinHostPort(strings.TrimSuffix(cname, "."), port)
}
