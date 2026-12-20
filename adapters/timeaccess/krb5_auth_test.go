package TimeAccess

import (
	"path/filepath"
	"testing"
	"time"

	krbconfig "github.com/otuschhoff/gokrb5/v9/config"
	"github.com/otuschhoff/gokrb5/v9/keytab"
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
