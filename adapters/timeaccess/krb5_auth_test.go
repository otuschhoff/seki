package timeaccess

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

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

func TestBuildAdkitSQLAuthPlan(t *testing.T) {
	// Point KRB5_CONFIG at a nonexistent path to prove default auto-discovery
	// never reads any ambient external krb5.conf / krb5.ini file.
	t.Setenv("KRB5_CONFIG", filepath.Join(t.TempDir(), "does-not-exist-krb5.ini"))
	t.Setenv("KRB5_CLIENT_KTNAME", "")
	t.Setenv("KRB5_KTNAME", "")

	ktPath := filepath.Join(t.TempDir(), "svc_seki.keytab")
	writeTestKeytab(t, ktPath, "svc_seki", "CORP.EXAMPLE.COM")

	// 1. Explicit keytab with FILE: prefix takes precedence and infers principal & realm.
	plan, err := adcli.PlanGSSAPI((&krb5V9Login{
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
	plan2, err := adcli.PlanGSSAPI((&krb5V9Login{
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

	// 3. Ambient KRB5_CLIENT_KTNAME is preferred over default ccache.
	t.Setenv("KRB5_CLIENT_KTNAME", "FILE:"+ktPath)
	t.Setenv("KRB5CCNAME", "/nonexistent/ccache")
	planAmbient, err := adcli.PlanGSSAPI((&krb5V9Login{}).gssapiOptions())
	if err != nil {
		t.Fatalf("PlanGSSAPI(KRB5_CLIENT_KTNAME): %v", err)
	}
	if planAmbient.ADOptions.Credentials.Source != adkrb.SourceKeytab ||
		planAmbient.ADOptions.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected ambient keytab plan: %+v", planAmbient.ADOptions.Credentials)
	}
	t.Setenv("KRB5_CLIENT_KTNAME", "")

	// 4. Username + password builds SourcePassword with normalized principal.
	planPW, err := adcli.PlanGSSAPI((&krb5V9Login{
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
	loginFile, err := parseKrb5V9Login(msdsn.Config{
		Parameters: map[string]string{
			krb5ParamConfigFile: customINI,
			krb5ParamKeytabFile: ktPath,
		},
	})
	if err != nil {
		t.Fatalf("parseKrb5V9Login explicit file: %v", err)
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
	loginDNS, err := parseKrb5V9Login(msdsn.Config{
		Parameters: map[string]string{
			krb5ParamConfigFile:   customINI,
			krb5ParamKeytabFile:   ktPath,
			krb5ParamDNSLookupKDC: "true",
		},
	})
	if err != nil {
		t.Fatalf("parseKrb5V9Login dns override: %v", err)
	}
	dnsPlan, err := adcli.PlanGSSAPI(loginDNS.gssapiOptions())
	if err != nil {
		t.Fatalf("PlanGSSAPI(dns override): %v", err)
	}
	if dnsPlan.UseStaticKDCs || dnsPlan.ADOptions.DNS.Domain != "corp.example.com" {
		t.Fatalf("expected AD DNS discovery plan when krb5-dnslookupkdc=true, got %+v", dnsPlan)
	}

	// 7. Missing explicit krb5-configfile and invalid realm fail closed.
	if _, err := adcli.PlanGSSAPI((&krb5V9Login{configFile: filepath.Join(t.TempDir(), "missing.ini")}).gssapiOptions()); err == nil {
		t.Fatal("expected error for missing explicit krb5-configfile")
	}
	if _, err := parseKrb5V9Login(msdsn.Config{
		Parameters: map[string]string{krb5ParamRealm: "bad realm!"},
	}); err == nil {
		t.Fatal("expected parseKrb5V9Login to reject invalid realm")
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
