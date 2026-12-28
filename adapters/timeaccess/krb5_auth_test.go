package timeaccess

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/microsoft/go-mssqldb/integratedauth"
	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/otuschhoff/adkit/adcli"
	adkrb "github.com/otuschhoff/adkit/kerberos"

	"github.com/otuschhoff/seki/config"
)

// writeTestKeytab writes a valid Kerberos v0x0502 keytab file with a single
// AES256-CTS-HMAC-SHA1-96 (etype 18, 32-byte key) entry for principal@realm.
func writeTestKeytab(t *testing.T, path, principal, realm string) {
	t.Helper()

	var entry bytes.Buffer
	_ = binary.Write(&entry, binary.BigEndian, uint16(1)) // num_components = 1
	_ = binary.Write(&entry, binary.BigEndian, uint16(len(realm)))
	entry.WriteString(realm)
	_ = binary.Write(&entry, binary.BigEndian, uint16(len(principal)))
	entry.WriteString(principal)
	_ = binary.Write(&entry, binary.BigEndian, uint32(1))  // KRB5_NT_PRINCIPAL
	_ = binary.Write(&entry, binary.BigEndian, uint32(0))  // timestamp
	entry.WriteByte(1)                                     // vno8
	_ = binary.Write(&entry, binary.BigEndian, uint16(18)) // aes256-cts-hmac-sha1-96
	keyBytes := bytes.Repeat([]byte{0x42}, 32)
	_ = binary.Write(&entry, binary.BigEndian, uint16(len(keyBytes)))
	entry.Write(keyBytes)

	var file bytes.Buffer
	file.Write([]byte{0x05, 0x02}) // keytab format v2
	_ = binary.Write(&file, binary.BigEndian, int32(entry.Len()))
	file.Write(entry.Bytes())

	if err := os.WriteFile(path, file.Bytes(), 0o600); err != nil {
		t.Fatalf("write test keytab: %v", err)
	}
}

func TestIntegratedAuthRegistration(t *testing.T) {
	t.Parallel()

	cfg, err := msdsn.Parse("sqlserver://svc_seki@sql01.corp.example.com:1433?database=TimeAccess&authenticator=krb5&krb5-realm=CORP.EXAMPLE.COM")
	if err != nil {
		t.Fatalf("msdsn.Parse: %v", err)
	}
	auth, err := integratedauth.GetIntegratedAuthenticator(cfg)
	if err != nil || auth == nil {
		t.Fatalf("GetIntegratedAuthenticator(krb5) = (%v, %v)", auth, err)
	}
	auth.Free()

	// SQL authenticator fails fast when both Host and ServerSPN are empty.
	if _, err := integratedauth.GetIntegratedAuthenticator(msdsn.Config{
		Parameters: map[string]string{dsnParamAuthenticator: dsnAuthKrb5},
	}); !errors.Is(err, errKrb5MissingSPN) {
		t.Fatalf("expected errKrb5MissingSPN for empty host/SPN, got %v", err)
	}

	// Nil provider receiver is panic-safe and falls back to an unpooled exchange,
	// and validation errors carry the consistent "krb5: " prefix.
	var nilProvider *krb5AuthProvider
	unpooledAuth, err := nilProvider.GetIntegratedAuthenticator(msdsn.Config{
		Host: "sql01.corp.example.com",
		Port: 1433,
	})
	if err != nil || unpooledAuth == nil {
		t.Fatalf("nilProvider.GetIntegratedAuthenticator = (%v, %v), want non-nil auth", unpooledAuth, err)
	}
	unpooledAuth.Free()
	if _, err := nilProvider.GetIntegratedAuthenticator(msdsn.Config{
		Host: "sql01.corp.example.com",
		Port: 70000,
	}); err == nil || !strings.HasPrefix(err.Error(), "krb5: ") {
		t.Fatalf("expected krb5-prefixed error from GetIntegratedAuthenticator, got %v", err)
	}
}

