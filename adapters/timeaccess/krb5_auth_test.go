package TimeAccess

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/microsoft/go-mssqldb/msdsn"
	adkrb "github.com/otuschhoff/adkit/kerberos"
	krbconfig "github.com/otuschhoff/gokrb5/v9/config"
	"github.com/otuschhoff/gokrb5/v9/keytab"

	"github.com/otuschhoff/seki/config"
)

func TestBuildKrb5V9ClientPrefersKeytabAndInfersPrincipal(t *testing.T) {
	ktPath := filepath.Join(t.TempDir(), "svc_seki.keytab")
	kt := keytab.New()
	if err := kt.AddEntry("svc_seki", "CORP.EXAMPLE.COM", []byte("TestPass123!"), time.Now(), 1, 18); err != nil {
		t.Fatalf("AddEntry: %v", err)
	}
	if err := kt.WriteFile(ktPath); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg, err := krbconfig.NewFromString("[libdefaults]\n  default_realm = CORP.EXAMPLE.COM\n")
	if err != nil {
		t.Fatalf("NewFromString: %v", err)
	}

	// 1. Explicit keytab takes precedence even if password & ccache are also set, and infers principal.
	cl, err := buildKrb5V9Client(&krb5V9Login{
		keytabFile: "FILE:" + ktPath,
		credCache:  "/nonexistent/ccache",
		password:   "ignored",
	}, cfg)
	if err != nil {
		t.Fatalf("explicit keytab: %v", err)
	}
	if cl.Credentials().UserName() != "svc_seki" || cl.Credentials().Domain() != "CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected principal: %s@%s", cl.Credentials().UserName(), cl.Credentials().Domain())
	}
	cl.Destroy()

	// 2. Ambient KRB5_CLIENT_KTNAME is preferred over default ccache.
	t.Setenv("KRB5_CLIENT_KTNAME", "FILE:"+ktPath)
	t.Setenv("KRB5CCNAME", "/nonexistent/ccache")
	cl2, err := buildKrb5V9Client(&krb5V9Login{}, cfg)
	if err != nil {
		t.Fatalf("ambient KRB5_CLIENT_KTNAME: %v", err)
	}
	if cl2.Credentials().UserName() != "svc_seki" {
		t.Fatalf("expected svc_seki from KRB5_CLIENT_KTNAME, got %q", cl2.Credentials().UserName())
	}
	cl2.Destroy()

	// 3. Explicit username + password works when no keytab/ccache is specified.
	cl3, err := buildKrb5V9Client(&krb5V9Login{
		username: "svc_seki",
		password: "TestPass123!",
	}, cfg)
	if err != nil {
		t.Fatalf("username+password: %v", err)
	}
	if cl3.Credentials().UserName() != "svc_seki" || cl3.Credentials().Domain() != "CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected password principal: %s@%s", cl3.Credentials().UserName(), cl3.Credentials().Domain())
	}
	cl3.Destroy()
}

