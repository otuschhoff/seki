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
	krbclient "github.com/otuschhoff/gokrb5/v9/client"
	krbconfig "github.com/otuschhoff/gokrb5/v9/config"
	"github.com/otuschhoff/gokrb5/v9/credentials"
	"github.com/otuschhoff/gokrb5/v9/gssapi"
	"github.com/otuschhoff/gokrb5/v9/keytab"
	"github.com/otuschhoff/gokrb5/v9/spnego"
)

const (
	krb5ParamConfigFile         = "krb5-configfile"
	krb5ParamKeytabFile         = "krb5-keytabfile"
	krb5ParamCredCacheFile      = "krb5-credcachefile"
	krb5ParamRealm              = "krb5-realm"
	krb5ParamDNSLookupKDC       = "krb5-dnslookupkdc"
	krb5ParamUDPPreferenceLimit = "krb5-udppreferencelimit"
	krb5DNSTimeout              = 3 * time.Second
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
	return login, nil
}

func newKrb5V9Auth(cfg msdsn.Config) (integratedauth.IntegratedAuthenticator, error) {
	login, err := parseKrb5V9Login(cfg)
	if err != nil {
		return nil, err
	}
	return &krb5V9Auth{login: login}, nil
}

func (k *krb5V9Auth) InitialBytes() ([]byte, error) {
	krbCfg, err := loadKrb5V9Config(k.login)
	if err != nil {
		return nil, err
	}
	cl, err := buildKrb5V9Client(k.login, krbCfg)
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
		return krbclient.NewFromCCache(cc, krbCfg)
	}

	// 3. Explicit username + password.
	if login.username != "" && login.password != "" {
		if realm == "" {
			return nil, errors.New("krb5: realm is required with username/password")
		}
		return krbclient.NewWithPassword(login.username, realm, []byte(login.password), krbCfg)
	}

	// 4. Implicit/ambient credentials via native gokrb5/v9 resolvers, preferring keytab:
	//    a) Default client keytab (KRB5_CLIENT_KTNAME / default_client_keytab_name)
	if kt, err := keytab.LoadDefaultClient(krbCfg); err == nil && len(kt.Principals()) > 0 {
		if cl, cerr := clientFromKeytab(kt, login.username, realm, krbCfg); cerr == nil {
			return cl, nil
		}
	}
	//    b) Default keytab when KRB5_KTNAME is explicitly configured in the environment
	if strings.TrimSpace(os.Getenv("KRB5_KTNAME")) != "" {
		if kt, err := keytab.LoadDefault(krbCfg); err == nil && len(kt.Principals()) > 0 {
			if cl, cerr := clientFromKeytab(kt, login.username, realm, krbCfg); cerr == nil {
				return cl, nil
			}
		}
	}
	//    c) Default credential cache (KRB5CCNAME / default_ccache_name / OS default)
	cl, err := krbclient.NewFromDefaultCCache(krbCfg)
	if err != nil {
		return nil, fmt.Errorf("krb5: no usable keytab or default credential cache found: %w", err)
	}
	return cl, nil
}

func clientFromKeytab(kt *keytab.Keytab, username, realm string, krbCfg *krbconfig.Config) (*krbclient.Client, error) {
	if username == "" || realm == "" {
		principals := kt.Principals()
		if len(principals) == 0 {
			return nil, errors.New("krb5: keytab contains no principals")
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
	}
	if username == "" || realm == "" {
		return nil, errors.New("krb5: username and realm are required with keytab")
	}
	return krbclient.NewWithKeytab(username, realm, kt, krbCfg)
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
	return nil, fmt.Errorf("krb5 spnego verify failed: %w", status)
}

func (k *krb5V9Auth) Free() {
	if k.krbClient != nil {
		k.krbClient.Destroy()
		k.krbClient = nil
	}
}

func loadKrb5V9Config(login *krb5V9Login) (*krbconfig.Config, error) {
	var (
		cfg *krbconfig.Config
		err error
	)
	if login.configFile != "" {
		cfg, err = krbconfig.Load(login.configFile)
		if err != nil {
			return nil, fmt.Errorf("krb5: load config %q: %w", login.configFile, err)
		}
	} else {
		cfg, err = krbconfig.LoadDefault()
		if err != nil {
			return nil, fmt.Errorf("krb5: load default config: %w", err)
		}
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
	dnsCtx, cancel := context.WithTimeout(context.Background(), krb5DNSTimeout)
	defer cancel()
	cname, err := net.DefaultResolver.LookupCNAME(dnsCtx, strings.ToLower(host))
	if err != nil || cname == "" {
		return spn
	}
	return prefix + "/" + net.JoinHostPort(strings.TrimSuffix(cname, "."), port)
}
