package TimeAccess

import (
	"context"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/otuschhoff/adkit/adclient"
	"github.com/otuschhoff/adkit/adtest"
	adkrb "github.com/otuschhoff/adkit/kerberos"
	adldap "github.com/otuschhoff/adkit/ldap"
	"github.com/otuschhoff/adkit/schema"
)

func TestNewADDirectoryCacheFromDSN_AutoDiscoveryAndOverrides(t *testing.T) {
	t.Setenv("USERDNSDOMAIN", "ENV.EXAMPLE.COM")

	// 1. Local SQL username/password login without krb5/winsspi must NOT enable AD lookup.
	if got := newADDirectoryCacheFromDSNWithSSPI("sqlserver://sa:secret@sql01.corp.example.com:1433?database=db", true); got != nil {
		t.Fatalf("expected nil AD cache for local SQL login, got %+v", got)
	}

	// 2. Explicit authenticator=krb5 resolves domain via hostinfo.ResolveDomain (explicit realm > host FQDN > env).
	krbCache := newADDirectoryCacheFromDSNWithSSPI(
		"sqlserver://svc_seki@sql01.corp.example.com:1433?database=db&authenticator=krb5&krb5-realm=REALM.EXAMPLE.COM",
		false,
	)
	if krbCache == nil || krbCache.domain != "realm.example.com" || krbCache.credSource != "" {
		t.Fatalf("krb5 explicit realm cache = %+v", krbCache)
	}
	krbHostCache := newADDirectoryCacheFromDSNWithSSPI(
		"sqlserver://svc_seki@sql01.corp.example.com:1433?database=db&authenticator=krb5",
		false,
	)
	if krbHostCache == nil || krbHostCache.domain != "corp.example.com" {
		t.Fatalf("krb5 host FQDN cache = %+v", krbHostCache)
	}

	// 3. Bare passwordless DSN enables AD auto-discovery on SSPI-capable hosts, disabled on non-SSPI hosts.
	if got := newADDirectoryCacheFromDSNWithSSPI("sqlserver://sql01.corp.example.com:1433?database=db", false); got != nil {
		t.Fatalf("expected nil cache for bare DSN when SSPI unsupported, got %+v", got)
	}
	autoSSPI := newADDirectoryCacheFromDSNWithSSPI("sqlserver://sql01.corp.example.com:1433?database=db", true)
	if autoSSPI == nil || autoSSPI.domain != "corp.example.com" || autoSSPI.credSource != "" {
		t.Fatalf("bare DSN SSPI auto cache = %+v", autoSSPI)
	}

	// 4. Explicit authenticator=winsspi sets explicit SourceSSPI override and falls back to USERDNSDOMAIN for localhost.
	explicitSSPI := newADDirectoryCacheFromDSNWithSSPI("sqlserver://localhost:1433?database=db&authenticator=winsspi", true)
	if explicitSSPI == nil || explicitSSPI.domain != "env.example.com" || explicitSSPI.credSource != string(adkrb.SourceSSPI) {
		t.Fatalf("explicit winsspi cache = %+v", explicitSSPI)
	}
}

