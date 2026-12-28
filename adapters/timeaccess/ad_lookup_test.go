package TimeAccess

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/microsoft/go-mssqldb/msdsn"
	adkrb "github.com/otuschhoff/adkit/kerberos"
)

func TestInferADDomain(t *testing.T) {
	t.Setenv("USERDNSDOMAIN", "ENV.EXAMPLE.COM")
	if got := inferADDomain(msdsn.Config{Host: "sql01.corp.example.com", Parameters: map[string]string{krb5ParamRealm: "REALM.EXAMPLE.COM"}}); got != "realm.example.com" {
		t.Fatalf("explicit realm = %q, want realm.example.com", got)
	}
	if got := inferADDomain(msdsn.Config{Host: "sql01.corp.example.com"}); got != "corp.example.com" {
		t.Fatalf("FQDN host = %q, want corp.example.com", got)
	}
	if got := inferADDomain(msdsn.Config{Host: "localhost"}); got != "env.example.com" {
		t.Fatalf("USERDNSDOMAIN fallback = %q, want env.example.com", got)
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

	// 2. SSPI mode configures adkit SourceSSPI safely even with nil login.
	sspiCache := &adDirectoryCache{domain: "corp.example.com", useSSPI: true}
	sspiOpts, err := sspiCache.buildADOptions(nil)
	if err != nil {
		t.Fatalf("buildADOptions(sspi): %v", err)
	}
	if sspiOpts.Credentials.Source != adkrb.SourceSSPI || sspiOpts.Credentials.Realm != "CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected SSPI ADOptions: %+v", sspiOpts.Credentials)
	}

	// 3. Password mode routes through adcli.CredentialConfig.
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

	// 4. Missing domain returns clear error.
	emptyCache := &adDirectoryCache{}
	if _, err := emptyCache.buildADOptions(nil); err == nil {
		t.Fatal("expected error when AD domain cannot be determined")
	}
}
