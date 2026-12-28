package TimeAccess

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/microsoft/go-mssqldb/integratedauth"
	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/otuschhoff/adkit/adcli"
	"github.com/otuschhoff/adkit/adclient"
	"github.com/otuschhoff/adkit/addns"
	"github.com/otuschhoff/adkit/hostinfo"
	adkrb "github.com/otuschhoff/adkit/kerberos"
	adkeytab "github.com/otuschhoff/adkit/kerberos/keytab"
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

//nolint:gochecknoinits // registers the adkit Kerberos provider with go-mssqldb integratedauth at import time
func init() {
	if err := integratedauth.SetIntegratedAuthenticationProvider("krb5", integratedauth.ProviderFunc(newKrb5V9Auth)); err != nil {
		panic(fmt.Errorf("register krb5 integratedauth provider: %w", err))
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
	login    *krb5V9Login
	adClient *adclient.Client
	creds    *adkrb.Credentials
	lease    *adkrb.Lease
	secCtx   adkrb.SecurityContext
	spn      string
}

var _ integratedauth.IntegratedAuthenticator = (*krb5V9Auth)(nil)

func parseKrb5V9Login(cfg msdsn.Config) (*krb5V9Login, error) {
	login := &krb5V9Login{
		configFile:         strings.TrimSpace(cfg.Parameters[krb5ParamConfigFile]),
		keytabFile:         strings.TrimSpace(cfg.Parameters[krb5ParamKeytabFile]),
		credCache:          strings.TrimSpace(cfg.Parameters[krb5ParamCredCacheFile]),
		realm:              strings.TrimSpace(cfg.Parameters[krb5ParamRealm]),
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
	if dom, err := hostinfo.ResolveDomain(login.realm, cfg.Host); err == nil {
		login.domain = dom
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

func resolveAdkitKeytabPath(login *krb5V9Login) string {
	for _, candidate := range []string{
		login.keytabFile,
		os.Getenv("KRB5_CLIENT_KTNAME"),
		os.Getenv("KRB5_KTNAME"),
	} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func resolveAdkitKeytabOptions(rawPath, username, realm string) (adkrb.Options, error) {
	absKT, err := adkeytab.ResolvePath(rawPath)
	if err != nil {
		return adkrb.Options{}, fmt.Errorf("krb5: resolve keytab %q: %w", rawPath, err)
	}
	entries, err := adkeytab.Inspect(absKT)
	if err != nil {
		return adkrb.Options{}, fmt.Errorf("krb5: inspect keytab %q: %w", absKT, err)
	}
	sel, err := adkeytab.SelectAccountPrincipal(entries, username, realm)
	if err != nil {
		return adkrb.Options{}, fmt.Errorf("krb5: keytab %q: %w", absKT, err)
	}
	if realm == "" {
		if _, rlm, ok := strings.Cut(sel.Principal, "@"); ok && rlm != "" {
			realm = rlm
		}
	}
	return adkrb.Options{
		Source:    adkrb.SourceKeytab,
		Keytab:    absKT,
		Principal: sel.Principal,
		Realm:     realm,
	}, nil
}

// buildAdkitKerberosOptions translates a parsed SQL DSN login into adkit
// kerberos.Options using adkit/kerberos/keytab account-principal inference
// (reading no external krb5.conf/krb5.ini file unless explicitly supplied).
func buildAdkitKerberosOptions(login *krb5V9Login) (adkrb.Options, error) {
	realm := strings.ToUpper(strings.TrimSpace(login.realm))

	if ktPath := resolveAdkitKeytabPath(login); ktPath != "" {
		return resolveAdkitKeytabOptions(ktPath, login.username, realm)
	}
	if login.credCache != "" {
		opts, err := adcli.CredentialConfig{
			Source:    string(adkrb.SourceCCache),
			CCache:    login.credCache,
			Principal: strings.TrimSpace(login.username),
			Realm:     realm,
		}.Build()
		if err != nil {
			return adkrb.Options{}, fmt.Errorf("krb5: resolve ccache %q: %w", login.credCache, err)
		}
		return opts, nil
	}
	if login.username != "" && login.password != "" {
		opts, err := adcli.CredentialConfig{
			Source:    string(adkrb.SourcePassword),
			Principal: strings.TrimSpace(login.username),
			Password:  login.password,
			Realm:     realm,
		}.Build()
		if err != nil {
			return adkrb.Options{}, fmt.Errorf("krb5: build password credentials: %w", err)
		}
		return opts, nil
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

type adkitSQLAuthPlan struct {
	adOpts        adclient.ADOptions
	staticCreds   adkrb.Options
	useStaticKDCs bool
}

// buildAdkitSQLAuthPlan builds either an AD-DNS-discovered adclient.ADOptions
// plan (default, zero external krb5.conf/krb5.ini) or an explicit
// krb5-configfile static-KDC plan powered by adkit/kerberos.LoadConfigFile.
func buildAdkitSQLAuthPlan(login *krb5V9Login) (adkitSQLAuthPlan, error) {
	effective := *login
	var cfgFile adkrb.ConfigFile
	if effective.configFile != "" {
		loaded, err := adkrb.LoadConfigFile(effective.configFile)
		if err != nil {
			return adkitSQLAuthPlan{}, fmt.Errorf("krb5: %w", err)
		}
		cfgFile = loaded
		if effective.realm == "" && cfgFile.DefaultRealm != "" {
			effective.realm = cfgFile.DefaultRealm
		}
	}

	credOpts, err := buildAdkitKerberosOptions(&effective)
	if err != nil {
		return adkitSQLAuthPlan{}, err
	}

	// When an explicit krb5-configfile defines KDCs for the realm and the DSN
	// did not explicitly force dns_lookup_kdc=true, honor those explicit KDCs.
	if effective.configFile != "" && (!effective.dnsLookupKDCSet || !effective.dnsLookupKDC) {
		if kdcs := cfgFile.KDCs(credOpts.Realm); len(kdcs) > 0 {
			credOpts.KDCProvider = cfgFile.KDCProvider()
			return adkitSQLAuthPlan{
				staticCreds:   credOpts,
				useStaticKDCs: true,
			}, nil
		}
	}

	domain := strings.ToLower(strings.TrimSpace(credOpts.Realm))
	if domain == "" {
		domain = strings.ToLower(strings.TrimSpace(effective.domain))
	}
	if domain == "" {
		return adkitSQLAuthPlan{}, errors.New("krb5: Active Directory domain/realm could not be determined")
	}
	adOpts, err := adcli.ClientConfig{Domain: domain}.Build(credOpts)
	if err != nil {
		return adkitSQLAuthPlan{}, fmt.Errorf("krb5: build adkit client options: %w", err)
	}
	return adkitSQLAuthPlan{adOpts: adOpts}, nil
}

func (k *krb5V9Auth) InitialBytes() ([]byte, error) {
	plan, err := buildAdkitSQLAuthPlan(k.login)
	if err != nil {
		return nil, err
	}

	authCtx, cancel := context.WithTimeout(context.Background(), krb5AuthTimeout)
	defer cancel()

	var (
		adClient *adclient.Client
		creds    *adkrb.Credentials
		dnsCli   *addns.Client
	)
	if plan.useStaticKDCs {
		creds, err = adkrb.New(plan.staticCreds)
		if err != nil {
			return nil, fmt.Errorf("krb5: init adkit credentials: %w", err)
		}
	} else {
		adClient, err = adclient.NewAD(plan.adOpts)
		if err != nil {
			return nil, fmt.Errorf("krb5: init adkit client: %w", err)
		}
		creds = adClient.Credentials()
		dnsCli, _ = adClient.DNS()
	}

	cleanup := func() {
		if adClient != nil {
			_ = adClient.Close(authCtx)
		} else if creds != nil {
			_ = creds.Close(authCtx)
		}
	}

	spn := canonicalizeKrb5SPNWithDNS(authCtx, dnsCli, k.login.serverSPN)
	k.spn = spn

	lease, err := creds.Acquire(authCtx)
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("krb5: acquire credentials: %w", err)
	}
	secCtx, err := lease.NewSecurityContext(authCtx, spn)
	if err != nil {
		lease.Release()
		cleanup()
		return nil, fmt.Errorf("krb5: init security context for %q: %w", spn, err)
	}
	tok, _, err := secCtx.InitSecContext(spn, nil)
	if err != nil {
		_ = secCtx.DeleteSecContext()
		lease.Release()
		cleanup()
		return nil, fmt.Errorf("krb5: build GSSAPI token for %q: %w", spn, err)
	}
	k.adClient = adClient
	if adClient == nil {
		k.creds = creds
	}
	k.lease = lease
	k.secCtx = secCtx
	return tok, nil
}

func (k *krb5V9Auth) NextBytes(in []byte) ([]byte, error) {
	if k.secCtx == nil || len(in) == 0 {
		return nil, nil
	}
	out, _, err := k.secCtx.InitSecContext(k.spn, in)
	if err != nil {
		return nil, fmt.Errorf("krb5 continue security context: %w", err)
	}
	return out, nil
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
	if k.creds != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = k.creds.Close(closeCtx)
		cancel()
		k.creds = nil
	}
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