func TestADUserIndexMatch(t *testing.T) {
	t.Parallel()

	idx := buildADUserIndex([]adUser{
		{
			SAMAccountName: "JDoe",
			Mail:           "john.doe@example.com",
			UPN:            "jdoe@example.com",
			ProxyEmails:    []string{"SMTP:john.doe@example.com", "smtp:j.doe@legacy.example.com"},
			GivenName:      "John",
			Surname:        "Doe",
			EmployeeNumber: "001042",
		},
		{
			SAMAccountName: "asmith1",
			Mail:           "alex.smith1@example.com",
			GivenName:      "Alex",
			Surname:        "Smith",
		},
		{
			SAMAccountName: "asmith2",
			Mail:           "alex.smith2@example.com",
			GivenName:      "Alex",
			Surname:        "Smith",
		},
		{
			SAMAccountName: "mmeier",
			Mail:           "maria.meier@example.com",
			GivenName:      "Maria",
			Surname:        "Meier",
			EmployeeID:     "5555",
		},
	})

	cases := []struct {
		name  string
		entry BadgeDirectoryEntry
		want  string
	}{
		{
			name:  "match by direct sAMAccountName login",
			entry: BadgeDirectoryEntry{LoginName: "JDOE"},
			want:  "jdoe",
		},
		{
			name:  "match by DOMAIN backslash login",
			entry: BadgeDirectoryEntry{LoginName: `EXAMPLE\jdoe`},
			want:  "jdoe",
		},
		{
			name:  "match by primary email",
			entry: BadgeDirectoryEntry{Email: "John.Doe@Example.com"},
			want:  "jdoe",
		},
		{
			name:  "match by proxy smtp email",
			entry: BadgeDirectoryEntry{Email: "j.doe@legacy.example.com"},
			want:  "jdoe",
		},
		{
			name:  "match by employeeNumber stripping leading zeros",
			entry: BadgeDirectoryEntry{EmployeeNo: 1042},
			want:  "jdoe",
		},
		{
			name:  "match by employeeID",
			entry: BadgeDirectoryEntry{EmployeeNo: 5555},
			want:  "mmeier",
		},
		{
			name:  "match by unambiguous givenName and surname",
			entry: BadgeDirectoryEntry{FirstName: "Maria", DisplayName: "Meier"},
			want:  "mmeier",
		},
		{
			name:  "ambiguous full name returns empty",
			entry: BadgeDirectoryEntry{FirstName: "Alex", DisplayName: "Smith"},
			want:  "",
		},
		{
			name:  "ambiguous full name resolved by email",
			entry: BadgeDirectoryEntry{FirstName: "Alex", DisplayName: "Smith", Email: "alex.smith2@example.com"},
			want:  "asmith2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := idx.Match(tc.entry); got != tc.want {
				t.Fatalf("Match(%+v) = %q, want %q", tc.entry, got, tc.want)
			}
		})
	}
}

func TestADDirectoryCache_SingleflightAndPanicRecovery(t *testing.T) {
	t.Parallel()

	var calls atomic.Int32
	gate := make(chan struct{})
	cache := &adDirectoryCache{
		login: &krb5V9Login{realm: "EXAMPLE.COM"},
		fetchFn: func(_ context.Context, _ *krb5V9Login) ([]adUser, error) {
			calls.Add(1)
			<-gate
			return []adUser{{SAMAccountName: "JDoe", Mail: "jdoe@example.com"}}, nil
		},
	}

	var wg sync.WaitGroup
	results := make([]*adUserIndex, 6)
	for i := range results {
		wg.Go(func() {
			results[i] = cache.getIndex(context.Background())
		})
	}
	close(gate)
	wg.Wait()

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced AD fetch, got %d", got)
	}
	for i, idx := range results {
		if idx == nil || idx.Match(BadgeDirectoryEntry{Email: "jdoe@example.com"}) != "jdoe" {
			t.Fatalf("caller %d got unexpected index: %v", i, idx)
		}
	}

	// Verify panic inside fetchFn degrades gracefully without crashing.
	panicCache := &adDirectoryCache{
		login: &krb5V9Login{realm: "EXAMPLE.COM"},
		fetchFn: func(_ context.Context, _ *krb5V9Login) ([]adUser, error) {
			panic("simulated asn1 panic")
		},
	}
	if idx := panicCache.getIndex(context.Background()); idx != nil {
		t.Fatalf("expected nil index on recovered panic, got %v", idx)
	}
}

