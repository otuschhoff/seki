package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/otuschhoff/tblx"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

func TestFormatBadgeGroupLabelTrimming(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		entry timeaccess.BadgeDirectoryEntry
		want  string
	}{
		{"id-and-name", timeaccess.BadgeDirectoryEntry{AccessGroup: " 1 ", AccessGroupName: " Engineering "}, "1 (Engineering)"},
		{"id-only", timeaccess.BadgeDirectoryEntry{AccessGroup: " 02 ", AccessGroupName: "   "}, "02"},
		{"name-only", timeaccess.BadgeDirectoryEntry{AccessGroup: " ", AccessGroupName: "Visitors"}, "Visitors"},
		{"both-empty", timeaccess.BadgeDirectoryEntry{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatBadgeGroupLabel(tc.entry); got != tc.want {
				t.Fatalf("formatBadgeGroupLabel(%+v) = %q, want %q", tc.entry, got, tc.want)
			}
		})
	}
}

// TestFilterBadgeRowsConformity covers leading-zero & whitespace normalization
// on --badge and --group, --active-only + --all unassigned exclusion, multi-word
// full-name search, sAMAccountName/employee-number search, and warning vs muted
// row toning semantics.
func TestFilterBadgeRowsConformity(t *testing.T) {
	t.Parallel()
	entries := []timeaccess.BadgeDirectoryEntry{
		{
			BadgeID: " 00113 ", CompanyID: 1, CompanyName: "Example GmbH", EmployeeNo: 10042,
			DisplayName: "Müller", FirstName: "Alice", ADUsername: "amuller",
			LoginName: "ALICE.M", Email: "alice@example.com",
			AccessGroup: " 01 ", AccessGroupName: "Engineering", Active: true,
		},
		{
			BadgeID: "00402", CompanyID: 2, EmployeeNo: 10043,
			DisplayName: "Smith", FirstName: "Bob", ADUsername: "",
			LoginName: "BSMITH", Email: "bob@example.com",
			AccessGroup: "2", AccessGroupName: "Operations", Active: true,
		},
		{
			BadgeID: "00999", CompanyID: 1, EmployeeNo: 10044,
			DisplayName: "Former", FirstName: "Carol", ADUsername: "",
			AccessGroup: "1", AccessGroupName: "Engineering", Active: false,
		},
		{
			BadgeID: "00000", CompanyID: 1, EmployeeNo: 10045,
			DisplayName: "NoBadgeActive", FirstName: "Dan", AccessGroup: "00", Active: true,
		},
		{
			BadgeID: "", CompanyID: 1, EmployeeNo: 10046,
			DisplayName: "EmptyBadge", FirstName: "Eve", AccessGroup: "", Active: false,
		},
	}

	// Default: excludes unassigned badges ("00000" and ""), keeps active + inactive assigned (3 rows).
	defRows := filterBadgeRows(entries, badgeFilterOpts{})
	if len(defRows) != 3 {
		t.Fatalf("default rows = %d, want 3", len(defRows))
	}

	// Toning check:
	// - Row 0 (active + ADUsername set): untoned raw values.
	if _, isCell := defRows[0][0].(tblx.Cell); isCell {
		t.Fatalf("expected active row with ADUsername to have no override tone, got %#v", defRows[0][0])
	}
	// - Row 1 (active + assigned badge + empty ADUsername): ToneWarning.
	if c, ok := defRows[1][0].(tblx.Cell); !ok || c.Tone != tblx.ToneWarning {
		t.Fatalf("expected ToneWarning for active row without ADUsername, got %#v", defRows[1][0])
	}
	// - Row 2 (inactive): ToneMuted.
	if c, ok := defRows[2][0].(tblx.Cell); !ok || c.Tone != tblx.ToneMuted {
		t.Fatalf("expected ToneMuted for inactive row, got %#v", defRows[2][0])
	}

	// --badge with whitespace/leading zeros matches SQL-padded " 00113 ".
	byBadge := filterBadgeRows(entries, badgeFilterOpts{badge: " 0000113 "})
	if len(byBadge) != 1 || byBadge[0][0] != "00113" {
		t.Fatalf("--badge 0000113 got %+v", byBadge)
	}

	// --group "1" matches zero-padded/whitespace-padded " 01 " AND "1".
	byGroupNum := filterBadgeRows(entries, badgeFilterOpts{group: "1"})
	if len(byGroupNum) != 2 {
		t.Fatalf("--group 1 got %d rows, want 2 (Alice + Carol)", len(byGroupNum))
	}
	// --group "0" matches "00" (Dan under --all) and does NOT match empty "" (Eve).
	byGroupZero := filterBadgeRows(entries, badgeFilterOpts{group: "0", showAll: true})
	if len(byGroupZero) != 1 {
		t.Fatalf("--group 0 --all got %d rows, want 1 (Dan with group '00', not Eve with '')", len(byGroupZero))
	}
	// --group substring match on name (case-insensitive).
	byGroupName := filterBadgeRows(entries, badgeFilterOpts{group: "OPER"})
	if len(byGroupName) != 1 {
		t.Fatalf("--group OPER got %d rows, want 1 (Bob)", len(byGroupName))
	}

	// --all includes unassigned entries (5 rows total); unassigned active Dan ("00000")
	// displays "-" without ToneWarning (warning applies only to active assigned badges).
	allRows := filterBadgeRows(entries, badgeFilterOpts{showAll: true})
	if len(allRows) != 5 {
		t.Fatalf("--all got %d rows, want 5", len(allRows))
	}
	if allRows[3][0] != "-" {
		t.Fatalf("expected unassigned active badge to display plain '-', got %#v", allRows[3][0])
	}
	activeAllRows := filterBadgeRows(entries, badgeFilterOpts{showAll: true, activeOnly: true})
	if len(activeAllRows) != 2 {
		t.Fatalf("--all --active-only got %d rows, want 2 (assigned active only)", len(activeAllRows))
	}

	// Search by full name ("alice müller" and "smith bob"), sAMAccountName, company ID fallback, and EmployeeNo.
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"alice müller", 1},
		{"smith bob", 1},
		{"AMULLER", 1},
		{"10043", 1},
		{"example gmbh", 1},
		{"no-such-user", 0},
	} {
		got := filterBadgeRows(entries, badgeFilterOpts{search: tc.query})
		if len(got) != tc.want {
			t.Errorf("search %q returned %d rows, want %d", tc.query, len(got), tc.want)
		}
	}

	// Nil input returns empty non-nil slice cleanly without panicking.
	if nilRows := filterBadgeRows(nil, badgeFilterOpts{}); len(nilRows) != 0 {
		t.Fatalf("nil entries returned %d rows", len(nilRows))
	}
}

