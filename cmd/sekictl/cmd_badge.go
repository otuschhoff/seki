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
		Use:     "list",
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
			hasBadgeFilter := strings.TrimSpace(badgeFilter) != ""
			wantBadge := strings.TrimLeft(strings.TrimSpace(badgeFilter), "0")
			wantSearch := strings.ToLower(strings.TrimSpace(search))
			wantGroup := strings.ToLower(strings.TrimSpace(groupFilter))

			rows := make([]tblx.Row, 0, len(entries))
			for _, e := range entries {
				if !showAll && !hasAssignedBadge(e.BadgeID) {
					continue
				}
				if activeOnly && !e.Active {
					continue
				}
				if hasBadgeFilter && strings.TrimLeft(e.BadgeID, "0") != wantBadge {
					continue
				}
				if wantGroup != "" &&
					!strings.EqualFold(e.AccessGroup, wantGroup) &&
					!strings.Contains(strings.ToLower(e.AccessGroupName), wantGroup) {
					continue
				}
				company := companyLabel(e.CompanyID, e.CompanyName)
				groupLabel := e.AccessGroup
				if e.AccessGroupName != "" {
					if groupLabel != "" {
						groupLabel = fmt.Sprintf("%s (%s)", groupLabel, e.AccessGroupName)
					} else {
						groupLabel = e.AccessGroupName
					}
				}
				if wantSearch != "" &&
					!strings.Contains(strings.ToLower(e.DisplayName), wantSearch) &&
					!strings.Contains(strings.ToLower(e.FirstName), wantSearch) &&
					!strings.Contains(strings.ToLower(e.ADUsername), wantSearch) &&
					!strings.Contains(strings.ToLower(e.LoginName), wantSearch) &&
					!strings.Contains(strings.ToLower(e.Email), wantSearch) &&
					!strings.Contains(strings.ToLower(e.BadgeID), wantSearch) &&
					!strings.Contains(strings.ToLower(company), wantSearch) &&
					!strings.Contains(strings.ToLower(groupLabel), wantSearch) &&
					!strings.Contains(strconv.Itoa(e.EmployeeNo), wantSearch) {
					continue
				}
				row := tblx.Row{
					displayBadgeID(e.BadgeID),
					company,
					e.EmployeeNo,
					e.DisplayName,
					e.FirstName,
					e.ADUsername,
					e.LoginName,
					e.Email,
					groupLabel,
					e.Active,
				}
				if !e.Active {
					muteRow(row)
				} else if strings.TrimSpace(e.ADUsername) == "" {
					toneRow(row, tblx.ToneWarning)
				}
				rows = append(rows, row)
			}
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
