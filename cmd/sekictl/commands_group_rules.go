package main

import (
	"context"
	"encoding/json"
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
	for _, g := range groups {
		if strings.EqualFold(g.Code, q) || strings.EqualFold(g.Name, q) {
			return g.ID, nil
		}
	}
	for _, g := range groups {
		if control.MatchAccessGroup(g, q) {
			return g.ID, nil
		}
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

func maybeReloadLiveGroups(ctx context.Context, opts *rootOpts, noReload bool, stderr io.Writer) (*control.GroupReloadResponse, error) {
	if opts.offlineMode || noReload {
		return nil, nil
	}
	cl := opts.client()
	defer cl.Close()
	if _, pingErr := cl.Ping(ctx); pingErr != nil {
		_, _ = fmt.Fprintf(stderr, "Note: sekid is not reachable (%v); config saved to disk only.\n", pingErr)
		return nil, nil
	}
	resp, err := cl.ReloadGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("config saved, but live reload failed: %w", err)
	}
	return &resp, nil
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
			wantDoor := strings.ToLower(strings.TrimSpace(doorFilter))
			wantSource := strings.ToLower(strings.TrimSpace(sourceFilter))

			var rows []tblx.Row
			for _, g := range groups {
				if wantGroup != "" && !control.MatchAccessGroup(g, wantGroup) {
					continue
				}
				if activeOnly && !g.Active {
					continue
				}
				for _, dr := range g.Doors {
					if activeOnly && (dr.Disabled || dr.Days == "None") {
						continue
					}
					if wantSource != "" && !strings.EqualFold(dr.Source, wantSource) {
						continue
					}
					doorID := dr.DoorID
					if dr.Wildcard {
						doorID = "*"
					}
					if wantDoor != "" &&
						!strings.EqualFold(doorID, wantDoor) &&
						!strings.EqualFold(dr.Address, wantDoor) &&
						strconv.Itoa(dr.TerminalIdx) != wantDoor &&
						!strings.Contains(strings.ToLower(dr.DoorName), wantDoor) {
						continue
					}
					ctrl := dr.ControllerID
					if dr.ControllerName != "" {
						if ctrl != "" {
							ctrl = fmt.Sprintf("%s (%s)", ctrl, dr.ControllerName)
						} else {
							ctrl = dr.ControllerName
						}
					}
					row := tblx.Row{
						dr.RuleID,
						g.ID,
						g.Name,
						doorID,
						dr.Address,
						dr.DoorName,
						ctrl,
						fmt.Sprintf("%s-%s", dr.FromHHMM, dr.ToHHMM),
						dr.Days,
						dr.ValidFrom,
						dr.Source,
					}
					if !g.Active || dr.Disabled || dr.Days == "None" {
						muteRow(row)
					}
					rows = append(rows, row)
				}
			}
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

func newGroupRuleShowCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "show <rule-id> | show <group-id> <door-id|rule-id>",
		Short: "Show full details for a single door access rule",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			groups, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.AccessGroupInfo, error) {
				return r.ListGroups(cmd.Context())
			})
			if err != nil {
				return err
			}
			var (
				matchedGroup *control.AccessGroupInfo
				matchedRule  *control.AccessGroupDoorRule
			)
			if len(args) == 1 {
				want := strings.TrimSpace(args[0])
				for gi := range groups {
					for ri := range groups[gi].Doors {
						if strings.EqualFold(groups[gi].Doors[ri].RuleID, want) {
							matchedGroup = &groups[gi]
							matchedRule = &groups[gi].Doors[ri]
							break
						}
					}
					if matchedRule != nil {
						break
					}
				}
				if matchedRule == nil {
					return fmt.Errorf("access rule %q not found", want)
				}
			} else {
				wantGroup := strings.TrimSpace(args[0])
				wantTarget := strings.TrimSpace(args[1])
				for gi := range groups {
					if !control.MatchAccessGroup(groups[gi], wantGroup) {
						continue
					}
					for ri := range groups[gi].Doors {
						dr := &groups[gi].Doors[ri]
						doorID := dr.DoorID
						if dr.Wildcard {
							doorID = "*"
						}
						if strings.EqualFold(dr.RuleID, wantTarget) ||
							strings.EqualFold(doorID, wantTarget) ||
							strings.EqualFold(dr.Address, wantTarget) ||
							strconv.Itoa(dr.TerminalIdx) == wantTarget {
							matchedGroup = &groups[gi]
							matchedRule = dr
							break
						}
					}
					if matchedRule != nil {
						break
					}
				}
				if matchedRule == nil {
					return fmt.Errorf("access rule matching group %q and target %q not found", wantGroup, wantTarget)
				}
			}

			g := *matchedGroup
			dr := *matchedRule
			doorID := dr.DoorID
			if dr.Wildcard {
				doorID = "*"
			}
			ctrl := dr.ControllerID
			if dr.ControllerName != "" {
				if ctrl != "" {
					ctrl = fmt.Sprintf("%s (%s)", ctrl, dr.ControllerName)
				} else {
					ctrl = dr.ControllerName
				}
			}
			model := tblx.Table{
				Title:   fmt.Sprintf("Access Rule %s", dr.RuleID),
				Columns: []tblx.Column{tblx.LeftColumn("Field"), tblx.LeftColumn("Value")},
				Rows: []tblx.Row{
					{"Rule ID", dr.RuleID},
					{"Source", dr.Source},
					{"Group ID (ZGLNR)", g.ID},
					{"Group Code (ZGBEZGR)", g.Code},
					{"Group Name", g.Name},
					{"Group State", g.State},
					{"Door ID", doorID},
					{"TermProto Address", dr.Address},
					{"TimeAccess TEINDEX", dr.TerminalIdx},
					{"Door Name", dr.DoorName},
					{"Controller", ctrl},
					{"Wildcard (All Doors)", dr.Wildcard},
					{"Time Window", fmt.Sprintf("%s-%s", dr.FromHHMM, dr.ToHHMM)},
					{"Days", dr.Days},
					{"Day Mask (Mon..Sun)", dr.DayMask},
					{"Sub-Reader Mask (ZUL01..16)", dr.SubReader},
					{"Valid From", dr.ValidFrom},
					{"Disabled", dr.Disabled},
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
				return err
			}
			vf := strings.TrimSpace(validFrom)
			if vf == "" {
				vf = time.Now().UTC().Format("2006-01-02")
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
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			added := cfg.AccessRules[len(cfg.AccessRules)-1]
			reloaded, err := maybeReloadLiveGroups(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added access rule %s (group %d -> door %s, %s-%s %s) to %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					added.EffectiveID(), added.GroupID, added.Door, added.FromHHMM, added.ToHHMM, control.FormatDayMask(added.DayMask), cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added access rule %s (group %d -> door %s, %s-%s %s) to %s.\n",
					added.EffectiveID(), added.GroupID, added.Door, added.FromHHMM, added.ToHHMM, control.FormatDayMask(added.DayMask), cfgPath)
			}
			return nil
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

func newGroupRuleModifyCmd(opts *rootOpts) *cobra.Command {
	var (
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
	)
	cmd := &cobra.Command{
		Use:     "modify <rule-id>",
		Aliases: []string{"mod", "edit", "set"},
		Short:   "Modify a config-managed door access rule and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if enable && disable {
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
			fl := cmd.Flags()
			changed := false
			if fl.Changed("group") {
				gid, gErr := resolveGroupIDForRule(cmd.Context(), opts, cmd.ErrOrStderr(), groupRef)
				if gErr != nil {
					return gErr
				}
				rc.GroupID = gid
				changed = true
			}
			if fl.Changed("door") {
				rc.Door = strings.TrimSpace(door)
				changed = true
			}
			if fl.Changed("from") {
				rc.FromHHMM = strings.TrimSpace(fromHHMM)
				changed = true
			}
			if fl.Changed("to") {
				rc.ToHHMM = strings.TrimSpace(toHHMM)
				changed = true
			}
			if fl.Changed("days") {
				mask, mErr := config.ParseDayMask(days)
				if mErr != nil {
					return mErr
				}
				rc.DayMask = mask
				changed = true
			}
			if fl.Changed("valid-from") {
				rc.ValidFrom = strings.TrimSpace(validFrom)
				changed = true
			}
			if fl.Changed("disabled") {
				rc.Disabled = disabled
				changed = true
			}
			if enable {
				rc.Disabled = false
				changed = true
			}
			if disable {
				rc.Disabled = true
				changed = true
			}
			if !changed {
				return errors.New("no modification flags specified")
			}

			cfg.AccessRules[idx] = rc
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			updated := cfg.AccessRules[idx]
			reloaded, err := maybeReloadLiveGroups(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Modified access rule %s (group %d -> door %s, %s-%s %s) in %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					updated.EffectiveID(), updated.GroupID, updated.Door, updated.FromHHMM, updated.ToHHMM, control.FormatDayMask(updated.DayMask), cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Modified access rule %s (group %d -> door %s, %s-%s %s) in %s.\n",
					updated.EffectiveID(), updated.GroupID, updated.Door, updated.FromHHMM, updated.ToHHMM, control.FormatDayMask(updated.DayMask), cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&groupRef, "group", "", "New target group ID, code, or name")
	cmd.Flags().StringVar(&door, "door", "", "New target Door ID, address, TEINDEX, or '*'")
	cmd.Flags().StringVar(&fromHHMM, "from", "", "New start time (HH:MM)")
	cmd.Flags().StringVar(&toHHMM, "to", "", "New end time (HH:MM)")
	cmd.Flags().StringVar(&days, "days", "", "New allowed days (Mon-Sun, Mon-Fri, Mon,Wed,Fri, None, or 7-bit mask)")
	cmd.Flags().StringVar(&validFrom, "valid-from", "", "New valid-from date (YYYY-MM-DD)")
	cmd.Flags().BoolVar(&disabled, "disabled", false, "Set disabled state explicitly (true/false)")
	cmd.Flags().BoolVar(&enable, "enable", false, "Enable the rule (sets disabled=false)")
	cmd.Flags().BoolVar(&disable, "disable", false, "Disable the rule (sets disabled=true)")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newGroupRuleDeleteCmd(opts *rootOpts) *cobra.Command {
	var noReload bool
	cmd := &cobra.Command{
		Use:     "delete <rule-id>",
		Aliases: []string{"rm", "remove"},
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
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			reloaded, err := maybeReloadLiveGroups(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted access rule %s from %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					removed.EffectiveID(), cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted access rule %s from %s.\n",
					removed.EffectiveID(), cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newGroupRuleReloadCmd(opts *rootOpts) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "reload",
		Short: "Hot-reload config-managed access rules in running sekid from its config file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.offlineMode {
				return errors.New("group rule reload requires a running sekid (cannot be used with --offline)")
			}
			cl := opts.client()
			defer cl.Close()
			resp, err := cl.ReloadGroups(cmd.Context())
			if err != nil {
				return err
			}
			if strings.EqualFold(strings.TrimSpace(output), "json") {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(resp)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Reloaded access rules: added=%d updated=%d removed=%d total=%d\n",
				resp.Added, resp.Updated, resp.Removed, resp.Total)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: text or json")
	return cmd
}
