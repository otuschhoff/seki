package TimeAccess

import (
	"context"
	"net/netip"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/otuschhoff/adkit/adclient"
	"github.com/otuschhoff/adkit/adtest"
	adkrb "github.com/otuschhoff/adkit/kerberos"
	adldap "github.com/otuschhoff/adkit/ldap"
	"github.com/otuschhoff/adkit/schema"
)

func TestParseADDirectoryConfigFromDSN(t *testing.T) {
	t.Setenv("USERDNSDOMAIN", "ENV.EXAMPLE.COM")
	ktPath := filepath.Join(t.TempDir(), "svc_seki.keytab")
	writeTestKeytab(t, ktPath, "svc_seki", "CORP.EXAMPLE.COM")

	// 1. Local SQL username/password login without krb5/winsspi must NOT enable AD lookup.
	if cfg, ok := parseADDirectoryConfigFromDSN("sqlserver://sa:secret@sql01.corp.example.com:1433?database=db", true); ok || cfg != nil {
		t.Fatalf("expected disabled AD config for local SQL login, got (%+v, %v)", cfg, ok)
	}

	// 2. Explicit authenticator=krb5 with FILE: keytab produces BulkReadProfile + SourceKeytab via adkit.
	krbCfg, ok := parseADDirectoryConfigFromDSN(
		"sqlserver://svc_seki@sql01.corp.example.com:1433?database=db&authenticator=krb5&krb5-realm=CORP.EXAMPLE.COM&krb5-keytabfile=FILE:"+ktPath,
		false,
	)
	if !ok || krbCfg == nil {
		t.Fatal("expected enabled AD config for krb5 DSN")
	}
	adOpts, err := krbCfg.clientCfg.BuildWithCredentials(krbCfg.credCfg)
	if err != nil {
		t.Fatalf("BuildWithCredentials(krb5): %v", err)
	}
	if adOpts.DNS.Domain != "corp.example.com" ||
		adOpts.Credentials.Source != adkrb.SourceKeytab ||
		adOpts.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" ||
		!adOpts.ReadProfile.IgnoreSearchReferences {
		t.Fatalf("unexpected krb5 ADOptions: domain=%q creds=%+v profile=%+v", adOpts.DNS.Domain, adOpts.Credentials, adOpts.ReadProfile)
	}

	// 3. Keytab + password together prefers keytab via adkit auto precedence.
	bothCfg, ok := parseADDirectoryConfigFromDSN(
		"sqlserver://svc_seki:ignored@sql01.corp.example.com:1433?database=db&authenticator=krb5&krb5-keytabfile="+ktPath,
		false,
	)
	if !ok {
		t.Fatal("expected enabled AD config for krb5 keytab+password DSN")
	}
	bothOpts, err := bothCfg.clientCfg.BuildWithCredentials(bothCfg.credCfg)
	if err != nil || bothOpts.Credentials.Source != adkrb.SourceKeytab {
		t.Fatalf("expected keytab precedence over password, got (%+v, %v)", bothOpts.Credentials, err)
	}

	// 4. Bare passwordless DSN enables AD auto-discovery on SSPI-capable hosts, disabled on non-SSPI hosts.
	if _, ok := parseADDirectoryConfigFromDSN("sqlserver://sql01.corp.example.com:1433?database=db", false); ok {
		t.Fatal("expected disabled AD config for bare DSN when SSPI unsupported")
	}
	autoSSPI, ok := parseADDirectoryConfigFromDSN("sqlserver://sql01.corp.example.com:1433?database=db", true)
	if !ok || autoSSPI.clientCfg.Domain != "corp.example.com" || autoSSPI.credCfg.Source != "" {
		t.Fatalf("unexpected bare DSN SSPI auto config: (%+v, %v)", autoSSPI, ok)
	}

	// 5. Explicit authenticator=winsspi sets explicit SourceSSPI override and falls back to USERDNSDOMAIN for localhost.
	explicitSSPI, ok := parseADDirectoryConfigFromDSN("sqlserver://localhost:1433?database=db&authenticator=winsspi", true)
	if !ok {
		t.Fatal("expected enabled AD config for winsspi DSN")
	}
	sspiOpts, err := explicitSSPI.clientCfg.BuildWithCredentials(explicitSSPI.credCfg)
	if err != nil || sspiOpts.DNS.Domain != "env.example.com" || sspiOpts.Credentials.Source != adkrb.SourceSSPI {
		t.Fatalf("unexpected winsspi ADOptions: (%+v, %v)", sspiOpts, err)
	}
}

