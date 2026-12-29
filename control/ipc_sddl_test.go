package control

import (
	"errors"
	"strings"
	"testing"
)

func TestBuildWindowsPipeSDDLConformity(t *testing.T) {
	t.Parallel()

	// Empty list returns hardened default SDDL unchanged (never uses CO placeholder).
	got, err := buildWindowsPipeSDDL(nil, nil)
	if err != nil || got != baseWindowsPipeSDDL || strings.Contains(got, ";;;CO)") {
		t.Fatalf("empty accounts = (%q, %v), want (%q, nil) without CO", got, err, baseWindowsPipeSDDL)
	}

	// Account names resolve via resolver, explicit SIDs pass through, duplicates deduplicate.
	resolver := func(acct string) (string, error) {
		switch acct {
		case `CORP\svc_sekiweb`:
			return "S-1-5-21-1000-2000-3000-1105", nil
		case `CORP\GG_Seki_IPC`:
			return "S-1-5-21-1000-2000-3000-2200", nil
		default:
			return "", errors.New("account not found")
		}
	}
	got, err = buildWindowsPipeSDDL([]string{
		`CORP\svc_sekiweb`,
		"s-1-5-21-1000-2000-3000-1105", // duplicate of resolved SID (lowercase)
		`CORP\GG_Seki_IPC`,
		"  ",
	}, resolver)
	if err != nil {
		t.Fatalf("buildWindowsPipeSDDL: %v", err)
	}
	want := baseWindowsPipeSDDL +
		"(A;;GA;;;S-1-5-21-1000-2000-3000-1105)" +
		"(A;;GA;;;S-1-5-21-1000-2000-3000-2200)"
	if got != want {
		t.Fatalf("SDDL = %q, want %q", got, want)
	}

	// Reject SDDL injection attempts, malformed SIDs, and unresolvable accounts fail-closed.
	badInputs := [][]string{
		{"S-1-5-21-1)(A;;GA;;;WD"},
		{"S-1-5-"},
		{"S-1-5"},
		{"S-1-5-abc-123"},
		{`CORP\does_not_exist`},
	}
	for _, in := range badInputs {
		if out, berr := buildWindowsPipeSDDL(in, resolver); berr == nil {
			t.Errorf("buildWindowsPipeSDDL(%v) unexpectedly succeeded: %q", in, out)
		}
	}

	// Malicious resolver returning SDDL injection string is rejected fail-closed.
	if out, berr := buildWindowsPipeSDDL([]string{`CORP\evil`}, func(string) (string, error) {
		return "S-1-5-32-544)(A;;GA;;;WD", nil
	}); berr == nil || !strings.Contains(berr.Error(), "invalid Windows SID") {
		t.Fatalf("malicious resolver = (%q, %v), want invalid Windows SID error", out, berr)
	}
}

func TestParseAllowedAccounts(t *testing.T) {
	t.Parallel()

	got := ParseAllowedAccounts(` CORP\svc_sekiweb , , corp\svc_sekiweb , S-1-5-21-1-2-3-1001 `)
	if len(got) != 2 || got[0] != `CORP\svc_sekiweb` || got[1] != "S-1-5-21-1-2-3-1001" {
		t.Fatalf("ParseAllowedAccounts = %v", got)
	}
	if empty := ParseAllowedAccounts("   "); empty != nil {
		t.Fatalf("ParseAllowedAccounts(blank) = %v, want nil", empty)
	}
}
