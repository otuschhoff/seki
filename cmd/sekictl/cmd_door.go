package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/control"
)

func newDoorsCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "door",
		Aliases: []string{"doors", "d"},
		Short:   "Manage and inspect individual doors and their mapping to TermProto terminals",
		GroupID: groupDaemon,
	}
	parent.AddCommand(
		newDoorsListCmd(opts),
		newDoorsShowCmd(opts),
		newDoorsByTerminalCmd(opts),
		newDoorsAddCmd(opts),
		newDoorsModifyCmd(opts),
		newDoorsDeleteCmd(opts),
		newDoorsReloadCmd(opts),
	)
	return parent
}

func buildDoorListRows(doors []control.DoorInfo, terminalFilter string, accessOnly, activeOnly bool) []tblx.Row {
	rows := make([]tblx.Row, 0, len(doors))
	for _, d := range doors {
		if (accessOnly && !d.AccessEnabled) || (activeOnly && !d.Active) {
			continue
		}
		if terminalFilter != "" && !control.MatchDoorController(d, terminalFilter) {
			continue
		}
		accessTone := tblx.ToneCritical
		if d.AccessEnabled {
			accessTone = tblx.ToneSuccess
		}
		row := tblx.Row{
			d.DoorID, d.Address, d.Index, d.Name,
			tblx.Cell{Value: d.AccessEnabled, Text: strconv.FormatBool(d.AccessEnabled), Tone: accessTone},
			d.Active, d.ControllerID, d.ControllerAddr, d.ControllerName, d.ControllerIP, d.Source,
		}
		if !d.Active {
			muteRow(row)
		}
		rows = append(rows, row)
	}
	return rows
}