func TestBadgeDirectoryColumnsWideToggle(t *testing.T) {
	t.Parallel()
	compact := badgeDirectoryColumns(false, true)
	if len(compact) != 10 || !compact[6].Hidden || !compact[7].Hidden {
		t.Fatalf("compact columns with group = %+v", compact)
	}
	wideNoGroup := badgeDirectoryColumns(true, false)
	if len(wideNoGroup) != 9 || wideNoGroup[6].Hidden || wideNoGroup[7].Hidden {
		t.Fatalf("wide columns without group = %+v", wideNoGroup)
	}
}

type badgeTestDB struct {
	badges []timeaccess.BadgeDirectoryEntry
}

func (b *badgeTestDB) DBConfig() control.DBConfigResponse {
	return control.DBConfigResponse{Configured: true}
}

func (b *badgeTestDB) DBHealth(context.Context) control.DBHealthResponse {
	return control.DBHealthResponse{Configured: true, Reachable: true}
}
func (b *badgeTestDB) TriggerSync(context.Context) error { return nil }
func (b *badgeTestDB) ListBadges(context.Context) ([]timeaccess.BadgeDirectoryEntry, error) {
	return b.badges, nil
}

func (b *badgeTestDB) ListSQLTerminals(context.Context) ([]timeaccess.Terminal, error) {
	return nil, nil
}

// TestBadgesListCmdEndToEndIPC verifies `sekictl badge list` end-to-end over
// live control IPC, including -w/--wide column visibility, --search, and ANSI
// escape sequence sanitization in rendered output.
func TestBadgesListCmdEndToEndIPC(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sock := filepath.Join(dir, "sekid.sock")
	cfg := config.DefaultConfig()
	srv := control.NewServer(sock, "0.5.25-test", &stubDaemon{cfg: cfg}, &badgeTestDB{
		badges: []timeaccess.BadgeDirectoryEntry{
			{
				BadgeID: "00113", CompanyID: 1, CompanyName: "Example", EmployeeNo: 42,
				DisplayName: "Alice\x1b[31mEvil", FirstName: "A", ADUsername: "alice",
				LoginName: "ALICE_LOGIN", Email: "alice@example.com",
				AccessGroup: "1", AccessGroupName: "Eng", Active: true,
			},
		},
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := srv.Start(t.Context()); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop(context.Background()) }()

	// Compact mode hides Login & Email and sanitizes ANSI ESC bytes.
	var outCompact bytes.Buffer
	opts := &rootOpts{}
	root := newRootCmd(opts)
	root.SetOut(&outCompact)
	root.SetErr(io.Discard)
	root.SetArgs([]string{"--socket", sock, "badge", "list", "--badge", "113"})
	if err := root.Execute(); err != nil {
		t.Fatalf("badge list compact: %v", err)
	}
	txt := outCompact.String()
	if !strings.Contains(txt, "00113") || !strings.Contains(txt, "alice") {
		t.Fatalf("compact output missing expected badge/AD user: %q", txt)
	}
	if strings.Contains(txt, "ALICE_LOGIN") || strings.Contains(txt, "alice@example.com") {
		t.Fatalf("compact output should hide Login/Email: %q", txt)
	}
	if strings.Contains(txt, "\x1b[31m") {
		t.Fatalf("rendered output must sanitize ANSI escape sequences: %q", txt)
	}

	// Wide mode (-w) reveals Login & Email.
	var outWide bytes.Buffer
	opts2 := &rootOpts{}
	root2 := newRootCmd(opts2)
	root2.SetOut(&outWide)
	root2.SetErr(io.Discard)
	root2.SetArgs([]string{"--socket", sock, "badge", "list", "-w", "--search", "alice"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("badge list wide: %v", err)
	}
	wideTxt := outWide.String()
	if !strings.Contains(wideTxt, "ALICE_LOGIN") || !strings.Contains(wideTxt, "alice@example.com") {
		t.Fatalf("wide output missing Login/Email: %q", wideTxt)
	}

	// Offline mode with missing TimeAccess SQL config propagates error cleanly.
	optsErr := &rootOpts{}
	rootErr := newRootCmd(optsErr)
	rootErr.SetOut(io.Discard)
	rootErr.SetErr(io.Discard)
	rootErr.SetArgs([]string{"--offline", "--config", filepath.Join(dir, "missing.yaml"), "badge", "list"})
	if err := rootErr.Execute(); err == nil {
		t.Fatal("expected error when offline badge list has no timeaccess config")
	}
}