func TestParseKrb5Login_Conformity(t *testing.T) {
	t.Parallel()

	// 1. user@REALM splits cleanly and derives standard MS-TDS default SPN.
	login, err := parseKrb5Login(msdsn.Config{
		User:        "svc_seki@corp.example.com",
		Host:        "sql01.corp.example.com.",
		DialTimeout: 25 * time.Second,
	})
	if err != nil {
		t.Fatalf("parseKrb5Login(user@realm): %v", err)
	}
	if login.username != "svc_seki" || login.realm != "CORP.EXAMPLE.COM" ||
		login.domain != "corp.example.com" ||
		login.serverSPN != "MSSQLSvc/sql01.corp.example.com:1433" ||
		login.kdcLookup != kdcLookupDefault ||
		login.authTimeout != 25*time.Second {
		t.Fatalf("unexpected parsed login: %+v", login)
	}

	// 2. Matching user@realm + krb5-realm normalizes cleanly; conflicting or malformed UPNs fail fast via adkit.
	matchedLogin, err := parseKrb5Login(msdsn.Config{
		User:       "svc_seki@corp.example.com",
		Host:       "sql01.corp.example.com",
		Parameters: map[string]string{krb5ParamRealm: "CORP.EXAMPLE.COM"},
	})
	if err != nil || matchedLogin.username != "svc_seki" || matchedLogin.realm != "CORP.EXAMPLE.COM" {
		t.Fatalf("matching user@realm + krb5-realm = (%+v, %v)", matchedLogin, err)
	}
	if _, err := parseKrb5Login(msdsn.Config{
		User:       "svc_seki@OTHER.EXAMPLE.COM",
		Host:       "sql01.corp.example.com",
		Parameters: map[string]string{krb5ParamRealm: "CORP.EXAMPLE.COM"},
	}); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected realm mismatch error, got %v", err)
	}
	for _, badUser := range []string{"svc@", "@CORP.EXAMPLE.COM", "a@b@CORP.EXAMPLE.COM", "svc\nuser"} {
		if _, err := parseKrb5Login(msdsn.Config{User: badUser, Host: "sql01.corp.example.com"}); err == nil {
			t.Fatalf("expected malformed principal %q to fail fast", badUser)
		}
	}

	// 3. SPN derivation matrix via adkrb.BuildServiceSPN + MS-TDS port/instance precedence.
	localHost, _ := os.Hostname()
	trimmedLocal := strings.TrimSuffix(strings.TrimSpace(localHost), ".")
	spnCases := []struct {
		name string
		cfg  msdsn.Config
		want string
	}{
		{name: "explicit ServerSPN wins", cfg: msdsn.Config{Host: "sql01.corp.example.com", Port: 1433, ServerSPN: "MSSQLSvc/custom.example.com:5000"}, want: "MSSQLSvc/custom.example.com:5000"},
		{name: "custom TCP port", cfg: msdsn.Config{Host: "sql01.corp.example.com", Port: 14330}, want: "MSSQLSvc/sql01.corp.example.com:14330"},
		{name: "named instance", cfg: msdsn.Config{Host: "sql01.corp.example.com", Instance: "SQLEXPRESS"}, want: "MSSQLSvc/sql01.corp.example.com:SQLEXPRESS"},
		{name: "IPv6 host + port bracketed", cfg: msdsn.Config{Host: "2001:db8::10", Port: 1433}, want: "MSSQLSvc/[2001:db8::10]:1433"},
		{name: "pre-bracketed IPv6 host + port not double-bracketed", cfg: msdsn.Config{Host: "[2001:db8::10]", Port: 1433}, want: "MSSQLSvc/[2001:db8::10]:1433"},
		{name: "pre-bracketed IPv6 host + named instance", cfg: msdsn.Config{Host: "[2001:db8::10]", Instance: "SQLEXPRESS"}, want: "MSSQLSvc/[2001:db8::10]:SQLEXPRESS"},
		{name: "IPv6 host with zone ID", cfg: msdsn.Config{Host: "fe80::1%eth0", Port: 1433}, want: "MSSQLSvc/[fe80::1%eth0]:1433"},
		{name: "literal localhost preserved verbatim", cfg: msdsn.Config{Host: "localhost", Port: 1433}, want: "MSSQLSvc/localhost:1433"},
		{name: "empty host yields empty SPN", cfg: msdsn.Config{}, want: ""},
	}
	if trimmedLocal != "" {
		spnCases = append(spnCases,
			struct {
				name string
				cfg  msdsn.Config
				want string
			}{name: "IPv4 loopback resolves to hostname", cfg: msdsn.Config{Host: "127.0.0.1", Port: 1433}, want: "MSSQLSvc/" + trimmedLocal + ":1433"},
			struct {
				name string
				cfg  msdsn.Config
				want string
			}{name: "IPv6 loopback resolves to hostname", cfg: msdsn.Config{Host: "::1", Port: 1433}, want: "MSSQLSvc/" + trimmedLocal + ":1433"},
			struct {
				name string
				cfg  msdsn.Config
				want string
			}{name: "pre-bracketed IPv6 loopback resolves to hostname", cfg: msdsn.Config{Host: "[::1]", Port: 1433}, want: "MSSQLSvc/" + trimmedLocal + ":1433"},
		)
	}
	for _, tc := range spnCases {
		got, serr := buildSQLServerSPN(tc.cfg)
		if serr != nil || got != tc.want {
			t.Errorf("%s: buildSQLServerSPN = (%q, %v), want (%q, nil)", tc.name, got, serr, tc.want)
		}
	}
	// Out-of-range TCP port and mismatched IPv6 brackets fail fast.
	if _, err := parseKrb5Login(msdsn.Config{Host: "sql01.corp.example.com", Port: 70000}); err == nil {
		t.Fatal("expected error for TCP port > 65535")
	}
	if _, err := parseKrb5Login(msdsn.Config{Host: "[2001:db8::10", Port: 1433}); err == nil {
		t.Fatal("expected error for mismatched IPv6 bracket in host")
	}

	// 4. DialTimeout clamping via parseKrb5Login (negative DialTimeout stays bounded at default).
	for _, tc := range []struct {
		in   time.Duration
		want time.Duration
	}{
		{-5 * time.Second, krb5DefaultAuthTimeout},
		{0, krb5DefaultAuthTimeout},
		{50 * time.Millisecond, krb5MinAuthTimeout},
		{10 * time.Minute, krb5MaxAuthTimeout},
		{25 * time.Second, 25 * time.Second},
	} {
		parsed, perr := parseKrb5Login(msdsn.Config{Host: "sql01.corp.example.com", DialTimeout: tc.in})
		if perr != nil || parsed.authTimeout != tc.want {
			t.Fatalf("DialTimeout(%v) = (%v, %v), want %v", tc.in, parsed.authTimeout, perr, tc.want)
		}
	}

	// 5. Reject NUL bytes in all file-path parameters and control characters in ServerSPN early.
	for _, param := range []string{krb5ParamConfigFile, krb5ParamKeytabFile, krb5ParamCredCacheFile} {
		if _, err := parseKrb5Login(msdsn.Config{
			Parameters: map[string]string{param: "bad\x00path"},
		}); err == nil {
			t.Fatalf("expected error for NUL byte in %s", param)
		}
	}
	if _, err := parseKrb5Login(msdsn.Config{
		ServerSPN: "MSSQLSvc/bad\r\nhost:1433",
	}); err == nil {
		t.Fatal("expected error for control characters in ServerSPN")
	}

	// 6. Invalid explicit AD realms fail fast whenever DNS KDC discovery is active
	//    (no krb5-configfile OR explicit krb5-dnslookupkdc=true), while static
	//    non-DNS realms backed by an explicit krb5-configfile remain permitted.
	for _, badRealm := range []string{"192.0.2.1", "localhost", "bad realm!"} {
		if _, err := parseKrb5Login(msdsn.Config{
			Host:       "sql01.corp.example.com",
			Parameters: map[string]string{krb5ParamRealm: badRealm},
		}); err == nil {
			t.Fatalf("expected parseKrb5Login to fail fast on explicit realm %q", badRealm)
		}
		if _, err := parseKrb5Login(msdsn.Config{
			Host: "sql01.corp.example.com",
			Parameters: map[string]string{
				krb5ParamRealm:        badRealm,
				krb5ParamConfigFile:   "/etc/krb5.conf",
				krb5ParamDNSLookupKDC: "true",
			},
		}); err == nil {
			t.Fatalf("expected krb5-dnslookupkdc=true to fail fast on non-DNS realm %q even with krb5-configfile", badRealm)
		}
	}
	if staticLogin, err := parseKrb5Login(msdsn.Config{
		Host: "sql01.corp.example.com",
		Parameters: map[string]string{
			krb5ParamRealm:      "LOCALHOST",
			krb5ParamConfigFile: "/etc/krb5.conf",
		},
	}); err != nil || staticLogin.realm != "LOCALHOST" {
		t.Fatalf("expected explicit krb5-configfile to permit non-DNS realm, got (%+v, %v)", staticLogin, err)
	}

	// 7. Legacy krb5-udppreferencelimit accepts non-negative ints, rejects negative or non-numeric.
	if _, err := parseKrb5Login(msdsn.Config{
		Host:       "sql01.corp.example.com",
		Parameters: map[string]string{krb5ParamUDPPreferenceLimit: "1"},
	}); err != nil {
		t.Fatalf("valid udp preference limit rejected: %v", err)
	}
	for _, badUDP := range []string{"-1", "abc"} {
		if _, err := parseKrb5Login(msdsn.Config{
			Parameters: map[string]string{krb5ParamUDPPreferenceLimit: badUDP},
		}); err == nil {
			t.Fatalf("expected error for invalid %s=%q", krb5ParamUDPPreferenceLimit, badUDP)
		}
	}

	// 8. 3-state kdcLookupMode: krb5-dnslookupkdc=false without krb5-configfile fails closed;
	//    invalid bool fails closed; true/false map cleanly to kdcLookupDNS/kdcLookupStatic.
	if _, err := parseKrb5Login(msdsn.Config{
		Parameters: map[string]string{krb5ParamDNSLookupKDC: "false"},
	}); err == nil {
		t.Fatal("expected error when krb5-dnslookupkdc=false without krb5-configfile")
	}
	if _, err := parseKrb5Login(msdsn.Config{
		Parameters: map[string]string{krb5ParamDNSLookupKDC: "notabool"},
	}); err == nil {
		t.Fatal("expected error for invalid krb5-dnslookupkdc boolean")
	}
	if dnsLogin, err := parseKrb5Login(msdsn.Config{
		Host:       "sql01.corp.example.com",
		Parameters: map[string]string{krb5ParamDNSLookupKDC: "true"},
	}); err != nil || dnsLogin.kdcLookup != kdcLookupDNS {
		t.Fatalf("expected kdcLookupDNS, got (%+v, %v)", dnsLogin, err)
	}
	if staticKDCLogin, err := parseKrb5Login(msdsn.Config{
		Host: "sql01.corp.example.com",
		Parameters: map[string]string{
			krb5ParamConfigFile:   "/etc/krb5.conf",
			krb5ParamDNSLookupKDC: "false",
		},
	}); err != nil || staticKDCLogin.kdcLookup != kdcLookupStatic {
		t.Fatalf("expected kdcLookupStatic, got (%+v, %v)", staticKDCLogin, err)
	}
}

