package TimeAccess

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/microsoft/go-mssqldb/integratedauth"
	"github.com/microsoft/go-mssqldb/msdsn"
	krbclient "github.com/otuschhoff/gokrb5/v9/client"
	krbconfig "github.com/otuschhoff/gokrb5/v9/config"
	"github.com/otuschhoff/gokrb5/v9/credentials"
	"github.com/otuschhoff/gokrb5/v9/gssapi"
	"github.com/otuschhoff/gokrb5/v9/spnego"
)

const (
	krb5ParamConfigFile         = "krb5-configfile"
	krb5ParamKeytabFile         = "krb5-keytabfile"
	krb5ParamCredCacheFile      = "krb5-credcachefile"
	krb5ParamRealm              = "krb5-realm"
	krb5ParamDNSLookupKDC       = "krb5-dnslookupkdc"
	krb5ParamUDPPreferenceLimit = "krb5-udppreferencelimit"
	defaultKrb5ConfigPath       = "/etc/krb5.conf"
)

func init() {
	if err := integratedauth.SetIntegratedAuthenticationProvider("krb5", integratedauth.ProviderFunc(newKrb5V9Auth)); err != nil {
		panic(fmt.Errorf("register krb5 v9 integratedauth provider: %w", err))
	}
}

type krb5V9Login struct {
	configFile         string
	keytabFile         string
	credCache          string
	realm              string
	username           string
	password           string
	serverSPN          string
	dnsLookupKDC       bool
	udpPreferenceLimit int
}

type krb5V9Auth struct {
	login      *krb5V9Login
	krbClient  *krbclient.Client
	spnegoInit *spnego.SPNEGO
}

var _ integratedauth.IntegratedAuthenticator = (*krb5V9Auth)(nil)

func newKrb5V9Auth(cfg msdsn.Config) (integratedauth.IntegratedAuthenticator, error) {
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
	if login.configFile == "" {
		login.configFile = strings.TrimSpace(os.Getenv("KRB5_CONFIG"))
	}
	if login.configFile == "" {
		login.configFile = defaultKrb5ConfigPath
	}

	if login.realm == "" {
		if user, rlm, ok := strings.Cut(login.username, "@"); ok {
			login.username = user
			login.realm = rlm
		}
	}

	if v, ok := cfg.Parameters[krb5ParamDNSLookupKDC]; ok {
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return nil, fmt.Errorf("invalid %q parameter %q: %w", krb5ParamDNSLookupKDC, v, err)
		}
		login.dnsLookupKDC = parsed
	}
	if v, ok := cfg.Parameters[krb5ParamUDPPreferenceLimit]; ok {
		parsed, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("invalid %q parameter %q: %w", krb5ParamUDPPreferenceLimit, v, err)
		}
		login.udpPreferenceLimit = parsed
	}

	if login.username != "" && login.password == "" && login.keytabFile == "" {
		login.keytabFile = strings.TrimSpace(os.Getenv("KRB5_KTNAME"))
	}
	if login.credCache == "" {
		login.credCache = strings.TrimSpace(os.Getenv("KRB5CCNAME"))
	}
	if login.username == "" && login.keytabFile == "" && login.credCache == "" {
		return nil, errors.New("krb5: no credentials configured (set KRB5CCNAME, krb5-credcachefile, krb5-keytabfile, or user/password)")
	}
	return &krb5V9Auth{login: login}, nil
}

func (k *krb5V9Auth) InitialBytes() ([]byte, error) {
	krbCfg, err := loadKrb5V9Config(k.login)
	if err != nil {
		return nil, err
	}
	realm := k.login.realm
	if realm == "" {
		realm = krbCfg.LibDefaults.DefaultRealm
	}

	var cl *krbclient.Client
	switch {
	case k.login.username != "" && k.login.password != "":
		if realm == "" {
			return nil, errors.New("krb5: realm is required with username/password")
		}
		cl, err = krbclient.NewWithPassword(k.login.username, realm, []byte(k.login.password), krbCfg)
	case k.login.keytabFile != "":
		if k.login.username == "" || realm == "" {
			return nil, errors.New("krb5: username and realm are required with keytab")
		}
		cl, err = krbclient.NewWithKeytabFile(k.login.username, realm, k.login.keytabFile, krbCfg)
	case k.login.credCache != "":
		cc, cerr := credentials.LoadCCache(k.login.credCache)
		if cerr != nil {
			return nil, fmt.Errorf("krb5: load credential cache %q: %w", k.login.credCache, cerr)
		}
		cl, err = krbclient.NewFromCCache(cc, krbCfg)
	default:
		cl, err = krbclient.NewFromDefaultCCache(krbCfg)
	}
	if err != nil {
		return nil, err
	}
	if err := cl.Login(); err != nil {
		cl.Destroy()
		return nil, err
	}

	k.krbClient = cl
	k.spnegoInit = spnego.NewInitiator(cl, canonicalizeKrb5SPN(k.login.serverSPN))
	tkn, err := k.spnegoInit.InitSecContext()
	if err != nil {
		k.Free()
		return nil, err
	}
	return tkn.Marshal()
}

func (k *krb5V9Auth) NextBytes(in []byte) ([]byte, error) {
	var resp spnego.SPNEGOToken
	if err := resp.Unmarshal(in); err != nil {
		return nil, err
	}
	ok, status := resp.Verify()
	if ok || status.Code == gssapi.StatusContinueNeeded {
		return nil, nil
	}
	return nil, fmt.Errorf("krb5 spnego verify failed: %+v", status)
}

func (k *krb5V9Auth) Free() {
	if k.krbClient != nil {
		k.krbClient.Destroy()
		k.krbClient = nil
	}
}

func loadKrb5V9Config(login *krb5V9Login) (*krbconfig.Config, error) {
	f, err := os.Open(login.configFile)
	if err != nil {
		return nil, fmt.Errorf("krb5: open config %q: %w", login.configFile, err)
	}
	defer f.Close()

	cfg, err := krbconfig.NewFromReader(f)
	if err != nil {
		return nil, fmt.Errorf("krb5: parse config %q: %w", login.configFile, err)
	}
	cfg.LibDefaults.DNSLookupKDC = login.dnsLookupKDC
	cfg.LibDefaults.UDPPreferenceLimit = login.udpPreferenceLimit
	return cfg, nil
}

func canonicalizeKrb5SPN(spn string) string {
	prefix, rest, ok := strings.Cut(spn, "/")
	if !ok {
		return spn
	}
	host, port, err := net.SplitHostPort(rest)
	if err != nil {
		return spn
	}
	cname, err := net.LookupCNAME(strings.ToLower(host))
	if err != nil || cname == "" {
		return spn
	}
	return prefix + "/" + net.JoinHostPort(strings.TrimSuffix(cname, "."), port)
}
