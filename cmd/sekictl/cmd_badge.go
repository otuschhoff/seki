package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/adapters/timeaccess"
)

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

func formatBadgeGroupLabel(e TimeAccess.BadgeDirectoryEntry) string {
	if e.AccessGroupName == "" {
		return e.AccessGroup
	}
	if e.AccessGroup != "" {
		return fmt.Sprintf("%s (%s)", e.AccessGroup, e.AccessGroupName)
	}
	return e.AccessGroupName
}

func matchesBadgeSearch(e TimeAccess.BadgeDirectoryEntry, company, groupLabel, wantSearch string) bool {
	if wantSearch == "" {
		return true
	}
	fields := [...]string{
		e.DisplayName, e.FirstName, e.ADUsername, e.LoginName,
		e.Email, e.BadgeID, company, groupLabel, strconv.Itoa(e.EmployeeNo),
	}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), wantSearch) {
			return true
		}
	}
	return false
}

func filterBadgeRows(entries []TimeAccess.BadgeDirectoryEntry, badgeFilter, search, groupFilter string, activeOnly, showAll bool) []tblx.Row {
	hasBadgeFilter := strings.TrimSpace(badgeFilter) != ""
	wantBadge := strings.TrimLeft(strings.TrimSpace(badgeFilter), "0")
	wantSearch := strings.ToLower(strings.TrimSpace(search))
	wantGroup := strings.ToLower(strings.TrimSpace(groupFilter))

	rows := make([]tblx.Row, 0, len(entries))
	for _, e := range entries {
		if (!showAll && !hasAssignedBadge(e.BadgeID)) || (activeOnly && !e.Active) {
			continue
		}
		if hasBadgeFilter && strings.TrimLeft(e.BadgeID, "0") != wantBadge {
			continue
		}
		if wantGroup != "" && !strings.EqualFold(e.AccessGroup, wantGroup) && !strings.Contains(strings.ToLower(e.AccessGroupName), wantGroup) {
			continue
		}
		company := companyLabel(e.CompanyID, e.CompanyName)
		groupLabel := formatBadgeGroupLabel(e)
		if !matchesBadgeSearch(e, company, groupLabel, wantSearch) {
			continue
		}
		row := tblx.Row{
			displayBadgeID(e.BadgeID), company, e.EmployeeNo,
			e.DisplayName, e.FirstName, e.ADUsername, e.LoginName, e.Email,
			groupLabel, e.Active,
		}
		if !e.Active {
			muteRow(row)
		} else if strings.TrimSpace(e.ADUsername) == "" {
			toneRow(row, tblx.ToneWarning)
		}
		rows = append(rows, row)
	}
	return rows
}

func newBadgesListCmd(opts *rootOpts) *cobra.Command {
	var (
		badgeFilter string
		search      string
		groupFilter string
		activeOnly  bool
		showAll     bool
		wide        bool
		tf          tableFlags
	)
	cmd := &cobra.Command{
		Use:     cmdList,
		Aliases: []string{"ls"},
		Short:   "List badges and associated employee/user mappings from TimeAccess SQL",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			entries, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]TimeAccess.BadgeDirectoryEntry, error) {
				return r.ListBadges(cmd.Context())
			})
			if err != nil {
				return err
			}
			rows := filterBadgeRows(entries, badgeFilter, search, groupFilter, activeOnly, showAll)
			loginCol := tblx.LeftColumn("Login")
			loginCol.Hidden = !wide
			emailCol := tblx.LeftColumn("Email")
			emailCol.Hidden = !wide
			model := tblx.Table{
				Title: fmt.Sprintf("TimeAccess Badges & Users (%d)", len(rows)),
				Columns: []tblx.Column{
					tblx.LeftColumn("Badge"),
					tblx.LeftColumn("Company"),
					tblx.RightColumn("EmpNo"),
					tblx.LeftColumn("Name"),
					tblx.LeftColumn("First Name"),
					tblx.LeftColumn("sAMAccountName"),
					loginCol,
					emailCol,
					tblx.LeftColumn("Access Group"),
					tblx.LeftColumn("Active"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVar(&badgeFilter, "badge", "", "Filter by badge number (leading zeros ignored)")
	cmd.Flags().StringVar(&search, "search", "", "Substring match across name, login, email, company, group, badge, or employee number")
	cmd.Flags().StringVar(&groupFilter, "group", "", "Filter by TimeAccess access group ID (PEZUTRITT) or name")
	cmd.Flags().BoolVarP(&showAll, "all", "a", false, "Include employees without an assigned badge (badge ID 0)")
	cmd.Flags().BoolVar(&activeOnly, "active-only", false, "Only show employees with an assigned active badge")
	cmd.Flags().BoolVarP(&wide, "wide", "w", false, "Show hidden Login and Email columns")
	addTableFlags(cmd, &tf, "sekid-badge-list")
	return cmd
}