func TestADDirectoryCache_BuildADOptions(t *testing.T) {
	t.Parallel()

	ktPath := filepath.Join(t.TempDir(), "svc_seki.keytab")
	writeTestKeytab(t, ktPath, "svc_seki", "CORP.EXAMPLE.COM")

	// 1. Keytab mode configures adkit keytab (with FILE: prefix) + referral-safe ReadProfile.
	ktCache := &adDirectoryCache{domain: "corp.example.com"}
	ktOpts, err := ktCache.buildADOptions(&krb5V9Login{
		username:   "svc_seki",
		realm:      "CORP.EXAMPLE.COM",
		keytabFile: "FILE:" + ktPath,
	})
	if err != nil {
		t.Fatalf("buildADOptions(keytab): %v", err)
	}
	if ktOpts.DNS.Domain != "corp.example.com" ||
		ktOpts.Credentials.Source != adkrb.SourceKeytab ||
		ktOpts.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" ||
		!ktOpts.ReadProfile.IgnoreSearchReferences {
		t.Fatalf("unexpected keytab ADOptions: domain=%q krb=%+v profile=%+v", ktOpts.DNS.Domain, ktOpts.Credentials, ktOpts.ReadProfile)
	}

	// 2. Explicit SSPI override configures adkit SourceSSPI safely even with nil login.
	sspiCache := &adDirectoryCache{domain: "corp.example.com", credSource: string(adkrb.SourceSSPI)}
	sspiOpts, err := sspiCache.buildADOptions(nil)
	if err != nil {
		t.Fatalf("buildADOptions(sspi): %v", err)
	}
	if sspiOpts.Credentials.Source != adkrb.SourceSSPI || sspiOpts.Credentials.Realm != "CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected SSPI ADOptions: %+v", sspiOpts.Credentials)
	}

	// 3. Keytab + password together in auto mode prefers keytab via adkit precedence.
	bothCache := &adDirectoryCache{domain: "corp.example.com"}
	bothOpts, err := bothCache.buildADOptions(&krb5V9Login{
		username:   "svc_seki",
		password:   "ignored",
		realm:      "CORP.EXAMPLE.COM",
		keytabFile: "FILE:" + ktPath,
	})
	if err != nil {
		t.Fatalf("buildADOptions(keytab+password): %v", err)
	}
	if bothOpts.Credentials.Source != adkrb.SourceKeytab {
		t.Fatalf("expected keytab precedence over password, got %q", bothOpts.Credentials.Source)
	}

	// 4. Password mode routes through adcli.CredentialConfig auto-discovery.
	pwCache := &adDirectoryCache{domain: "corp.example.com"}
	pwOpts, err := pwCache.buildADOptions(&krb5V9Login{
		username: "svc_seki",
		password: "secret",
		realm:    "CORP.EXAMPLE.COM",
	})
	if err != nil {
		t.Fatalf("buildADOptions(password): %v", err)
	}
	if pwOpts.Credentials.Source != adkrb.SourcePassword || pwOpts.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected password ADOptions: %+v", pwOpts.Credentials)
	}

	// 5. Missing domain returns clear error.
	emptyCache := &adDirectoryCache{}
	if _, err := emptyCache.buildADOptions(nil); err == nil {
		t.Fatal("expected error when AD domain cannot be determined")
	}
}

func TestFetchADUsersFromClient_AutoBaseDNAndCorrelation(t *testing.T) {
	t.Parallel()

	var rootDSECalls atomic.Int32
	var gotSearchBase string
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
			gotSearchBase = req.BaseDN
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
						schema.AttrEmployeeID:        {"EMP-42"},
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
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close(t.Context()) }()

	// First fetch resolves defaultNamingContext automatically via adkit; second reuses cached BaseDN.
	users, err := fetchADUsersFromClient(t.Context(), client)
	if err != nil {
		t.Fatalf("fetchADUsersFromClient(1): %v", err)
	}
	if _, err := fetchADUsersFromClient(t.Context(), client); err != nil {
		t.Fatalf("fetchADUsersFromClient(2): %v", err)
	}
	if gotSearchBase != "DC=corp,DC=example,DC=com" {
		t.Fatalf("search base = %q, want DC=corp,DC=example,DC=com", gotSearchBase)
	}
	if got := rootDSECalls.Load(); got != 1 {
		t.Fatalf("expected 1 cached RootDSE query across 2 user fetches, got %d", got)
	}
	idx := buildADUserIndex(users)
	if sam := idx.Match(BadgeDirectoryEntry{EmployeeNo: 42}); sam != "jdoe" {
		t.Fatalf("Match(EmployeeNo=42) = %q, want jdoe", sam)
	}
	if sam := idx.Match(BadgeDirectoryEntry{Email: "j.doe@legacy.example.com"}); sam != "jdoe" {
		t.Fatalf("Match(proxy email) = %q, want jdoe", sam)
	}
}
