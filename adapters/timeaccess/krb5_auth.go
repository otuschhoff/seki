package TimeAccess

import (
	"context"
	"fmt"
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
	krb5ParamConfigFile = "krb5-configfile"
	krb5ParamKeytabFile = "krb5-keytabfile"
	//nolint:gosec // G101: DSN parameter name, not a hardcoded credential
	krb5ParamCredCacheFile      = "krb5-credcachefile"
	krb5ParamRealm              = "krb5-realm"
	krb5ParamDNSLookupKDC       = "krb5-dnslookupkdc"
	krb5ParamUDPPreferenceLimit = "krb5-udppreferencelimit"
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
	login     *krb5V9Login
	initiator *adcli.GSSAPIInitiator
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

func (l *krb5V9Login) gssapiOptions() adcli.GSSAPIOptions {
	ktPath := l.keytabFile
	if ktPath == "" {
		ktPath = adcli.ResolveEnvKeytab()
	}
	return adcli.GSSAPIOptions{
		Client: adcli.ClientConfig{Domain: l.domain},
		Credentials: adcli.CredentialConfig{
			Realm:                l.realm,
			Principal:            strings.TrimSpace(l.username),
			Keytab:               ktPath,
			CCache:               l.credCache,
			Password:             l.password,
			AllowFallback:        true,
			InferKeytabPrincipal: true,
		},
		ConfigFile:        l.configFile,
		ForceDNSLookupKDC: l.dnsLookupKDCSet && l.dnsLookupKDC,
		CanonicalizeSPN:   true,
		Timeout:           krb5AuthTimeout,
	}
}

func (k *krb5V9Auth) InitialBytes() ([]byte, error) {
	initr, err := adcli.NewGSSAPIInitiator(k.login.gssapiOptions())
	if err != nil {
		return nil, fmt.Errorf("krb5: %w", err)
	}
	tok, err := initr.InitialToken(context.Background(), k.login.serverSPN)
	if err != nil {
		_ = initr.Close(context.Background())
		return nil, fmt.Errorf("krb5: %w", err)
	}
	k.initiator = initr
	return tok, nil
}

func (k *krb5V9Auth) NextBytes(in []byte) ([]byte, error) {
	if k.initiator == nil {
		return nil, nil
	}
	out, err := k.initiator.Step(in)
	if err != nil {
		return nil, fmt.Errorf("krb5: %w", err)
	}
	return out, nil
}

func (k *krb5V9Auth) Free() {
	if k.initiator != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = k.initiator.Close(closeCtx)
		cancel()
		k.initiator = nil
	}
}
