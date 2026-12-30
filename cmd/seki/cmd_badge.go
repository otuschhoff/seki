package main

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/adapters/timeaccess"
)

const (
	badgeTableMaxCols = 10
	maxInt64TextBytes = 20
)

// badgeFilterOpts captures the CLI filter flags for `sekictl badge list`.
type badgeFilterOpts struct {
	badge      string
	search     string
	group      string
	activeOnly bool
	showAll    bool
}

func newBadgesCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "badge",
		Aliases: []string{"badges", "users", "b"},
		Short:   "Inspect badges and employee/user mappings from TimeAccess SQL",
		GroupID: groupDaemon,
	}
	parent.AddCommand(newBadgesListCmd(opts))
	return parent
}

// canonicalNumericID normalizes a whitespace- and zero-padded numeric identifier
// (e.g. " 00113 " -> "113", "000" -> "") for leading-zero-insensitive matching.
func canonicalNumericID(raw string) string {
	return strings.TrimLeft(strings.TrimSpace(raw), "0")
}

// formatBadgeGroupLabel formats an employee's TimeAccess access group ID and name
// as "<id> (<name>)" while trimming SQL whitespace padding.
func formatBadgeGroupLabel(e timeaccess.BadgeDirectoryEntry) string {
	id := strings.TrimSpace(e.AccessGroup)
	name := strings.TrimSpace(e.AccessGroupName)
	switch {
	case name == "":
		return id
	case id == "":
		return name
	default:
		return id + " (" + name + ")"
	}
}

func matchesBadgeGroup(e timeaccess.BadgeDirectoryEntry, wantGroup, wantGroupCanon string, wantGroupNumeric bool) bool {
	if wantGroup == "" {
		return true
	}
	grpID := strings.TrimSpace(e.AccessGroup)
	if strings.EqualFold(grpID, wantGroup) {
		return true
	}
	if wantGroupNumeric && grpID != "" {
		if n, err := strconv.Atoi(grpID); err == nil && n >= 0 && canonicalNumericID(grpID) == wantGroupCanon {
			return true
		}
	}
	return strings.Contains(strings.ToLower(strings.TrimSpace(e.AccessGroupName)), wantGroup)
}

func matchesBadgeSearch(e timeaccess.BadgeDirectoryEntry, company, groupLabel, wantSearch string) bool {
	if wantSearch == "" {
		return true
	}
	fields := [...]string{
		e.DisplayName, e.FirstName, e.ADUsername, e.LoginName,
		e.Email, e.BadgeID, company, groupLabel,
	}
	for _, f := range fields {
		if f != "" && strings.Contains(strings.ToLower(f), wantSearch) {
			return true
		}
	}
	// Support multi-word full-name queries (e.g. "Alice Smith" or "Smith Alice")
	// only when the query actually contains a space.
	if strings.ContainsRune(wantSearch, ' ') {
		fn := strings.ToLower(strings.TrimSpace(e.FirstName))
		sn := strings.ToLower(strings.TrimSpace(e.DisplayName))
		if fn != "" && sn != "" && (strings.Contains(fn+" "+sn, wantSearch) || strings.Contains(sn+" "+fn, wantSearch)) {
			return true
		}
	}
	var numBuf [maxInt64TextBytes]byte
	return bytes.Contains(strconv.AppendInt(numBuf[:0], int64(e.EmployeeNo), 10), []byte(wantSearch))
}

// badgeDirectoryColumns returns the standard badge/user table columns shared by
// `badge list`, `door show --show-users`, and `group show`. Login and Email are
// hidden by default and revealed when wide is true.
func badgeDirectoryColumns(wide, includeGroup bool) []tblx.Column {
	loginCol := tblx.LeftColumn("Login")
	loginCol.Hidden = !wide
	emailCol := tblx.LeftColumn("Email")
	emailCol.Hidden = !wide

	cols := make([]tblx.Column, 0, badgeTableMaxCols)
	cols = append(cols,
		tblx.LeftColumn("Badge"),
		tblx.LeftColumn("Company"),
		tblx.RightColumn("EmpNo"),
		tblx.LeftColumn("Name"),
		tblx.LeftColumn("First Name"),
		tblx.LeftColumn("sAMAccountName"),
		loginCol,
		emailCol,
	)
	if includeGroup {
		cols = append(cols, tblx.LeftColumn("Access Group"))
	}
	cols = append(cols, tblx.LeftColumn("Active"))
	return cols
}

