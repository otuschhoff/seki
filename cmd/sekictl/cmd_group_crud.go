package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

func findAccessGroupConfigIndex(groups []config.AccessGroupConfig, query string) (int, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return -1, errors.New("group identifier is required")
	}
	var matches []int
	for i, g := range groups {
		if strconv.Itoa(g.ID) == q ||
			(g.Code != "" && strings.EqualFold(g.Code, q)) ||
			(g.Name != "" && strings.EqualFold(g.Name, q)) {
			matches = append(matches, i)
		}
	}
	if len(matches) == 0 {
		return -1, fmt.Errorf("config-managed access group %q not found", q)
	}
	if len(matches) > 1 {
		return -1, fmt.Errorf("access group %q matches %d config entries; specify numeric group ID", q, len(matches))
	}
	return matches[0], nil
}

func resolveOrCreateGroupOverride(cmd *cobra.Command, opts *rootOpts, cfg *config.Config, query string) (idx int, gc config.AccessGroupConfig, isNew bool, err error) {
	if i, findErr := findAccessGroupConfigIndex(cfg.AccessGroups, query); findErr == nil {
		return i, cfg.AccessGroups[i], false, nil
	}
	groups, _, qErr := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.AccessGroupInfo, error) {
		return r.ListGroups(cmd.Context())
	})
	if qErr == nil {
		q := strings.TrimSpace(query)
		var matched *control.AccessGroupInfo
		for i := range groups {
			if strconv.Itoa(groups[i].ID) == q || strings.EqualFold(groups[i].Code, q) {
				matched = &groups[i]
				break
			}
		}
		if matched == nil {
			for i := range groups {
				if control.MatchAccessGroup(groups[i], q) {
					matched = &groups[i]
					break
				}
			}
		}
		if matched != nil {
			return -1, config.AccessGroupConfig{
				ID:   matched.ID,
				Code: matched.Code,
				Name: matched.Name,
			}, true, nil
		}
	}
	if id, pErr := strconv.Atoi(strings.TrimSpace(query)); pErr == nil && id > 0 {
		return -1, config.AccessGroupConfig{ID: id}, true, nil
	}
	return -1, config.AccessGroupConfig{}, false, fmt.Errorf("access group %q not found", query)
}

