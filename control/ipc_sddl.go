package control

import (
	"fmt"
	"strings"
)

// baseWindowsPipeSDDL restricts Windows Named Pipe access to BUILTIN\Administrators (BA)
// and NT AUTHORITY\SYSTEM (SY) by default. Note that CREATOR OWNER (CO / S-1-3-0)
// is intentionally NOT used because Windows only expands CO for inherited child
// objects; non-admin service accounts (such as CORP\svc_seki) must have their
// explicit process token SID included so go-winio's subsequent CreateNamedPipe
// instance calls succeed.
const (
	baseWindowsPipeSDDL       = "D:P(A;;GA;;;BA)(A;;GA;;;SY)"
	minWindowsSIDParts        = 2
	maxWindowsSIDLen          = 184
	maxWindowsSIDComponentLen = 10
)

// ParseAllowedAccounts splits a comma-separated list of account names or SIDs
// into trimmed, non-empty, deduplicated entries.
func ParseAllowedAccounts(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		acct := strings.TrimSpace(p)
		if acct == "" {
			continue
		}
		key := strings.ToLower(acct)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, acct)
	}
	return out
}

// buildWindowsPipeSDDL builds a protected Windows Named Pipe SDDL string that
// always includes BA, SY, and CO and grants Generic All (GA) to each additional
// account or SID in accounts. Every SID is strictly validated to prevent SDDL
// metacharacter injection.
func buildWindowsPipeSDDL(accounts []string, resolveSID func(account string) (string, error)) (string, error) {
	if len(accounts) == 0 {
		return baseWindowsPipeSDDL, nil
	}
	var b strings.Builder
	b.WriteString(baseWindowsPipeSDDL)
	seenSIDs := make(map[string]struct{}, len(accounts))

	for _, raw := range accounts {
		acct := strings.TrimSpace(raw)
		if acct == "" {
			continue
		}
		var (
			sid string
			err error
		)
		if strings.HasPrefix(strings.ToUpper(acct), "S-1-") {
			sid = strings.ToUpper(acct)
		} else {
			if resolveSID == nil {
				return "", fmt.Errorf("cannot resolve account %q without SID resolver", acct)
			}
			sid, err = resolveSID(acct)
			if err != nil {
				return "", fmt.Errorf("resolve Windows account %q to SID: %w", acct, err)
			}
			sid = strings.ToUpper(strings.TrimSpace(sid))
		}
		if !isValidWindowsSID(sid) {
			return "", fmt.Errorf("invalid Windows SID %q for account %q", sid, acct)
		}
		if _, dup := seenSIDs[sid]; dup {
			continue
		}
		seenSIDs[sid] = struct{}{}
		b.WriteString("(A;;GA;;;")
		b.WriteString(sid)
		b.WriteByte(')')
	}
	return b.String(), nil
}

// isValidWindowsSID strictly validates canonical Windows SID strings of the form
// S-1-<authority>-<sub1>[-<subN>...] using ASCII digits and hyphens only.
func isValidWindowsSID(sid string) bool {
	if !strings.HasPrefix(sid, "S-1-") || len(sid) < len("S-1-0-0") || len(sid) > maxWindowsSIDLen {
		return false
	}
	parts := strings.Split(sid[len("S-1-"):], "-")
	if len(parts) < minWindowsSIDParts {
		return false
	}
	for _, part := range parts {
		if len(part) == 0 || len(part) > maxWindowsSIDComponentLen {
			return false
		}
		for i := range len(part) {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
	}
	return true
}