func TestMatchADBadgeUser_EndToEndWithAdkitUserIndexCache(t *testing.T) {
	t.Parallel()

	var rootDSECalls atomic.Int32
	var userSearchCalls atomic.Int32
	srv := adtest.New(t, adtest.Options{
		DNSNames: []string{"dc01.corp.example.com"},
		StartTLS: true,
		SearchHandler: func(_ context.Context, req adtest.SearchQuery) adtest.SearchReply {
			if req.BaseDN == "" && req.Scope == adldap.ScopeBaseObject {
				rootDSECalls.Add(1)
				return adtest.SearchReply{
					Entries: []adldap.Entry{adtest.NewEntry("", map[string][]string{
						schema.RootDSEDefaultNamingContext: {"DC=corp,DC=example,DC=com"},
						schema.RootDSEDNSHostName:          {"dc01.corp.example.com"},
					})},
				}
			}
			userSearchCalls.Add(1)
			return adtest.SearchReply{
				Entries: []adldap.Entry{
					adtest.NewEntry("CN=Jane Doe,OU=Users,DC=corp,DC=example,DC=com", map[string][]string{
						schema.AttrSAMAccountName:    {"JDoe"},
						schema.AttrMail:              {"jane.doe@example.com"},
						schema.AttrUserPrincipalName: {"jdoe@corp.example.com"},
						schema.AttrProxyAddresses:    {"SMTP:jane.doe@example.com", "smtp:j.doe@legacy.example.com"},
						schema.AttrGivenName:         {"Jane"},
						schema.AttrSurname:           {"Doe"},
						schema.AttrEmployeeNumber:    {"0042"},
					}),
					adtest.NewEntry("CN=Alex Smith 1,OU=Users,DC=corp,DC=example,DC=com", map[string][]string{
						schema.AttrSAMAccountName: {"asmith1"},
						schema.AttrMail:           {"alex.smith1@example.com"},
						schema.AttrGivenName:      {"Alex"},
						schema.AttrSurname:        {"Smith"},
					}),
					adtest.NewEntry("CN=Alex Smith 2,OU=Users,DC=corp,DC=example,DC=com", map[string][]string{
						schema.AttrSAMAccountName: {"asmith2"},
						schema.AttrMail:           {"alex.smith2@example.com"},
						schema.AttrGivenName:      {"Alex"},
						schema.AttrSurname:        {"Smith"},
					}),
				},
			}
		},
	})

	validity, cancel := context.WithCancel(t.Context())
	defer cancel()
	auth, err := adtest.NewAuthenticator(validity, "svc_seki@CORP.EXAMPLE.COM", "CORP.EXAMPLE.COM")
	if err != nil {
		t.Fatal(err)
	}
	ep := adclient.Endpoint{
		Hostname:  "dc01.corp.example.com",
		Port:      389,
		Addresses: []netip.Addr{netip.MustParseAddr("127.0.0.1")},
	}
	client, err := adclient.New(adclient.Options{
		Endpoint:       &ep,
		Authentication: auth,
		Realm:          "CORP.EXAMPLE.COM",
		Trust:          srv.Trust(),
		Protection:     "tls",
		DialContext:    srv.DialContext,
		ReadProfile:    adclient.BulkReadProfile(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close(t.Context()) }()

	cache, err := adclient.NewUserIndexCache(adclient.UserIndexCacheOptions{Client: client})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cache.Close(t.Context()) }()

	idx := cache.Get(t.Context())
	// Second Get hits cache with zero additional wire queries.
	_ = cache.Get(t.Context())
	if rootDSECalls.Load() != 1 || userSearchCalls.Load() != 1 {
		t.Fatalf("expected 1 RootDSE and 1 user search, got root=%d search=%d", rootDSECalls.Load(), userSearchCalls.Load())
	}

	cases := []struct {
		name  string
		entry BadgeDirectoryEntry
		want  string
	}{
		{name: "login DOMAIN\\user", entry: BadgeDirectoryEntry{LoginName: `CORP\jdoe`}, want: "jdoe"},
		{name: "proxy smtp email", entry: BadgeDirectoryEntry{Email: "j.doe@legacy.example.com"}, want: "jdoe"},
		{name: "employeeNumber strips leading zeros", entry: BadgeDirectoryEntry{EmployeeNo: 42}, want: "jdoe"},
		{name: "ambiguous full name rejected", entry: BadgeDirectoryEntry{FirstName: "Alex", DisplayName: "Smith"}, want: ""},
		{name: "ambiguous full name resolved by email", entry: BadgeDirectoryEntry{FirstName: "Alex", DisplayName: "Smith", Email: "alex.smith2@example.com"}, want: "asmith2"},
		{name: "zero employee number does not match", entry: BadgeDirectoryEntry{EmployeeNo: 0}, want: ""},
	}
	for _, tc := range cases {
		if got := matchADBadgeUser(idx, tc.entry); got != tc.want {
			t.Errorf("%s: matchADBadgeUser = %q, want %q", tc.name, got, tc.want)
		}
	}
}