func newGroupsAddCmd(opts *rootOpts) *cobra.Command {
	var (
		id       int
		code     string
		name     string
		disabled bool
		noReload bool
	)
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add a config-managed access group and hot-reload sekid",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			groupID := id
			if groupID <= 0 {
				maxID := 0
				for _, g := range cfg.AccessGroups {
					if g.ID > maxID {
						maxID = g.ID
					}
				}
				if groups, _, qErr := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.AccessGroupInfo, error) {
					return r.ListGroups(cmd.Context())
				}); qErr == nil {
					for _, g := range groups {
						if g.ID > maxID {
							maxID = g.ID
						}
					}
				}
				groupID = maxID + 1
			}
			gc := config.AccessGroupConfig{
				ID:   groupID,
				Code: strings.TrimSpace(code),
				Name: strings.TrimSpace(name),
			}
			if gc.Code == "" {
				gc.Code = strconv.Itoa(groupID)
			}
			if disabled {
				v := true
				gc.Disabled = &v
			}
			cfg.AccessGroups = append(cfg.AccessGroups, gc)
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			added := cfg.AccessGroups[len(cfg.AccessGroups)-1]
			reloaded, err := maybeReloadLiveGroups(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added access group %d (%s, code %s) to %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					added.ID, added.Name, added.Code, cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added access group %d (%s, code %s) to %s.\n",
					added.ID, added.Name, added.Code, cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().IntVar(&id, "id", 0, "Numeric group ID (ZGLNR; auto-assigned next free ID if omitted)")
	cmd.Flags().StringVar(&code, "code", "", "TermProto access group code (ZGBEZGR; defaults to ID)")
	cmd.Flags().StringVar(&name, "name", "", "Human-readable access group name (required)")
	cmd.Flags().BoolVar(&disabled, "disabled", false, "Add group in disabled state")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newGroupsModifyCmd(opts *rootOpts) *cobra.Command {
	var (
		code     string
		name     string
		disabled bool
		enable   bool
		disable  bool
		noReload bool
	)
	cmd := &cobra.Command{
		Use:     "modify <id|code|name>",
		Aliases: []string{"mod", "edit", "set"},
		Short:   "Modify an access group (or create a config override for a SQL group) and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if enable && disable {
				return errors.New("cannot specify both --enable and --disable")
			}
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			idx, gc, isNew, err := resolveOrCreateGroupOverride(cmd, opts, &cfg, args[0])
			if err != nil {
				return err
			}
			fl := cmd.Flags()
			changed := false
			if fl.Changed("code") {
				gc.Code = strings.TrimSpace(code)
				changed = true
			}
			if fl.Changed("name") {
				gc.Name = strings.TrimSpace(name)
				changed = true
			}
			if fl.Changed("disabled") {
				v := disabled
				gc.Disabled = &v
				changed = true
			}
			if enable {
				v := false
				gc.Disabled = &v
				changed = true
			}
			if disable {
				v := true
				gc.Disabled = &v
				changed = true
			}
			if !changed {
				return errors.New("no modification flags specified")
			}
			if isNew {
				cfg.AccessGroups = append(cfg.AccessGroups, gc)
				idx = len(cfg.AccessGroups) - 1
			} else {
				cfg.AccessGroups[idx] = gc
			}
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			updated := cfg.AccessGroups[idx]
			reloaded, err := maybeReloadLiveGroups(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Modified access group %d (%s) in %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					updated.ID, updated.Name, cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Modified access group %d (%s) in %s.\n",
					updated.ID, updated.Name, cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&code, "code", "", "New TermProto access group code (ZGBEZGR)")
	cmd.Flags().StringVar(&name, "name", "", "New access group name")
	cmd.Flags().BoolVar(&disabled, "disabled", false, "Set disabled state explicitly (true/false)")
	cmd.Flags().BoolVar(&enable, "enable", false, "Enable the access group (sets disabled=false)")
	cmd.Flags().BoolVar(&disable, "disable", false, "Disable the access group (sets disabled=true)")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newGroupsSetDisabledCmd(opts *rootOpts, disableVal bool) *cobra.Command {
	var noReload bool
	use := "enable <id|code|name>"
	short := "Enable an access group in the config file and hot-reload sekid"
	verb := "Enabled"
	if disableVal {
		use = "disable <id|code|name>"
		short = "Disable an access group in the config file and hot-reload sekid"
		verb = "Disabled"
	}
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			idx, gc, isNew, err := resolveOrCreateGroupOverride(cmd, opts, &cfg, args[0])
			if err != nil {
				return err
			}
			v := disableVal
			gc.Disabled = &v
			if isNew {
				cfg.AccessGroups = append(cfg.AccessGroups, gc)
				idx = len(cfg.AccessGroups) - 1
			} else {
				cfg.AccessGroups[idx] = gc
			}
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			updated := cfg.AccessGroups[idx]
			reloaded, err := maybeReloadLiveGroups(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s access group %d (%s) in %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					verb, updated.ID, updated.Name, cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s access group %d (%s) in %s.\n",
					verb, updated.ID, updated.Name, cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newGroupsDeleteCmd(opts *rootOpts) *cobra.Command {
	var (
		withRules bool
		noReload  bool
	)
	cmd := &cobra.Command{
		Use:     "delete <id|code|name>",
		Aliases: []string{"rm", "remove"},
		Short:   "Remove a config-managed access group (or SQL override) and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			idx, err := findAccessGroupConfigIndex(cfg.AccessGroups, args[0])
			if err != nil {
				return err
			}
			removed := cfg.AccessGroups[idx]
			cfg.AccessGroups = append(cfg.AccessGroups[:idx], cfg.AccessGroups[idx+1:]...)
			removedRules := 0
			if withRules {
				kept := cfg.AccessRules[:0]
				for _, r := range cfg.AccessRules {
					if r.GroupID == removed.ID {
						removedRules++
						continue
					}
					kept = append(kept, r)
				}
				cfg.AccessRules = kept
			}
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
			extra := ""
			if removedRules > 0 {
				extra = fmt.Sprintf(" (also removed %d config rule(s))", removedRules)
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted access group %d (%s)%s from %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					removed.ID, removed.Name, extra, cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted access group %d (%s)%s from %s.\n",
					removed.ID, removed.Name, extra, cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&withRules, "with-rules", false, "Also delete any config-managed access_rules belonging to this group")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newGroupsReloadCmd(opts *rootOpts) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "reload",
		Short: "Hot-reload config-managed access groups and rules in running sekid from its config file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.offlineMode {
				return errors.New("group reload requires a running sekid (cannot be used with --offline)")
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
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Reloaded access groups/rules: added=%d updated=%d removed=%d total=%d\n",
				resp.Added, resp.Updated, resp.Removed, resp.Total)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: text or json")
	return cmd
}