func newDoorsListCmd(opts *rootOpts) *cobra.Command {
	var (
		terminalFilter string
		accessOnly     bool
		activeOnly     bool
		tf             tableFlags
	)
	cmd := &cobra.Command{
		Use:     cmdList,
		Aliases: []string{"ls"},
		Short:   "List individual doors/readers and the physical terminal controlling each door",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			doors, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.DoorInfo, error) {
				return r.ListDoors(cmd.Context())
			})
			if err != nil {
				return err
			}
			rows := buildDoorListRows(doors, terminalFilter, accessOnly, activeOnly)
			model := tblx.Table{
				Title: fmt.Sprintf("Doors -> Controller Terminals (%d)", len(rows)),
				Columns: []tblx.Column{
					tblx.LeftColumn("Door ID"),
					tblx.LeftColumn("Addr"),
					tblx.RightColumn("TEINDEX"),
					tblx.LeftColumn("Door Name"),
					tblx.LeftColumn("Access"),
					tblx.LeftColumn("Active"),
					tblx.LeftColumn("Controller ID"),
					tblx.LeftColumn("Ctrl Addr"),
					tblx.LeftColumn("Controller Name"),
					tblx.LeftColumn("Controller IP"),
					tblx.LeftColumn("Source"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVar(&terminalFilter, "terminal", "", "Filter doors controlled by terminal ID, address, name, or IP")
	cmd.Flags().BoolVar(&accessOnly, "access-only", false, "Only show access-control enabled doors")
	cmd.Flags().BoolVar(&activeOnly, "active-only", false, "Only show active doors")
	addTableFlags(cmd, &tf, "sekid-doors")
	return cmd
}

func formatControlledDoorsSummary(doors []control.DoorInfo) string {
	labels := make([]string, 0, len(doors))
	for _, d := range doors {
		if d.Name != "" {
			labels = append(labels, fmt.Sprintf("%s(%s) %s", d.DoorID, d.Address, d.Name))
		} else {
			labels = append(labels, fmt.Sprintf("%s(%s)", d.DoorID, d.Address))
		}
	}
	return strings.Join(labels, "; ")
}

func buildDoorsByTerminalRows(doors []control.DoorInfo, wantCtrl string, accessOnly bool) []tblx.Row {
	type ctrlGroup struct {
		id, addr, name, ip, model string
		doors                     []control.DoorInfo
	}
	groups := make(map[string]*ctrlGroup)
	for _, d := range doors {
		if (accessOnly && !d.AccessEnabled) || (wantCtrl != "" && !control.MatchDoorController(d, wantCtrl)) {
			continue
		}
		key := d.ControllerID
		if key == "" {
			key = "(unmapped)"
		}
		g, ok := groups[key]
		if !ok {
			g = &ctrlGroup{id: key, addr: d.ControllerAddr, name: d.ControllerName, ip: d.ControllerIP, model: d.ControllerModel}
			groups[key] = g
		}
		g.doors = append(g.doors, d)
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	rows := make([]tblx.Row, 0, len(keys))
	for _, k := range keys {
		g, ok := groups[k]
		if !ok || g == nil {
			continue
		}
		rows = append(rows, tblx.Row{g.id, g.addr, g.name, g.ip, g.model, len(g.doors), formatControlledDoorsSummary(g.doors)})
	}
	return rows
}

func newDoorsByTerminalCmd(opts *rootOpts) *cobra.Command {
	var (
		accessOnly bool
		tf         tableFlags
	)
	cmd := &cobra.Command{
		Use:     "by-terminal [terminal-id]",
		Aliases: []string{"terminals", "ctrl"},
		Short:   "Show each physical controller terminal and all individual doors it controls",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			wantCtrl := ""
			if len(args) == 1 {
				wantCtrl = args[0]
			}
			doors, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.DoorInfo, error) {
				return r.ListDoors(cmd.Context())
			})
			if err != nil {
				return err
			}
			rows := buildDoorsByTerminalRows(doors, wantCtrl, accessOnly)
			model := tblx.Table{
				Title: fmt.Sprintf("Controller Terminals -> Controlled Doors (%d)", len(rows)),
				Columns: []tblx.Column{
					tblx.LeftColumn("Controller ID"),
					tblx.LeftColumn("Addr"),
					tblx.LeftColumn("Name"),
					tblx.LeftColumn("IP"),
					tblx.LeftColumn("Model"),
					tblx.RightColumn("Doors"),
					tblx.LeftColumn("Controlled Doors"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().BoolVar(&accessOnly, "access-only", false, "Only include access-control enabled doors")
	addTableFlags(cmd, &tf, "sekid-doors-by-terminal")
	return cmd
}

type matchedDoorGroup struct {
	group control.AccessGroupInfo
	rule  control.AccessGroupDoorRule
	via   string
}

func matchDoorAccessGroups(d control.DoorInfo, groups []control.AccessGroupInfo, activeOnly bool) []matchedDoorGroup {
	var matched []matchedDoorGroup
	for _, g := range groups {
		if activeOnly && !g.Active {
			continue
		}
		for _, dr := range g.Doors {
			if ok, via := control.DoorMatchesRule(d, dr); ok {
				matched = append(matched, matchedDoorGroup{group: g, rule: dr, via: via})
			}
		}
	}
	return matched
}

func renderDoorAssignedGroups(cmd *cobra.Command, matchedGroups []matchedDoorGroup) error {
	const doorGroupBadgesColIdx = 5
	grpRows := make([]tblx.Row, 0, len(matchedGroups))
	for _, mg := range matchedGroups {
		g, dr := mg.group, mg.rule
		var badgesCell any
		switch {
		case g.UsersTotal == 0:
			badgesCell = tblx.Cell{Value: "empty", Text: "empty", Tone: tblx.ToneWarning}
		case g.ActiveBadges == 0:
			txt := fmt.Sprintf("-/%d", g.UsersTotal)
			badgesCell = tblx.Cell{Value: txt, Text: txt, Tone: tblx.ToneMuted}
		default:
			badgesCell = fmt.Sprintf("%d/%d", g.ActiveBadges, g.UsersTotal)
		}
		row := tblx.Row{
			g.ID, g.Code, g.Name, accessGroupStateCell(g.State), mg.via,
			badgesCell, fmt.Sprintf("%s-%s", dr.FromHHMM, dr.ToHHMM), dr.Days, dr.ValidFrom,
		}
		if !g.Active || dr.Days == control.DayMaskNoneLabel || g.UsersTotal == 0 {
			muteRow(row)
			if g.UsersTotal == 0 {
				row[doorGroupBadgesColIdx] = badgesCell
			}
		}
		grpRows = append(grpRows, row)
	}
	grpTable := tblx.Table{
		Title: fmt.Sprintf("Assigned Access Groups (%d)", len(grpRows)),
		Columns: []tblx.Column{
			tblx.RightColumn("ID"),
			tblx.LeftColumn("Code"),
			tblx.LeftColumn("Name"),
			tblx.LeftColumn("State"),
			tblx.LeftColumn("Match"),
			tblx.RightColumn("Badges (Act/Tot)"),
			tblx.LeftColumn("Time Window"),
			tblx.LeftColumn("Days"),
			tblx.LeftColumn("Valid From"),
		},
		Rows: grpRows,
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout())
	return renderAndExport(cmd, grpTable, tableFlags{})
}

func renderDoorAuthorizedUsers(cmd *cobra.Command, matchedGroups []matchedDoorGroup, activeOnly, wide bool) error {
	type userKey struct {
		companyID  int
		employeeNo int
		badgeID    string
	}
	seenUsers := make(map[userKey]struct{})
	var userRows []tblx.Row
	for _, mg := range matchedGroups {
		g := mg.group
		groupLabel := fmt.Sprintf("%d (%s)", g.ID, g.Name)
		for _, m := range g.Members {
			if activeOnly && !m.Active {
				continue
			}
			k := userKey{companyID: m.CompanyID, employeeNo: m.EmployeeNo, badgeID: m.BadgeID}
			if _, dup := seenUsers[k]; dup {
				continue
			}
			seenUsers[k] = struct{}{}
			row := tblx.Row{
				displayBadgeID(m.BadgeID), companyLabel(m.CompanyID, m.CompanyName), m.EmployeeNo,
				m.DisplayName, m.FirstName, m.ADUsername, m.LoginName, m.Email, groupLabel, m.Active,
			}
			if !m.Active || !g.Active {
				muteRow(row)
			} else if strings.TrimSpace(m.ADUsername) == "" {
				toneRow(row, tblx.ToneWarning)
			}
			userRows = append(userRows, row)
		}
	}
	loginCol := tblx.LeftColumn("Login")
	loginCol.Hidden = !wide
	emailCol := tblx.LeftColumn("Email")
	emailCol.Hidden = !wide
	usersTable := tblx.Table{
		Title: fmt.Sprintf("Users in Assigned Groups (%d)", len(userRows)),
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
		Rows: userRows,
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout())
	return renderAndExport(cmd, usersTable, tableFlags{})
}

func newDoorsShowCmd(opts *rootOpts) *cobra.Command {
	var (
		showUsers  bool
		activeOnly bool
		wide       bool
		tf         tableFlags
	)
	cmd := &cobra.Command{
		Use:   "show <door-id|addr|teindex|name>",
		Short: "Show detailed mapping, assigned access groups, and optionally authorized users for one door",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			doors, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.DoorInfo, error) {
				return r.ListDoors(cmd.Context())
			})
			if err != nil {
				return err
			}
			want := strings.TrimSpace(args[0])
			var matched *control.DoorInfo
			for i := range doors {
				if control.MatchDoor(doors[i], want) {
					matched = &doors[i]
					break
				}
			}
			if matched == nil {
				return fmt.Errorf("door %q not found", want)
			}
			d := *matched
			model := tblx.Table{
				Title:   fmt.Sprintf("Door %s (%s)", d.DoorID, d.Name),
				Columns: []tblx.Column{tblx.LeftColumn("Field"), tblx.LeftColumn("Value")},
				Rows: []tblx.Row{
					{"Door ID", d.DoorID},
					{labelTermProtoAddress, d.Address},
					{"GID / DID", fmt.Sprintf("%d / %d", d.GID, d.DID)},
					{"TimeAccess TEINDEX", d.Index},
					{"Door Name", d.Name},
					{"Type", d.Type},
					{"Active", d.Active},
					{"Access Enabled", d.AccessEnabled},
					{"Controller ID", d.ControllerID},
					{"Controller Address", d.ControllerAddr},
					{"Controller Name", d.ControllerName},
					{"Controller IP", d.ControllerIP},
					{"Controller Model", d.ControllerModel},
					{"Mapping Source", d.Source},
				},
			}
			if err := renderAndExport(cmd, model, tf); err != nil {
				return err
			}

			groups, _, grpErr := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.AccessGroupInfo, error) {
				return r.ListGroups(cmd.Context())
			})
			if grpErr != nil {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "note: access group lookup unavailable (%v)\n", grpErr)
				return nil
			}
			matchedGroups := matchDoorAccessGroups(d, groups, activeOnly)
			if err := renderDoorAssignedGroups(cmd, matchedGroups); err != nil {
				return err
			}
			if !showUsers {
				return nil
			}
			return renderDoorAuthorizedUsers(cmd, matchedGroups, activeOnly, wide)
		},
	}
	cmd.Flags().BoolVar(&showUsers, "show-users", false, "Also display all users/badges belonging to the assigned access groups")
	cmd.Flags().BoolVar(&activeOnly, "active-only", false, "Only show active access groups and active badges")
	cmd.Flags().BoolVarP(&wide, "wide", "w", false, "Show hidden Login and Email columns")
	addTableFlags(cmd, &tf, "sekid-door-detail")
	return cmd
}
