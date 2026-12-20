package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/control"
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
				companyLabel := e.CompanyName
				if companyLabel == "" {
					companyLabel = strconv.Itoa(e.CompanyID)
				}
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
					!strings.Contains(strings.ToLower(e.LoginName), wantSearch) &&
					!strings.Contains(strings.ToLower(e.Email), wantSearch) &&
					!strings.Contains(strings.ToLower(e.BadgeID), wantSearch) &&
					!strings.Contains(strings.ToLower(companyLabel), wantSearch) &&
					!strings.Contains(strings.ToLower(groupLabel), wantSearch) &&
					!strings.Contains(strconv.Itoa(e.EmployeeNo), wantSearch) {
					continue
				}
				row := tblx.Row{
					e.BadgeID,
					companyLabel,
					e.EmployeeNo,
					e.DisplayName,
					e.FirstName,
					e.LoginName,
					e.Email,
					groupLabel,
					e.Active,
				}
				if !e.Active {
					muteRow(row)
				}
				rows = append(rows, row)
			}
			model := tblx.Table{
				Title: fmt.Sprintf("TimeAccess Badges & Users (%d)", len(rows)),
				Columns: []tblx.Column{
					tblx.LeftColumn("Badge"),
					tblx.LeftColumn("Company"),
					tblx.RightColumn("EmpNo"),
					tblx.LeftColumn("Name"),
					tblx.LeftColumn("First Name"),
					tblx.LeftColumn("Login"),
					tblx.LeftColumn("Email"),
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
	cmd.Flags().BoolVar(&activeOnly, "active-only", false, "Only show employees with an assigned active badge")
	addTableFlags(cmd, &tf, "sekid-badge-list")
	return cmd
}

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

func newDoorsListCmd(opts *rootOpts) *cobra.Command {
	var (
		terminalFilter string
		accessOnly     bool
		activeOnly     bool
		tf             tableFlags
	)
	cmd := &cobra.Command{
		Use:     "list",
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
			rows := make([]tblx.Row, 0, len(doors))
			for _, d := range doors {
				if accessOnly && !d.AccessEnabled {
					continue
				}
				if activeOnly && !d.Active {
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
					d.DoorID,
					d.Address,
					d.Index,
					d.Name,
					tblx.Cell{Value: d.AccessEnabled, Text: strconv.FormatBool(d.AccessEnabled), Tone: accessTone},
					d.Active,
					d.ControllerID,
					d.ControllerAddr,
					d.ControllerName,
					d.ControllerIP,
					d.Source,
				}
				if !d.Active {
					muteRow(row)
				}
				rows = append(rows, row)
			}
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

			type ctrlGroup struct {
				id    string
				addr  string
				name  string
				ip    string
				model string
				doors []control.DoorInfo
			}
			groups := make(map[string]*ctrlGroup)
			for _, d := range doors {
				if accessOnly && !d.AccessEnabled {
					continue
				}
				if wantCtrl != "" && !control.MatchDoorController(d, wantCtrl) {
					continue
				}
				key := d.ControllerID
				if key == "" {
					key = "(unmapped)"
				}
				g, ok := groups[key]
				if !ok {
					g = &ctrlGroup{
						id:    key,
						addr:  d.ControllerAddr,
						name:  d.ControllerName,
						ip:    d.ControllerIP,
						model: d.ControllerModel,
					}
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
				g := groups[k]
				labels := make([]string, 0, len(g.doors))
				for _, d := range g.doors {
					if d.Name != "" {
						labels = append(labels, fmt.Sprintf("%s(%s) %s", d.DoorID, d.Address, d.Name))
					} else {
						labels = append(labels, fmt.Sprintf("%s(%s)", d.DoorID, d.Address))
					}
				}
				rows = append(rows, tblx.Row{
					g.id,
					g.addr,
					g.name,
					g.ip,
					g.model,
					len(g.doors),
					strings.Join(labels, "; "),
				})
			}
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

func newDoorsShowCmd(opts *rootOpts) *cobra.Command {
	var (
		showUsers  bool
		activeOnly bool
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
					{"TermProto Address", d.Address},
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

			type matchedGroup struct {
				group control.AccessGroupInfo
				rule  control.AccessGroupDoorRule
				via   string
			}
			var matchedGroups []matchedGroup
			for _, g := range groups {
				if activeOnly && !g.Active {
					continue
				}
				for _, dr := range g.Doors {
					if ok, via := control.DoorMatchesRule(d, dr); ok {
						matchedGroups = append(matchedGroups, matchedGroup{group: g, rule: dr, via: via})
					}
				}
			}

			grpRows := make([]tblx.Row, 0, len(matchedGroups))
			for _, mg := range matchedGroups {
				g := mg.group
				dr := mg.rule
				stateTone := tblx.ToneMuted
				switch g.State {
				case control.AccessGroupStateActive:
					stateTone = tblx.ToneSuccess
				case control.AccessGroupStateDeleted:
					stateTone = tblx.ToneCritical
				}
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
					g.ID,
					g.Code,
					g.Name,
					tblx.Cell{Value: g.State, Text: g.State, Tone: stateTone},
					mg.via,
					badgesCell,
					fmt.Sprintf("%s-%s", dr.FromHHMM, dr.ToHHMM),
					dr.Days,
					dr.ValidFrom,
				}
				if !g.Active || dr.Days == "None" || g.UsersTotal == 0 {
					muteRow(row)
					if g.UsersTotal == 0 {
						row[5] = badgesCell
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
			if err := renderAndExport(cmd, grpTable, tableFlags{}); err != nil {
				return err
			}

			if !showUsers {
				return nil
			}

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
						groupLabel,
						m.Active,
					}
					if !m.Active || !g.Active {
						muteRow(row)
					}
					userRows = append(userRows, row)
				}
			}
			usersTable := tblx.Table{
				Title: fmt.Sprintf("Users in Assigned Groups (%d)", len(userRows)),
				Columns: []tblx.Column{
					tblx.LeftColumn("Badge"),
					tblx.LeftColumn("Company"),
					tblx.RightColumn("EmpNo"),
					tblx.LeftColumn("Name"),
					tblx.LeftColumn("First Name"),
					tblx.LeftColumn("Login"),
					tblx.LeftColumn("Email"),
					tblx.LeftColumn("Access Group"),
					tblx.LeftColumn("Active"),
				},
				Rows: userRows,
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout())
			return renderAndExport(cmd, usersTable, tableFlags{})
		},
	}
	cmd.Flags().BoolVar(&showUsers, "show-users", false, "Also display all users/badges belonging to the assigned access groups")
	cmd.Flags().BoolVar(&activeOnly, "active-only", false, "Only show active access groups and active badges")
	addTableFlags(cmd, &tf, "sekid-door-detail")
	return cmd
}
