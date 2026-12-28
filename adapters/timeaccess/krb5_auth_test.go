package timeaccess

import (
	"bytes"
	"encoding/binary"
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

	// 3. SPN derivation matrix: explicit ServerSPN, custom port, named instance, IPv6 + port/instance, loopback, empty host.
	localHost, _ := os.Hostname()
	spnCases := []struct {
		name string
		cfg  msdsn.Config
		want string
	}{
		{name: "explicit ServerSPN wins", cfg: msdsn.Config{Host: "sql01.corp.example.com", Port: 1433, ServerSPN: "MSSQLSvc/custom.example.com:5000"}, want: "MSSQLSvc/custom.example.com:5000"},
		{name: "custom TCP port", cfg: msdsn.Config{Host: "sql01.corp.example.com", Port: 14330}, want: "MSSQLSvc/sql01.corp.example.com:14330"},
		{name: "named instance", cfg: msdsn.Config{Host: "sql01.corp.example.com", Instance: "SQLEXPRESS"}, want: "MSSQLSvc/sql01.corp.example.com:SQLEXPRESS"},
		{name: "IPv6 host + port bracketed", cfg: msdsn.Config{Host: "2001:db8::10", Port: 1433}, want: "MSSQLSvc/[2001:db8::10]:1433"},
		{name: "IPv6 host + named instance bracketed", cfg: msdsn.Config{Host: "2001:db8::10", Instance: "SQLEXPRESS"}, want: "MSSQLSvc/[2001:db8::10]:SQLEXPRESS"},
		{name: "empty host yields empty SPN", cfg: msdsn.Config{}, want: ""},
	}
	if strings.TrimSpace(localHost) != "" {
		spnCases = append(spnCases,
			struct {
				name string
				cfg  msdsn.Config
				want string
			}{name: "IPv4 loopback resolves to hostname", cfg: msdsn.Config{Host: "127.0.0.1", Port: 1433}, want: "MSSQLSvc/" + strings.TrimSpace(localHost) + ":1433"},
			struct {
				name string
				cfg  msdsn.Config
				want string
			}{name: "IPv6 loopback resolves to hostname", cfg: msdsn.Config{Host: "::1", Port: 1433}, want: "MSSQLSvc/" + strings.TrimSpace(localHost) + ":1433"},
		)
	}
	for _, tc := range spnCases {
		if got := deriveServerSPN(tc.cfg); got != tc.want {
			t.Errorf("%s: deriveServerSPN = %q, want %q", tc.name, got, tc.want)
		}
	}

	// 4. DialTimeout clamping via parseKrb5Login.
	for _, tc := range []struct {
		in   time.Duration
		want time.Duration
	}{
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

	// 4. Legacy krb5-udppreferencelimit accepts non-negative ints, rejects negative or non-numeric.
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

	// 5. krb5-dnslookupkdc=false without krb5-configfile fails closed; invalid bool fails closed.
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

func TestKrb5Auth_LifecyclePanicRecoveryAndBounds(t *testing.T) {
	t.Parallel()

	// 1. Nil receiver safety.
	var nilAuth *krb5Auth
	if _, err := nilAuth.InitialBytes(); err == nil {
		t.Fatal("expected error from nil InitialBytes")
	}
	if _, err := nilAuth.NextBytes([]byte{0x01}); err == nil {
		t.Fatal("expected error from nil NextBytes")
	}
	nilAuth.Free()

	// 2. Out-of-order NextBytes: empty slice is a no-op, non-empty token fails closed.
	a := &krb5Auth{login: krb5Login{password: "top-secret"}}
	if out, err := a.NextBytes(nil); err != nil || out != nil {
		t.Fatalf("NextBytes(nil) before InitialBytes = (%v, %v), want (nil, nil)", out, err)
	}
	if _, err := a.NextBytes([]byte{0x60, 0x01}); err == nil || !strings.Contains(err.Error(), "without an active GSSAPI context") {
		t.Fatalf("expected fail-closed error for non-empty NextBytes before InitialBytes, got %v", err)
	}

	// 3. Oversized >1 MiB server token is rejected fail-closed via adkit GSSAPIInitiator.Step.
	ktPath := filepath.Join(t.TempDir(), "svc.keytab")
	writeTestKeytab(t, ktPath, "svc_seki", "CORP.EXAMPLE.COM")
	initr, err := adcli.NewGSSAPIInitiator((krb5Login{keytabFile: ktPath}).gssapiOptions())
	if err != nil {
		t.Fatalf("NewGSSAPIInitiator: %v", err)
	}
	a.initiator = initr
	oversized := make([]byte, (1<<20)+1)
	if _, err := a.NextBytes(oversized); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected oversized NextBytes rejection, got %v", err)
	}

	// 4. Free closes initiator, drops plaintext password, is idempotent, and blocks subsequent InitialBytes/NextBytes.
	a.Free()
	a.Free()
	if a.login.password != "" || a.initiator != nil {
		t.Fatal("expected Free to clear plaintext password and initiator")
	}
	if _, err := a.InitialBytes(); err == nil || !strings.Contains(err.Error(), "already freed") {
		t.Fatalf("expected post-Free InitialBytes rejection, got %v", err)
	}
	if _, err := a.NextBytes([]byte{0x60, 0x01}); err == nil || !strings.Contains(err.Error(), "already freed") {
		t.Fatalf("expected post-Free NextBytes rejection, got %v", err)
	}
	if out, err := a.NextBytes(nil); err != nil || out != nil {
		t.Fatalf("post-Free NextBytes(nil) = (%v, %v), want (nil, nil)", out, err)
	}

	// 5. recoverKrb5Error converts panics into a single-line error (no multi-line stack leak).
	if _, err := recoverKrb5Error(func() ([]byte, error) {
		panic("simulated gssapi panic")
	}); err == nil || !strings.Contains(err.Error(), "recovered panic") || strings.Contains(err.Error(), "\n") {
		t.Fatalf("expected single-line recovered panic error, got %q", err)
	}
}

// TestKrb5Auth_FreeCancelsInFlightInitialBytes verifies that calling Free()
// concurrently while InitialBytes() is blocked waiting on an unresponsive KDC
// cancels the handshake promptly instead of blocking behind k.mu for the full
// auth timeout.
func TestKrb5Auth_FreeCancelsInFlightInitialBytes(t *testing.T) {
	t.Parallel()

	// Accept a TCP connection and stall forever (simulating an unresponsive KDC).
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

	pool := adcli.NewGSSAPIPool(adcli.GSSAPIPoolOptions{})
	defer func() { _ = pool.Close(t.Context()) }()
	auth := &krb5Auth{
		pool: pool,
		login: krb5Login{
			configFile:  iniPath,
			keytabFile:  ktPath,
			realm:       "CORP.EXAMPLE.COM",
			serverSPN:   "MSSQLSvc/sql01.corp.example.com:1433",
			authTimeout: 10 * time.Second,
		},
	}

	errCh := make(chan error, 1)
	go func() {
		_, ierr := auth.InitialBytes()
		errCh <- ierr
	}()

	select {
	case <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("InitialBytes did not dial stall KDC in time")
	}

	start := time.Now()
	auth.Free()
	freeElapsed := time.Since(start)
	if freeElapsed > time.Second {
		t.Fatalf("Free() blocked for %v while InitialBytes was in flight (want immediate cancellation)", freeElapsed)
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

// TestKrb5Auth_ConcurrentInitialBytesPreservesCancelHandle verifies that when
// a second InitialBytes() supersedes an earlier stalled InitialBytes(), the
// earlier goroutine exiting does NOT clobber the newer goroutine's
// cancelInFlight handle, so Free() still cancels the second handshake promptly.
func TestKrb5Auth_ConcurrentInitialBytesPreservesCancelHandle(t *testing.T) {
	t.Parallel()

	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen stall KDC: %v", err)
	}
	defer func() { _ = ln.Close() }()

	connAccepted := make(chan struct{}, 4)
	releaseServer := make(chan struct{})
	defer close(releaseServer)
	go func() {
		for {
			conn, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			connAccepted <- struct{}{}
			go func(c net.Conn) {
				<-releaseServer
				_ = c.Close()
			}(conn)
		}
	}()

	dir := t.TempDir()
	ktPath := filepath.Join(dir, "svc.keytab")
	writeTestKeytab(t, ktPath, "svc_seki", "CORP.EXAMPLE.COM")
	iniPath := filepath.Join(dir, "krb5.ini")
	iniBody := "[libdefaults]\n  default_realm = CORP.EXAMPLE.COM\n[realms]\n  CORP.EXAMPLE.COM = {\n    kdc = " + ln.Addr().String() + "\n  }\n"
	if err := os.WriteFile(iniPath, []byte(iniBody), 0o600); err != nil {
		t.Fatalf("write krb5.ini: %v", err)
	}

	pool := adcli.NewGSSAPIPool(adcli.GSSAPIPoolOptions{})
	defer func() { _ = pool.Close(t.Context()) }()
	auth := &krb5Auth{
		pool: pool,
		login: krb5Login{
			configFile:  iniPath,
			keytabFile:  ktPath,
			realm:       "CORP.EXAMPLE.COM",
			serverSPN:   "MSSQLSvc/sql01.corp.example.com:1433",
			authTimeout: 10 * time.Second,
		},
	}

	errA := make(chan error, 1)
	go func() {
		_, ierr := auth.InitialBytes()
		errA <- ierr
	}()
	select {
	case <-connAccepted:
	case <-time.After(3 * time.Second):
		t.Fatal("handshake A did not dial stall KDC")
	}

	// Start handshake B while A is stalled; B cancels A and installs its own cancel handle.
	// Note: because GSSAPIPool shares one adkit kerberos.Credentials singleflight
	// owner, B may either coalesce onto A's already-accepted KDC socket or open a
	// second TCP socket depending on OS scheduling. Wait for A to finish AND verify
	// B's cancelInFlight handle is still intact before calling Free().
	errB := make(chan error, 1)
	go func() {
		_, ierr := auth.InitialBytes()
		errB <- ierr
	}()
	select {
	case <-errA:
	case <-time.After(3 * time.Second):
		t.Fatal("handshake A did not abort when superseded by handshake B")
	}

	// Verify A's deferred cleanup did NOT clear B's cancelInFlight handle.
	auth.mu.Lock()
	genAfterA := auth.handshakeGen
	hasCancelB := auth.cancelInFlight != nil
	auth.mu.Unlock()
	if genAfterA != 2 || !hasCancelB {
		t.Fatalf("after A exited: handshakeGen=%d cancelInFlightSet=%v, want gen=2 and cancelInFlight!=nil", genAfterA, hasCancelB)
	}

	// Free() must STILL cancel handshake B promptly (even with 10s authTimeout).
	freeStart := time.Now()
	auth.Free()
	if elapsed := time.Since(freeStart); elapsed > time.Second {
		t.Fatalf("Free() blocked for %v while handshake B was in flight", elapsed)
	}
	select {
	case berr := <-errB:
		if berr == nil {
			t.Fatal("expected handshake B to fail after Free()")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handshake B was not canceled by Free() (cancelInFlight was clobbered)")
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