func TestBuildAdkitSQLAuthPlan(t *testing.T) {
	// Point KRB5_CONFIG at a nonexistent path to prove default auto-discovery
	// never reads any ambient external krb5.conf / krb5.ini file.
	t.Setenv("KRB5_CONFIG", filepath.Join(t.TempDir(), "does-not-exist-krb5.ini"))
	t.Setenv("KRB5_CLIENT_KTNAME", "")
	t.Setenv("KRB5_KTNAME", "")

	ktPath := filepath.Join(t.TempDir(), "svc_seki.keytab")
	writeTestKeytab(t, ktPath, "svc_seki", "CORP.EXAMPLE.COM")

	// 1. Explicit keytab with FILE: prefix takes precedence and infers principal & realm.
	plan, err := adcli.PlanGSSAPI((krb5Login{
		keytabFile: "FILE:" + ktPath,
		credCache:  "/nonexistent/ccache",
		password:   "ignored",
	}).gssapiOptions())
	if err != nil {
		t.Fatalf("PlanGSSAPI(keytab): %v", err)
	}
	if plan.UseStaticKDCs ||
		plan.ADOptions.DNS.Domain != "corp.example.com" ||
		plan.ADOptions.Credentials.Source != adkrb.SourceKeytab ||
		plan.ADOptions.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" ||
		plan.ADOptions.Credentials.Realm != "CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected keytab plan: %+v", plan)
	}

	// 2. Short username + explicit realm normalizes to user@REALM.
	plan2, err := adcli.PlanGSSAPI((krb5Login{
		keytabFile: ktPath,
		username:   "svc_seki",
		realm:      "CORP.EXAMPLE.COM",
	}).gssapiOptions())
	if err != nil {
		t.Fatalf("PlanGSSAPI(short user): %v", err)
	}
	if plan2.ADOptions.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" {
		t.Fatalf("short user principal = %q, want svc_seki@CORP.EXAMPLE.COM", plan2.ADOptions.Credentials.Principal)
	}

	// 3. Ambient KRB5_CLIENT_KTNAME is preferred over default ccache (and also honored by AD lookup).
	t.Setenv("KRB5_CLIENT_KTNAME", "FILE:"+ktPath)
	t.Setenv("KRB5CCNAME", "/nonexistent/ccache")
	planAmbient, err := adcli.PlanGSSAPI((krb5Login{}).gssapiOptions())
	if err != nil {
		t.Fatalf("PlanGSSAPI(KRB5_CLIENT_KTNAME): %v", err)
	}
	if planAmbient.ADOptions.Credentials.Source != adkrb.SourceKeytab ||
		planAmbient.ADOptions.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected ambient keytab plan: %+v", planAmbient.ADOptions.Credentials)
	}
	adCfg, ok := parseADDirectoryConfigFromDSN("sqlserver://sql01.corp.example.com:1433?database=db&authenticator=krb5", false)
	if !ok || adCfg == nil {
		t.Fatal("expected parseADDirectoryConfigFromDSN to succeed with KRB5_CLIENT_KTNAME")
	}
	adOpts, err := adCfg.clientCfg.BuildWithCredentials(adCfg.credCfg)
	if err != nil || adOpts.Credentials.Source != adkrb.SourceKeytab || adOpts.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" {
		t.Fatalf("AD lookup did not honor KRB5_CLIENT_KTNAME: (%+v, %v)", adOpts.Credentials, err)
	}
	t.Setenv("KRB5_CLIENT_KTNAME", "")

	// 4. Username + password builds SourcePassword with normalized principal.
	planPW, err := adcli.PlanGSSAPI((krb5Login{
		username: "svc_seki",
		password: "secret",
		realm:    "CORP.EXAMPLE.COM",
	}).gssapiOptions())
	if err != nil {
		t.Fatalf("PlanGSSAPI(password): %v", err)
	}
	if planPW.ADOptions.Credentials.Source != adkrb.SourcePassword ||
		planPW.ADOptions.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected password plan: %+v", planPW.ADOptions.Credentials)
	}

	// 5. Explicit krb5-configfile uses static KDCs & default_realm via adkit.
	customINI := filepath.Join(t.TempDir(), "krb5.ini")
	const iniText = "[libdefaults]\n  default_realm = CORP.EXAMPLE.COM\n  dns_lookup_kdc = false\n[realms]\n  CORP.EXAMPLE.COM = {\n    kdc = dc01.corp.example.com:88\n  }\n"
	if err := os.WriteFile(customINI, []byte(iniText), 0o600); err != nil {
		t.Fatalf("write krb5.ini: %v", err)
	}
	loginFile, err := parseKrb5Login(msdsn.Config{
		Parameters: map[string]string{
			krb5ParamConfigFile: customINI,
			krb5ParamKeytabFile: ktPath,
		},
	})
	if err != nil {
		t.Fatalf("parseKrb5Login explicit file: %v", err)
	}
	filePlan, err := adcli.PlanGSSAPI(loginFile.gssapiOptions())
	if err != nil {
		t.Fatalf("PlanGSSAPI(explicit file): %v", err)
	}
	if !filePlan.UseStaticKDCs || filePlan.StaticOptions.Realm != "CORP.EXAMPLE.COM" || filePlan.StaticOptions.KDCProvider == nil {
		t.Fatalf("expected static KDC plan from krb5.ini, got %+v", filePlan)
	}
	kdcs, err := filePlan.StaticOptions.KDCProvider.KDCs(t.Context(), "CORP.EXAMPLE.COM")
	if err != nil || len(kdcs) != 1 || kdcs[0] != "dc01.corp.example.com:88" {
		t.Fatalf("static KDCProvider returned (%v, %v)", kdcs, err)
	}

	// 6. Explicit DSN krb5-dnslookupkdc=true overrides static KDCs in krb5.ini.
	loginDNS, err := parseKrb5Login(msdsn.Config{
		Parameters: map[string]string{
			krb5ParamConfigFile:   customINI,
			krb5ParamKeytabFile:   ktPath,
			krb5ParamDNSLookupKDC: "true",
		},
	})
	if err != nil {
		t.Fatalf("parseKrb5Login dns override: %v", err)
	}
	dnsPlan, err := adcli.PlanGSSAPI(loginDNS.gssapiOptions())
	if err != nil {
		t.Fatalf("PlanGSSAPI(dns override): %v", err)
	}
	if dnsPlan.UseStaticKDCs || dnsPlan.ADOptions.DNS.Domain != "corp.example.com" {
		t.Fatalf("expected AD DNS discovery plan when krb5-dnslookupkdc=true, got %+v", dnsPlan)
	}

	// 7. krb5-dnslookupkdc=false + krb5.ini without matching [realms] KDCs fails closed (no silent DNS fallback).
	noKDCINI := filepath.Join(t.TempDir(), "no_kdcs.ini")
	if err := os.WriteFile(noKDCINI, []byte("[libdefaults]\n  default_realm = CORP.EXAMPLE.COM\n  dns_lookup_kdc = false\n"), 0o600); err != nil {
		t.Fatalf("write no_kdcs.ini: %v", err)
	}
	loginNoFallback, err := parseKrb5Login(msdsn.Config{
		Parameters: map[string]string{
			krb5ParamConfigFile:   noKDCINI,
			krb5ParamKeytabFile:   ktPath,
			krb5ParamDNSLookupKDC: "false",
		},
	})
	if err != nil {
		t.Fatalf("parseKrb5Login no fallback: %v", err)
	}
	if _, err := adcli.PlanGSSAPI(loginNoFallback.gssapiOptions()); err == nil {
		t.Fatal("expected PlanGSSAPI to fail closed when krb5-dnslookupkdc=false and krb5.ini has no KDCs")
	}

	// 8. Missing explicit krb5-configfile and invalid realm fail closed.
	if _, err := adcli.PlanGSSAPI((krb5Login{configFile: filepath.Join(t.TempDir(), "missing.ini")}).gssapiOptions()); err == nil {
		t.Fatal("expected error for missing explicit krb5-configfile")
	}
	if _, err := parseKrb5Login(msdsn.Config{
		Parameters: map[string]string{krb5ParamRealm: "bad realm!"},
	}); err == nil {
		t.Fatal("expected parseKrb5Login to reject invalid realm")
	}
}

