package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/control"
)

func newGroupsCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "group",
		Aliases: []string{"groups", "g"},
		Short:   "Manage and inspect TimeAccess access groups, door rules, and assigned users/badges",
		GroupID: groupDaemon,
	}
	parent.AddCommand(
		newGroupsListCmd(opts),
		newGroupsShowCmd(opts),
		newGroupsAddCmd(opts),
		newGroupsModifyCmd(opts),
		newGroupsSetDisabledCmd(opts, true),
		newGroupsSetDisabledCmd(opts, false),
		newGroupsDeleteCmd(opts),
		newGroupsReloadCmd(opts),
		newGroupRuleCmd(opts),
	)
	return parent
}

func newGroupsListCmd(opts *rootOpts) *cobra.Command {
	var (
		search     string
		activeOnly bool
		tf         tableFlags
	)
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List all access groups with state, badge/user counts, door counts, and schedule",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			groups, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.AccessGroupInfo, error) {
				return r.ListGroups(cmd.Context())
			})
			if err != nil {
				return err
			}
			wantSearch := strings.ToLower(strings.TrimSpace(search))
			rows := make([]tblx.Row, 0, len(groups))
			for _, g := range groups {
				if activeOnly && !g.Active {
					continue
				}
				if wantSearch != "" &&
					!strings.Contains(strings.ToLower(g.Name), wantSearch) &&
					!strings.Contains(strings.ToLower(g.Code), wantSearch) &&
					!strings.Contains(strconv.Itoa(g.ID), wantSearch) &&
					!strings.Contains(strings.ToLower(g.State), wantSearch) {
					continue
				}
				stateTone := tblx.ToneMuted
				switch g.State {
				case control.AccessGroupStateActive:
					stateTone = tblx.ToneSuccess
				case control.AccessGroupStateDeleted:
					stateTone = tblx.ToneCritical
				}
				doorsStr := strconv.Itoa(g.DoorCount)
				if g.AllDoors {
					doorsStr = fmt.Sprintf("ALL (%d)", g.DoorCount)
				}
				row := tblx.Row{
					g.ID,
					g.Code,
					g.Name,
					tblx.Cell{Value: g.State, Text: g.State, Tone: stateTone},
					fmt.Sprintf("%d/%d", g.ActiveBadges, g.UsersTotal),
					doorsStr,
					g.RuleCount,
					g.Schedule,
					g.ValidFrom,
				}
				if !g.Active {
					muteRow(row)
				}
				rows = append(rows, row)
			}
			model := tblx.Table{
				Title: fmt.Sprintf("TimeAccess Access Groups (%d)", len(rows)),
				Columns: []tblx.Column{
					tblx.RightColumn("ID"),
					tblx.LeftColumn("Code"),
					tblx.LeftColumn("Name"),
					tblx.LeftColumn("State"),
					tblx.RightColumn("Badges (Act/Tot)"),
					tblx.RightColumn("Doors"),
					tblx.RightColumn("Rules"),
					tblx.LeftColumn("Schedule"),
					tblx.LeftColumn("Valid From"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVar(&search, "search", "", "Substring match across group ID, code, name, or state")
	cmd.Flags().BoolVar(&activeOnly, "active-only", false, "Only show active access groups")
	addTableFlags(cmd, &tf, "sekid-group-list")
	return cmd
}

func newGroupsShowCmd(opts *rootOpts) *cobra.Command {
	var (
		activeOnly bool
		tf         tableFlags
	)
	cmd := &cobra.Command{
		Use:   "show <id|code|name>",
		Short: "Show full details, door access rules, and assigned users/badges for an access group",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			groups, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.AccessGroupInfo, error) {
				return r.ListGroups(cmd.Context())
			})
			if err != nil {
				return err
			}
			want := strings.TrimSpace(args[0])
			var matched *control.AccessGroupInfo
			// Prefer exact ID or code match before substring name match.
			for i := range groups {
				if strconv.Itoa(groups[i].ID) == want || strings.EqualFold(groups[i].Code, want) {
					matched = &groups[i]
					break
				}
			}
			if matched == nil {
				for i := range groups {
					if control.MatchAccessGroup(groups[i], want) {
						matched = &groups[i]
						break
					}
				}
			}
			if matched == nil {
				return fmt.Errorf("access group %q not found", want)
			}
			g := *matched

			doorsSummary := strconv.Itoa(g.DoorCount)
			if g.AllDoors {
				doorsSummary = fmt.Sprintf("ALL (%d access-enabled doors)", g.DoorCount)
			}
			summary := tblx.Table{
				Title:   fmt.Sprintf("Access Group %d: %s", g.ID, g.Name),
				Columns: []tblx.Column{tblx.LeftColumn("Field"), tblx.LeftColumn("Value")},
				Rows: []tblx.Row{
					{"Group ID (ZGLNR)", g.ID},
					{"TermProto Code (ZGBEZGR)", g.Code},
					{"Name", g.Name},
					{"State", g.State},
					{"Deleted (ZGLKZ)", g.Deleted},
					{"Active Badges / Total Users", fmt.Sprintf("%d / %d", g.ActiveBadges, g.UsersTotal)},
					{"Doors", doorsSummary},
					{"Rules", g.RuleCount},
					{"Schedule Summary", g.Schedule},
					{"Valid From", g.ValidFrom},
				},
			}
			if err := renderAndExport(cmd, summary, tf); err != nil {
				return err
			}

			doorRows := make([]tblx.Row, 0, len(g.Doors))
			for _, dr := range g.Doors {
				ctrl := dr.ControllerID
				if dr.ControllerName != "" {
					if ctrl != "" {
						ctrl = fmt.Sprintf("%s (%s)", ctrl, dr.ControllerName)
					} else {
						ctrl = dr.ControllerName
					}
				}
				doorID := dr.DoorID
				if dr.Wildcard {
					doorID = "*"
				}
				row := tblx.Row{
					doorID,
					dr.Address,
					dr.TerminalIdx,
					dr.DoorName,
					ctrl,
					fmt.Sprintf("%s-%s", dr.FromHHMM, dr.ToHHMM),
					dr.Days,
					dr.ValidFrom,
				}
				if dr.Days == "None" {
					muteRow(row)
				}
				doorRows = append(doorRows, row)
			}
			doorsTable := tblx.Table{
				Title: fmt.Sprintf("Door Access Rules (%d)", len(doorRows)),
				Columns: []tblx.Column{
					tblx.LeftColumn("Door ID"),
					tblx.LeftColumn("Addr"),
					tblx.RightColumn("TEINDEX"),
					tblx.LeftColumn("Door Name"),
					tblx.LeftColumn("Controller"),
					tblx.LeftColumn("Time Window"),
					tblx.LeftColumn("Days"),
					tblx.LeftColumn("Valid From"),
				},
				Rows: doorRows,
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout())
			if err := renderAndExport(cmd, doorsTable, tableFlags{}); err != nil {
				return err
			}

			memberRows := make([]tblx.Row, 0, len(g.Members))
			for _, m := range g.Members {
				if activeOnly && !m.Active {
					continue
				}
				company := m.CompanyName
				if company == "" {
					company = strconv.Itoa(m.CompanyID)
				}
				row := tblx.Row{
					m.BadgeID,
					company,
					m.EmployeeNo,
					m.DisplayName,
					m.FirstName,
					m.LoginName,
					m.Email,
					m.Active,
				}
				if !m.Active {
					muteRow(row)
				}
				memberRows = append(memberRows, row)
			}
			membersTable := tblx.Table{
				Title: fmt.Sprintf("Assigned Users & Badges (%d)", len(memberRows)),
				Columns: []tblx.Column{
					tblx.LeftColumn("Badge"),
					tblx.LeftColumn("Company"),
					tblx.RightColumn("EmpNo"),
					tblx.LeftColumn("Name"),
					tblx.LeftColumn("First Name"),
					tblx.LeftColumn("Login"),
					tblx.LeftColumn("Email"),
					tblx.LeftColumn("Active"),
				},
				Rows: memberRows,
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout())
			return renderAndExport(cmd, membersTable, tableFlags{})
		},
	}
	cmd.Flags().BoolVar(&activeOnly, "active-only", false, "Only list assigned users with an active badge")
	addTableFlags(cmd, &tf, "sekid-group-detail")
	return cmd
}
