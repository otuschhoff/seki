package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

func newGroupRuleCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "rule",
		Aliases: []string{"rules", "r"},
		Short:   "Manage and inspect door access rules for access groups",
	}
	parent.AddCommand(
		newGroupRuleListCmd(opts),
		newGroupRuleShowCmd(opts),
		newGroupRuleAddCmd(opts),
		newGroupRuleModifyCmd(opts),
		newGroupRuleDeleteCmd(opts),
		newGroupRuleReloadCmd(opts),
	)
	return parent
}

func resolveGroupIDForRule(ctx context.Context, opts *rootOpts, errOut io.Writer, query string) (int, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return 0, errors.New("group identifier is required")
	}
	if id, err := strconv.Atoi(q); err == nil && id > 0 {
		return id, nil
	}
	groups, _, err := queryState(opts, errOut, func(r stateReader) ([]control.AccessGroupInfo, error) {
		return r.ListGroups(ctx)
	})
	if err != nil {
		return 0, fmt.Errorf("group %q must be a numeric ID when SQL is unreachable: %w", q, err)
	}
	if matched, ok := control.FindAccessGroup(groups, q); ok {
		return matched.ID, nil
	}
	return 0, fmt.Errorf("access group %q not found", q)
}

func findAccessRuleConfigIndex(rules []config.AccessRuleConfig, query string) (int, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return -1, errors.New("rule identifier is required")
	}
	for i, r := range rules {
		if strings.EqualFold(r.EffectiveID(), q) || strings.EqualFold(r.ID, q) {
			return i, nil
		}
	}
	return -1, fmt.Errorf("config-managed access rule %q not found (SQL rules are read-only from TimeAccess)", q)
}

func ruleDoorID(dr control.AccessGroupDoorRule) string {
	if dr.Wildcard {
		return "*"
	}
	return dr.DoorID
}

func ruleMatchesDoorFilter(dr control.AccessGroupDoorRule, wantDoor string) bool {
	if wantDoor == "" {
		return true
	}
	return strings.EqualFold(ruleDoorID(dr), wantDoor) ||
		strings.EqualFold(dr.Address, wantDoor) ||
		strconv.Itoa(dr.TerminalIdx) == wantDoor ||
		strings.Contains(strings.ToLower(dr.DoorName), wantDoor)
}

func buildGroupRuleRows(groups []control.AccessGroupInfo, wantGroup, wantDoor, wantSource string, activeOnly bool) []tblx.Row {
	var rows []tblx.Row
	for _, g := range groups {
		if (wantGroup != "" && !control.MatchAccessGroup(g, wantGroup)) || (activeOnly && !g.Active) {
			continue
		}
		for _, dr := range g.Doors {
			if (activeOnly && (dr.Disabled || dr.Days == control.DayMaskNoneLabel)) ||
				(wantSource != "" && !strings.EqualFold(dr.Source, wantSource)) ||
				!ruleMatchesDoorFilter(dr, wantDoor) {
				continue
			}
			row := tblx.Row{
				dr.RuleID, g.ID, g.Name, ruleDoorID(dr), dr.Address, dr.DoorName,
				formatRuleController(dr), fmt.Sprintf("%s-%s", dr.FromHHMM, dr.ToHHMM),
				dr.Days, dr.ValidFrom, dr.Source,
			}
			if !g.Active || dr.Disabled || dr.Days == control.DayMaskNoneLabel {
				muteRow(row)
			}
			rows = append(rows, row)
		}
	}
	return rows
}