func TestKrb5Auth_AdapterLifecycleAndFreeCancellation(t *testing.T) {
	t.Parallel()

	// 1. Nil receiver and zero-value adapter fail closed with errKrb5NilAuth.
	var nilAuth *krb5Auth
	if _, err := nilAuth.InitialBytes(); !errors.Is(err, errKrb5NilAuth) {
		t.Fatalf("nil InitialBytes err = %v, want errKrb5NilAuth", err)
	}
	if _, err := nilAuth.NextBytes([]byte{0x01}); !errors.Is(err, errKrb5NilAuth) {
		t.Fatalf("nil NextBytes err = %v, want errKrb5NilAuth", err)
	}
	nilAuth.Free()
	emptyAuth := &krb5Auth{}
	if _, err := emptyAuth.InitialBytes(); !errors.Is(err, errKrb5NilAuth) {
		t.Fatalf("zero-value InitialBytes err = %v, want errKrb5NilAuth", err)
	}
	emptyAuth.Free()

	// 2. Out-of-order NextBytes and post-Free semantics via adcli.GSSAPIExchange.
	pool := adcli.NewGSSAPIPool(adcli.GSSAPIPoolOptions{})
	defer func() { _ = pool.Close(t.Context()) }()
	provider := &krb5AuthProvider{pool: pool}

	auth, err := provider.GetIntegratedAuthenticator(msdsn.Config{
		Host: "sql01.corp.example.com",
		Port: 1433,
	})
	if err != nil {
		t.Fatalf("GetIntegratedAuthenticator: %v", err)
	}
	if out, nerr := auth.NextBytes(nil); nerr != nil || out != nil {
		t.Fatalf("NextBytes(nil) before InitialBytes = (%v, %v), want (nil, nil)", out, nerr)
	}
	if _, nerr := auth.NextBytes([]byte{0x60, 0x01}); nerr == nil || !strings.Contains(nerr.Error(), "no active security context") {
		t.Fatalf("expected fail-closed out-of-order NextBytes error, got %v", nerr)
	}

	auth.Free()
	auth.Free() // idempotent
	if _, ierr := auth.InitialBytes(); !errors.Is(ierr, adkrb.ErrClosed) {
		t.Fatalf("post-Free InitialBytes err = %v, want adkrb.ErrClosed", ierr)
	}
	if _, nerr := auth.NextBytes([]byte{0x60, 0x01}); !errors.Is(nerr, adkrb.ErrClosed) {
		t.Fatalf("post-Free NextBytes(non-empty) err = %v, want adkrb.ErrClosed", nerr)
	}
	if out, nerr := auth.NextBytes(nil); nerr != nil || out != nil {
		t.Fatalf("post-Free NextBytes(nil) = (%v, %v), want (nil, nil)", out, nerr)
	}

	// 3. Free() cancels an in-flight InitialBytes() blocked on a stalled KDC promptly.
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen stall KDC: %v", err)
	}
	defer func() { _ = ln.Close() }()

	accepted := make(chan struct{})
	releaseServer := make(chan struct{})
	defer close(releaseServer)
	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		close(accepted)
		<-releaseServer
		_ = conn.Close()
	}()

	dir := t.TempDir()
	ktPath := filepath.Join(dir, "svc.keytab")
	writeTestKeytab(t, ktPath, "svc_seki", "CORP.EXAMPLE.COM")
	iniPath := filepath.Join(dir, "krb5.ini")
	iniBody := "[libdefaults]\n  default_realm = CORP.EXAMPLE.COM\n[realms]\n  CORP.EXAMPLE.COM = {\n    kdc = " + ln.Addr().String() + "\n  }\n"
	if err := os.WriteFile(iniPath, []byte(iniBody), 0o600); err != nil {
		t.Fatalf("write krb5.ini: %v", err)
	}

	stallAuth, err := provider.GetIntegratedAuthenticator(msdsn.Config{
		Host:        "sql01.corp.example.com",
		Port:        1433,
		DialTimeout: 10 * time.Second,
		Parameters: map[string]string{
			krb5ParamConfigFile: iniPath,
			krb5ParamKeytabFile: ktPath,
			krb5ParamRealm:      "CORP.EXAMPLE.COM",
		},
	})
	if err != nil {
		t.Fatalf("GetIntegratedAuthenticator(stall): %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		_, ierr := stallAuth.InitialBytes()
		errCh <- ierr
	}()

	select {
	case <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("InitialBytes did not dial stall KDC in time")
	}

	start := time.Now()
	stallAuth.Free()
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Free() blocked for %v while InitialBytes was in flight", elapsed)
	}
	select {
	case ierr := <-errCh:
		if ierr == nil {
			t.Fatal("expected canceled InitialBytes error after Free()")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("InitialBytes did not abort promptly after Free()")
	}
}

func TestLoadConfigWithSekiInMemoryFallback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	accPath := filepath.Join(dir, "bridge.yaml")
	const raw = "mode: \"inmem\"\nsql_dsn: \"sqlserver://user@host:1433?database=db\"\nclient_name: \"EXAMPLE\"\nstreams:\n  - \"STREAM01\"\n"
	if err := os.WriteFile(accPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write bridge.yaml: %v", err)
	}

	if _, err := LoadConfig(accPath); err == nil {
		t.Fatal("expected LoadConfig without fallback seki config to reject standalone inmem")
	}
	sekiCfg := config.DefaultConfig()
	loaded, err := LoadConfigWithSeki(accPath, &sekiCfg)
	if err != nil {
		t.Fatalf("LoadConfigWithSeki: %v", err)
	}
	if loaded.Mode != ModeInMemory || loaded.Seki == nil || loaded.Seki.ClientName != sekiCfg.ClientName {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}
}