// buildBadgeDirectoryRow constructs one badge/user table row with consistent
// visual toning across all CLI views:
//   - Inactive employees (or rows muted by an inactive parent group) are muted.
//   - Active assigned badges without a correlated AD sAMAccountName are
//     highlighted with [tblx.ToneWarning] so operators spot unmatched accounts.
func buildBadgeDirectoryRow(e timeaccess.BadgeDirectoryEntry, company, groupLabel string, includeGroup, forceMute bool) tblx.Row {
	row := make(tblx.Row, 0, badgeTableMaxCols)
	row = append(row,
		displayBadgeID(e.BadgeID),
		company,
		e.EmployeeNo,
		e.DisplayName,
		e.FirstName,
		e.ADUsername,
		e.LoginName,
		e.Email,
	)
	if includeGroup {
		row = append(row, groupLabel)
	}
	row = append(row, e.Active)

	if forceMute || !e.Active {
		muteRow(row)
	} else if hasAssignedBadge(e.BadgeID) && strings.TrimSpace(e.ADUsername) == "" {
		toneRow(row, tblx.ToneWarning)
	}
	return row
}

// filterBadgeRows filters TimeAccess badge directory entries according to opts and
// formats matching entries into styled table rows.
//
// Employees without an assigned badge (empty or all-zero BadgeID) are excluded
// by default unless opts.showAll is set. When opts.activeOnly is set, only
// active entries with an assigned badge are included (matching --active-only).
func filterBadgeRows(entries []timeaccess.BadgeDirectoryEntry, opts badgeFilterOpts) []tblx.Row {
	trimmedBadge := strings.TrimSpace(opts.badge)
	hasBadgeFilter := trimmedBadge != ""
	wantBadge := canonicalNumericID(trimmedBadge)
	wantSearch := strings.ToLower(strings.TrimSpace(opts.search))
	wantGroup := strings.ToLower(strings.TrimSpace(opts.group))
	wantGroupCanon := ""
	wantGroupNumeric := false
	if wantGroup != "" {
		if n, err := strconv.Atoi(wantGroup); err == nil && n >= 0 {
			wantGroupCanon = canonicalNumericID(wantGroup)
			wantGroupNumeric = true
		}
	}

	rows := make([]tblx.Row, 0, len(entries))
	for _, e := range entries {
		assigned := hasAssignedBadge(e.BadgeID)
		if !opts.showAll && !assigned {
			continue
		}
		if opts.activeOnly && (!e.Active || !assigned) {
			continue
		}
		if hasBadgeFilter && canonicalNumericID(e.BadgeID) != wantBadge {
			continue
		}
		if !matchesBadgeGroup(e, wantGroup, wantGroupCanon, wantGroupNumeric) {
			continue
		}
		company := companyLabel(e.CompanyID, e.CompanyName)
		groupLabel := formatBadgeGroupLabel(e)
		if !matchesBadgeSearch(e, company, groupLabel, wantSearch) {
			continue
		}
		rows = append(rows, buildBadgeDirectoryRow(e, company, groupLabel, true, false))
	}
	return rows
}

func newBadgesListCmd(opts *rootOpts) *cobra.Command {
	var (
		filter badgeFilterOpts
		wide   bool
		tf     tableFlags
	)
	cmd := &cobra.Command{
		Use:     cmdList,
		Aliases: []string{"ls"},
		Short:   "List badges and associated employee/user mappings from TimeAccess SQL",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			entries, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]timeaccess.BadgeDirectoryEntry, error) {
				return r.ListBadges(cmd.Context())
			})
			if err != nil {
				return err
			}
			rows := filterBadgeRows(entries, filter)
			model := tblx.Table{
				Title:   fmt.Sprintf("TimeAccess Badges & Users (%d)", len(rows)),
				Columns: badgeDirectoryColumns(wide, true),
				Rows:    rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVar(&filter.badge, "badge", "", "Filter by badge number (leading zeros ignored)")
	cmd.Flags().StringVar(&filter.search, "search", "", "Substring match across name, sAMAccountName, login, email, company, group, badge, or employee number")
	cmd.Flags().StringVar(&filter.group, "group", "", "Filter by TimeAccess access group ID (PEZUTRITT) or name")
	cmd.Flags().BoolVarP(&filter.showAll, "all", "a", false, "Include employees without an assigned badge (badge ID 0)")
	cmd.Flags().BoolVar(&filter.activeOnly, "active-only", false, "Only show employees with an assigned active badge")
	cmd.Flags().BoolVarP(&wide, "wide", "w", false, "Show hidden Login and Email columns")
	addTableFlags(cmd, &tf, "sekid-badge-list")
	return cmd
}