func TestLoadKrb5V9ConfigAutoDiscoveryAndExplicitOverride(t *testing.T) {
	// Point KRB5_CONFIG at a nonexistent path to prove default auto-discovery
	// does NOT attempt to read any external krb5.conf / krb5.ini file.
	t.Setenv("KRB5_CONFIG", filepath.Join(t.TempDir(), "does-not-exist-krb5.ini"))

	// 1. Default auto-discovery config (no krb5-configfile specified).
	login, err := parseKrb5V9Login(msdsn.Config{
		User:       "svc_seki",
		Parameters: map[string]string{krb5ParamRealm: "corp.example.com"},
	})
	if err != nil {
		t.Fatalf("parseKrb5V9Login default: %v", err)
	}
	autoCfg, err := loadKrb5V9Config(login)
	if err != nil {
		t.Fatalf("loadKrb5V9Config default auto-discovery failed: %v", err)
	}
	if autoCfg.LibDefaults.DefaultRealm != "CORP.EXAMPLE.COM" ||
		!autoCfg.LibDefaults.DNSLookupKDC ||
		!autoCfg.LibDefaults.DNSLookupRealm ||
		autoCfg.LibDefaults.UDPPreferenceLimit != 1 ||
		autoCfg.LibDefaults.RDNS ||
		!autoCfg.LibDefaults.Forwardable {
		t.Fatalf("unexpected auto-discovery krb5 LibDefaults: %+v", autoCfg.LibDefaults)
	}

	// 2. Explicit krb5.ini override preserves file settings unless overridden in DSN.
	customINI := filepath.Join(t.TempDir(), "krb5.ini")
	const iniText = "[libdefaults]\n  default_realm = CUSTOM.EXAMPLE.COM\n  dns_lookup_kdc = false\n  udp_preference_limit = 4096\n"
	if err := os.WriteFile(customINI, []byte(iniText), 0o600); err != nil {
		t.Fatalf("write krb5.ini: %v", err)
	}
	loginFile, err := parseKrb5V9Login(msdsn.Config{
		Parameters: map[string]string{krb5ParamConfigFile: customINI},
	})
	if err != nil {
		t.Fatalf("parseKrb5V9Login explicit file: %v", err)
	}
	fileCfg, err := loadKrb5V9Config(loginFile)
	if err != nil {
		t.Fatalf("loadKrb5V9Config explicit file: %v", err)
	}
	if fileCfg.LibDefaults.DefaultRealm != "CUSTOM.EXAMPLE.COM" ||
		fileCfg.LibDefaults.DNSLookupKDC ||
		fileCfg.LibDefaults.UDPPreferenceLimit != 4096 {
		t.Fatalf("explicit krb5.ini settings were not preserved: %+v", fileCfg.LibDefaults)
	}

	// 3. Explicit DSN parameter still overrides explicit krb5.ini when supplied.
	loginOverride, err := parseKrb5V9Login(msdsn.Config{
		Parameters: map[string]string{
			krb5ParamConfigFile:         customINI,
			krb5ParamDNSLookupKDC:       "true",
			krb5ParamUDPPreferenceLimit: "1",
		},
	})
	if err != nil {
		t.Fatalf("parseKrb5V9Login override: %v", err)
	}
	overCfg, err := loadKrb5V9Config(loginOverride)
	if err != nil {
		t.Fatalf("loadKrb5V9Config override: %v", err)
	}
	if !overCfg.LibDefaults.DNSLookupKDC || overCfg.LibDefaults.UDPPreferenceLimit != 1 {
		t.Fatalf("DSN override did not take effect: %+v", overCfg.LibDefaults)
	}

	// 4. Missing explicit krb5-configfile returns a clear error.
	if _, err := loadKrb5V9Config(&krb5V9Login{configFile: filepath.Join(t.TempDir(), "missing.ini")}); err == nil {
		t.Fatal("expected error for missing explicit krb5-configfile")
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

func TestBuildAdkitSQLOptions(t *testing.T) {
	ktPath := filepath.Join(t.TempDir(), "svc_seki.keytab")
	kt := keytab.New()
	if err := kt.AddEntry("svc_seki", "CORP.EXAMPLE.COM", []byte("TestPass123!"), time.Now(), 1, 18); err != nil {
		t.Fatalf("AddEntry: %v", err)
	}
	if err := kt.WriteFile(ktPath); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// 1. Keytab with FILE: prefix infers principal & realm when omitted.
	adOpts, err := buildAdkitSQLOptions(&krb5V9Login{
		keytabFile: "FILE:" + ktPath,
	})
	if err != nil {
		t.Fatalf("buildAdkitSQLOptions keytab: %v", err)
	}
	if adOpts.DNS.Domain != "corp.example.com" ||
		adOpts.Credentials.Source != adkrb.SourceKeytab ||
		adOpts.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" ||
		adOpts.Credentials.Realm != "CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected keytab ADOptions: domain=%q krb=%+v", adOpts.DNS.Domain, adOpts.Credentials)
	}

	// 2. Short username + explicit realm normalizes to user@REALM.
	adOpts2, err := buildAdkitSQLOptions(&krb5V9Login{
		keytabFile: ktPath,
		username:   "svc_seki",
		realm:      "CORP.EXAMPLE.COM",
	})
	if err != nil {
		t.Fatalf("buildAdkitSQLOptions short user: %v", err)
	}
	if adOpts2.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" {
		t.Fatalf("short user principal = %q, want svc_seki@CORP.EXAMPLE.COM", adOpts2.Credentials.Principal)
	}

	// 3. Username + password builds SourcePassword with normalized principal.
	t.Setenv("KRB5_CLIENT_KTNAME", "")
	t.Setenv("KRB5_KTNAME", "")
	adOpts3, err := buildAdkitSQLOptions(&krb5V9Login{
		username: "svc_seki",
		password: "secret",
		realm:    "CORP.EXAMPLE.COM",
	})
	if err != nil {
		t.Fatalf("buildAdkitSQLOptions password: %v", err)
	}
	if adOpts3.Credentials.Source != adkrb.SourcePassword || adOpts3.Credentials.Principal != "svc_seki@CORP.EXAMPLE.COM" {
		t.Fatalf("unexpected password options: %+v", adOpts3.Credentials)
	}

	// 4. Invalid realm is rejected by adkit ValidateRealm in parseKrb5V9Login.
	if _, err := parseKrb5V9Login(msdsn.Config{
		Parameters: map[string]string{krb5ParamRealm: "bad realm!"},
	}); err == nil {
		t.Fatal("expected parseKrb5V9Login to reject invalid realm")
	}
}