func newGroupRuleListCmd(opts *rootOpts) *cobra.Command {
	var (
		doorFilter   string
		sourceFilter string
		activeOnly   bool
		tf           tableFlags
	)
	cmd := &cobra.Command{
		Use:     "list [group-id|code|name]",
		Aliases: []string{"ls"},
		Short:   "List resolved door access rules for one group or across all groups",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			groups, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.AccessGroupInfo, error) {
				return r.ListGroups(cmd.Context())
			})
			if err != nil {
				return err
			}
			wantGroup := ""
			if len(args) == 1 {
				wantGroup = strings.TrimSpace(args[0])
			}
			rows := buildGroupRuleRows(groups, wantGroup, strings.ToLower(strings.TrimSpace(doorFilter)), strings.ToLower(strings.TrimSpace(sourceFilter)), activeOnly)
			title := fmt.Sprintf("Access Rules (%d)", len(rows))
			if wantGroup != "" {
				title = fmt.Sprintf("Access Rules for Group %q (%d)", wantGroup, len(rows))
			}
			model := tblx.Table{
				Title: title,
				Columns: []tblx.Column{
					tblx.LeftColumn("Rule ID"),
					tblx.RightColumn("Group ID"),
					tblx.LeftColumn("Group Name"),
					tblx.LeftColumn("Door ID"),
					tblx.LeftColumn("Addr"),
					tblx.LeftColumn("Door Name"),
					tblx.LeftColumn("Controller"),
					tblx.LeftColumn("Time Window"),
					tblx.LeftColumn("Days"),
					tblx.LeftColumn("Valid From"),
					tblx.LeftColumn("Source"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVar(&doorFilter, "door", "", "Filter by Door ID, TermProto address, TEINDEX, or door name")
	cmd.Flags().StringVar(&sourceFilter, "source", "", "Filter by rule source: sql or config")
	cmd.Flags().BoolVar(&activeOnly, "active-only", false, "Only show active, enabled rules")
	addTableFlags(cmd, &tf, "sekid-group-rules")
	return cmd
}

func findGroupRuleByArgs(groups []control.AccessGroupInfo, args []string) (control.AccessGroupInfo, control.AccessGroupDoorRule, error) {
	if len(args) == 1 {
		want := strings.TrimSpace(args[0])
		for _, g := range groups {
			for _, dr := range g.Doors {
				if strings.EqualFold(dr.RuleID, want) {
					return g, dr, nil
				}
			}
		}
		return control.AccessGroupInfo{}, control.AccessGroupDoorRule{}, fmt.Errorf("access rule %q not found", want)
	}
	wantGroup := strings.TrimSpace(args[0])
	wantTarget := strings.TrimSpace(args[1])
	for _, g := range groups {
		if !control.MatchAccessGroup(g, wantGroup) {
			continue
		}
		for _, dr := range g.Doors {
			if strings.EqualFold(dr.RuleID, wantTarget) ||
				strings.EqualFold(ruleDoorID(dr), wantTarget) ||
				strings.EqualFold(dr.Address, wantTarget) ||
				strconv.Itoa(dr.TerminalIdx) == wantTarget {
				return g, dr, nil
			}
		}
	}
	return control.AccessGroupInfo{}, control.AccessGroupDoorRule{}, fmt.Errorf("access rule matching group %q and target %q not found", wantGroup, wantTarget)
}

func newGroupRuleShowCmd(opts *rootOpts) *cobra.Command {
	const maxRuleShowArgs = 2
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "show <rule-id> | show <group-id> <door-id|rule-id>",
		Short: "Show full details for a single door access rule",
		Args:  cobra.RangeArgs(1, maxRuleShowArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			groups, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.AccessGroupInfo, error) {
				return r.ListGroups(cmd.Context())
			})
			if err != nil {
				return err
			}
			g, dr, err := findGroupRuleByArgs(groups, args)
			if err != nil {
				return err
			}
			model := tblx.Table{
				Title:   "Access Rule " + dr.RuleID,
				Columns: []tblx.Column{tblx.LeftColumn("Field"), tblx.LeftColumn("Value")},
				Rows: []tblx.Row{
					{"Rule ID", dr.RuleID},
					{"Source", dr.Source},
					{"Group ID (ZGLNR)", g.ID},
					{"Group Code (ZGBEZGR)", g.Code},
					{"Group Name", g.Name},
					{"Group State", g.State},
					{"Door ID", ruleDoorID(dr)},
					{labelTermProtoAddress, dr.Address},
					{"TimeAccess TEINDEX", dr.TerminalIdx},
					{"Door Name", dr.DoorName},
					{"Controller", formatRuleController(dr)},
					{"Wildcard (All Doors)", dr.Wildcard},
					{"Time Window", fmt.Sprintf("%s-%s", dr.FromHHMM, dr.ToHHMM)},
					{"Days", dr.Days},
					{"Day Mask (Mon..Sun)", dr.DayMask},
					{"Sub-Reader Mask (ZUL01..16)", dr.SubReader},
					{"Valid From", dr.ValidFrom},
					{labelDisabled, dr.Disabled},
				},
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-group-rule-detail")
	return cmd
}

func newGroupRuleAddCmd(opts *rootOpts) *cobra.Command {
	var (
		ruleID    string
		door      string
		fromHHMM  string
		toHHMM    string
		days      string
		validFrom string
		disabled  bool
		noReload  bool
	)
	cmd := &cobra.Command{
		Use:   "add <group-id|code|name>",
		Short: "Add a config-managed door access rule for a group and hot-reload sekid",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			groupID, err := resolveGroupIDForRule(cmd.Context(), opts, cmd.ErrOrStderr(), args[0])
			if err != nil {
				return err
			}
			dayMask, err := config.ParseDayMask(days)
			if err != nil {
				return fmt.Errorf("parse --days %q: %w", days, err)
			}
			vf := strings.TrimSpace(validFrom)
			if vf == "" {
				vf = time.Now().UTC().Format(config.DateLayoutISO)
			}
			rc := config.AccessRuleConfig{
				ID:        strings.TrimSpace(ruleID),
				GroupID:   groupID,
				Door:      strings.TrimSpace(door),
				FromHHMM:  strings.TrimSpace(fromHHMM),
				ToHHMM:    strings.TrimSpace(toHHMM),
				DayMask:   dayMask,
				ValidFrom: vf,
				Disabled:  disabled,
			}
			if rc.ID == "" {
				rc.ID = rc.EffectiveID()
			}
			cfg.AccessRules = append(cfg.AccessRules, rc)
			added := cfg.AccessRules[len(cfg.AccessRules)-1]
			return saveAndReloadConfig(cmd, opts, &cfg, cfgPath, noReload, (*control.Client).ReloadGroups,
				fmt.Sprintf("Added access rule %s (group %d -> door %s, %s-%s %s) to %s", added.EffectiveID(), added.GroupID, added.Door, added.FromHHMM, added.ToHHMM, control.FormatDayMask(added.DayMask), cfgPath))
		},
	}
	cmd.Flags().StringVar(&ruleID, "id", "", "Optional unique rule ID (auto-generated if omitted)")
	cmd.Flags().StringVar(&door, "door", "", "Target Door ID (e.g. 0103), TermProto address, TEINDEX, or '*' for all doors (required)")
	cmd.Flags().StringVar(&fromHHMM, "from", "00:00", "Start time in 24h HH:MM format")
	cmd.Flags().StringVar(&toHHMM, "to", "23:59", "End time in 24h HH:MM format")
	cmd.Flags().StringVar(&days, "days", "Mon-Sun", "Allowed days: Mon-Sun, Mon-Fri, Sat-Sun, Mon,Wed,Fri, None, or 7-bit mask")
	cmd.Flags().StringVar(&validFrom, "valid-from", "", "Valid-from date YYYY-MM-DD (default today UTC)")
	cmd.Flags().BoolVar(&disabled, "disabled", false, "Add rule in disabled state")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	_ = cmd.MarkFlagRequired("door")
	return cmd
}

type ruleModifyFlags struct {
	groupRef  string
	door      string
	fromHHMM  string
	toHHMM    string
	days      string
	validFrom string
	disabled  bool
	enable    bool
	disable   bool
	noReload  bool
}

func applyRuleModifyFlags(cmd *cobra.Command, opts *rootOpts, rc *config.AccessRuleConfig, f ruleModifyFlags) (bool, error) {
	fl := cmd.Flags()
	changed := false
	if fl.Changed("group") {
		gid, err := resolveGroupIDForRule(cmd.Context(), opts, cmd.ErrOrStderr(), f.groupRef)
		if err != nil {
			return false, err
		}
		rc.GroupID = gid
		changed = true
	}
	if fl.Changed("door") {
		rc.Door = strings.TrimSpace(f.door)
		changed = true
	}
	if fl.Changed("from") {
		rc.FromHHMM = strings.TrimSpace(f.fromHHMM)
		changed = true
	}
	if fl.Changed("to") {
		rc.ToHHMM = strings.TrimSpace(f.toHHMM)
		changed = true
	}
	if fl.Changed("days") {
		mask, err := config.ParseDayMask(f.days)
		if err != nil {
			return false, fmt.Errorf("parse --days %q: %w", f.days, err)
		}
		rc.DayMask = mask
		changed = true
	}
	if fl.Changed("valid-from") {
		rc.ValidFrom = strings.TrimSpace(f.validFrom)
		changed = true
	}
	if fl.Changed("disabled") {
		rc.Disabled = f.disabled
		changed = true
	}
	if f.enable {
		rc.Disabled = false
		changed = true
	}
	if f.disable {
		rc.Disabled = true
		changed = true
	}
	return changed, nil
}

func newGroupRuleModifyCmd(opts *rootOpts) *cobra.Command {
	var f ruleModifyFlags
	cmd := &cobra.Command{
		Use:     "modify <rule-id>",
		Aliases: []string{cmdMod, cmdEdit, cmdSet},
		Short:   "Modify a config-managed door access rule and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if f.enable && f.disable {
				return errors.New("cannot specify both --enable and --disable")
			}
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			idx, err := findAccessRuleConfigIndex(cfg.AccessRules, args[0])
			if err != nil {
				return err
			}
			rc := cfg.AccessRules[idx]
			changed, err := applyRuleModifyFlags(cmd, opts, &rc, f)
			if err != nil {
				return err
			}
			if !changed {
				return errors.New("no modification flags specified")
			}
			cfg.AccessRules[idx] = rc
			updated := cfg.AccessRules[idx]
			return saveAndReloadConfig(cmd, opts, &cfg, cfgPath, f.noReload, (*control.Client).ReloadGroups,
				fmt.Sprintf("Modified access rule %s (group %d -> door %s, %s-%s %s) in %s", updated.EffectiveID(), updated.GroupID, updated.Door, updated.FromHHMM, updated.ToHHMM, control.FormatDayMask(updated.DayMask), cfgPath))
		},
	}
	cmd.Flags().StringVar(&f.groupRef, "group", "", "New target group ID, code, or name")
	cmd.Flags().StringVar(&f.door, "door", "", "New target Door ID, address, TEINDEX, or '*'")
	cmd.Flags().StringVar(&f.fromHHMM, "from", "", "New start time (HH:MM)")
	cmd.Flags().StringVar(&f.toHHMM, "to", "", "New end time (HH:MM)")
	cmd.Flags().StringVar(&f.days, "days", "", "New allowed days (Mon-Sun, Mon-Fri, Mon,Wed,Fri, None, or 7-bit mask)")
	cmd.Flags().StringVar(&f.validFrom, "valid-from", "", "New valid-from date (YYYY-MM-DD)")
	cmd.Flags().BoolVar(&f.disabled, "disabled", false, "Set disabled state explicitly (true/false)")
	cmd.Flags().BoolVar(&f.enable, "enable", false, "Enable the rule (sets disabled=false)")
	cmd.Flags().BoolVar(&f.disable, "disable", false, "Disable the rule (sets disabled=true)")
	cmd.Flags().BoolVar(&f.noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newGroupRuleDeleteCmd(opts *rootOpts) *cobra.Command {
	var noReload bool
	cmd := &cobra.Command{
		Use:     "delete <rule-id>",
		Aliases: []string{"rm", cmdRemove},
		Short:   "Remove a config-managed door access rule and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			idx, err := findAccessRuleConfigIndex(cfg.AccessRules, args[0])
			if err != nil {
				return err
			}
			removed := cfg.AccessRules[idx]
			cfg.AccessRules = append(cfg.AccessRules[:idx], cfg.AccessRules[idx+1:]...)
			return saveAndReloadConfig(cmd, opts, &cfg, cfgPath, noReload, (*control.Client).ReloadGroups,
				fmt.Sprintf("Deleted access rule %s from %s", removed.EffectiveID(), cfgPath))
		},
	}
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newGroupRuleReloadCmd(opts *rootOpts) *cobra.Command {
	return newReloadCmd(
		opts,
		"Hot-reload config-managed access rules in running sekid from its config file",
		"group rule reload requires a running sekid (cannot be used with --offline)",
		func(ctx context.Context, cl *control.Client) (control.GroupReloadResponse, error) {
			return cl.ReloadGroups(ctx)
		},
		func(resp control.GroupReloadResponse) string {
			return fmt.Sprintf("Reloaded access rules: added=%d updated=%d removed=%d total=%d",
				resp.Added, resp.Updated, resp.Removed, resp.Total)
		},
	)
}
