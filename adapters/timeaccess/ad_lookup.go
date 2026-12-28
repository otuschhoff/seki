package TimeAccess

import (
	"strconv"
	"strings"

	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/otuschhoff/adkit/adcli"
	"github.com/otuschhoff/adkit/adclient"
	"github.com/otuschhoff/adkit/directory"
	"github.com/otuschhoff/adkit/hostinfo"
	adkrb "github.com/otuschhoff/adkit/kerberos"
)

type adDirectoryConfig struct {
	clientCfg adcli.ClientConfig
	credCfg   adcli.CredentialConfig
}

func newADDirectoryCacheFromDSN(dsn string) *adclient.UserIndexCache {
	cfg, ok := parseADDirectoryConfigFromDSN(dsn, adkrb.SSPISupported())
	if !ok {
		return nil
	}
	cache, err := adclient.NewUserIndexCache(adclient.UserIndexCacheOptions{
		OpenClient: func() (*adclient.Client, error) {
			return cfg.clientCfg.Open(cfg.credCfg)
		},
	})
	if err != nil {
		return nil
	}
	return cache
}

// parseADDirectoryConfigFromDSN decides whether a go-mssqldb DSN uses AD
// integrated authentication (krb5, winsspi, or passwordless Windows SSPI) vs a
// local SQL Server login, and returns the adkit ClientConfig + CredentialConfig.
// Domain resolution, credential/SSPI auto-discovery, bulk referral-safe read
// limits, and cached RootDSE BaseDN lookup are all handled by adkit.
func parseADDirectoryConfigFromDSN(dsn string, sspiSupported bool) (*adDirectoryConfig, bool) {
	cfg, err := msdsn.Parse(dsn)
	if err != nil {
		return nil, false
	}
	auth := strings.ToLower(strings.TrimSpace(cfg.Parameters["authenticator"]))
	switch {
	case auth == "krb5":
		login, lerr := parseKrb5V9Login(cfg)
		if lerr != nil || (login.domain == "" && login.realm == "") {
			return nil, false
		}
		return &adDirectoryConfig{
			clientCfg: adcli.ClientConfig{
				Domain:      login.domain,
				ReadProfile: adclient.BulkReadProfile(),
			},
			credCfg: adcli.CredentialConfig{
				Realm:                login.realm,
				Principal:            strings.TrimSpace(login.username),
				Keytab:               login.keytabFile,
				CCache:               login.credCache,
				Password:             login.password,
				AllowFallback:        true,
				InferKeytabPrincipal: true,
			},
		}, true
	case sspiSupported && (auth == "winsspi" || (auth == "" && cfg.User == "" && cfg.Password == "")):
		domain, derr := hostinfo.ResolveDomain(cfg.Parameters[krb5ParamRealm], cfg.Host)
		if derr != nil || domain == "" {
			return nil, false
		}
		var sourceOverride string
		if auth == "winsspi" {
			sourceOverride = string(adkrb.SourceSSPI)
		}
		return &adDirectoryConfig{
			clientCfg: adcli.ClientConfig{
				Domain:      domain,
				ReadProfile: adclient.BulkReadProfile(),
			},
			credCfg: adcli.CredentialConfig{
				Source:        sourceOverride,
				Realm:         strings.ToUpper(domain),
				AllowFallback: sourceOverride == "",
			},
		}, true
	default:
		return nil, false
	}
}

// matchADBadgeUser correlates a TimeAccess badge directory entry to an
// unambiguous lowercased AD sAMAccountName using adkit's directory.UserIndex.
func matchADBadgeUser(idx *directory.UserIndex, e BadgeDirectoryEntry) string {
	var empID string
	if e.EmployeeNo > 0 {
		empID = strconv.Itoa(e.EmployeeNo)
	}
	return idx.Match(directory.UserMatchQuery{
		Login:      e.LoginName,
		Email:      e.Email,
		EmployeeID: empID,
		GivenName:  e.FirstName,
		Surname:    e.DisplayName,
	})
}
