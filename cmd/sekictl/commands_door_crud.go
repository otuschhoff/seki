package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

func findDoorConfigIndex(doors []config.DoorConfig, query string) (int, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return -1, errors.New("door identifier is required")
	}
	var matches []int
	for i, d := range doors {
		teindex := strconv.Itoa(d.GID*256 + d.DID)
		if strings.EqualFold(d.DoorID(), q) ||
			d.TermProtoAddress() == q ||
			teindex == q ||
			strings.EqualFold(d.Name, q) {
			matches = append(matches, i)
		}
	}
	if len(matches) == 0 {
		return -1, fmt.Errorf("door %q not found in config", q)
	}
	if len(matches) > 1 {
		return -1, fmt.Errorf("door %q matches %d entries; specify Door ID or TermProto address", q, len(matches))
	}
	return matches[0], nil
}

func maybeReloadLiveDoors(ctx context.Context, opts *rootOpts, noReload bool, stderr io.Writer) (*control.DoorReloadResponse, error) {
	if opts.offlineMode || noReload {
		return nil, nil
	}
	cl := opts.client()
	defer cl.Close()
	if _, pingErr := cl.Ping(ctx); pingErr != nil {
		_, _ = fmt.Fprintf(stderr, "Note: sekid is not reachable (%v); config saved to disk only.\n", pingErr)
		return nil, nil
	}
	resp, err := cl.ReloadDoors(ctx)
	if err != nil {
		return nil, fmt.Errorf("config saved, but live reload failed: %w", err)
	}
	return &resp, nil
}

func newDoorsAddCmd(opts *rootOpts) *cobra.Command {
	var (
		name       string
		controller string
		gid        int
		did        int
		doorType   string
		access     bool
		disabled   bool
		noReload   bool
	)
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add a door to the config file and hot-reload sekid",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			fl := cmd.Flags()
			ctrlRef := strings.TrimSpace(controller)
			if ctrlRef != "" {
				cIdx, findErr := findTerminalIndex(cfg.Terminals, ctrlRef)
				if findErr != nil {
					return fmt.Errorf("resolve --controller %q: %w", ctrlRef, findErr)
				}
				ctrl := &cfg.Terminals[cIdx]
				ctrlRef = ctrl.TerminalID()
				if !fl.Changed("gid") {
					gid = ctrl.GID
				}
				if gid == ctrl.GID && did != ctrl.DID {
					if ctrl.DeviceRangeStart == 0 && ctrl.DeviceRangeEnd == 0 {
						ctrl.DeviceRangeStart = did
						ctrl.DeviceRangeEnd = did
					} else {
						if did < ctrl.DeviceRangeStart {
							ctrl.DeviceRangeStart = did
						}
						if did > ctrl.DeviceRangeEnd {
							ctrl.DeviceRangeEnd = did
						}
					}
				}
			}
			accVal := access
			dc := config.DoorConfig{
				Name:          strings.TrimSpace(name),
				GID:           gid,
				DID:           did,
				Controller:    ctrlRef,
				Type:          strings.TrimSpace(doorType),
				AccessEnabled: &accVal,
				Disabled:      disabled,
			}
			cfg.Doors = append(cfg.Doors, dc)
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			addedDoor := cfg.Doors[len(cfg.Doors)-1]
			reloaded, err := maybeReloadLiveDoors(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added door %s (%s, addr %s) to %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					addedDoor.DoorID(), addedDoor.Name, addedDoor.TermProtoAddress(), cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added door %s (%s, addr %s) to %s.\n",
					addedDoor.DoorID(), addedDoor.Name, addedDoor.TermProtoAddress(), cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Door display name (required)")
	cmd.Flags().StringVar(&controller, "controller", "", "Parent controller terminal ID, address, name, or IP")
	cmd.Flags().IntVar(&gid, "gid", 0, "TermProto group ID (0..95; defaults to controller GID when --controller is set)")
	cmd.Flags().IntVar(&did, "did", 0, "TermProto device ID (0..95)")
	cmd.Flags().StringVar(&doorType, "type", "", "Optional door/reader type label")
	cmd.Flags().BoolVar(&access, "access", true, "Enable access control on this door")
	cmd.Flags().BoolVar(&disabled, "disabled", false, "Add door in disabled state")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

func newDoorsModifyCmd(opts *rootOpts) *cobra.Command {
	var (
		name       string
		controller string
		gid        int
		did        int
		doorType   string
		access     bool
		noAccess   bool
		disabled   bool
		enable     bool
		disable    bool
		noReload   bool
	)
	cmd := &cobra.Command{
		Use:     "modify <door-id|addr|teindex|name>",
		Aliases: []string{"mod", "edit", "set"},
		Short:   "Modify a door in the config file and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if enable && disable {
				return errors.New("cannot specify both --enable and --disable")
			}
			if access && noAccess {
				return errors.New("cannot specify both --access and --no-access")
			}
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			idx, err := findDoorConfigIndex(cfg.Doors, args[0])
			var dc config.DoorConfig
			isNewOverride := false
			if err == nil {
				dc = cfg.Doors[idx]
			} else {
				// Fallback: resolve an existing SQL or controller-derived door and create a config override entry.
				doors, _, qErr := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.DoorInfo, error) {
					return r.ListDoors(cmd.Context())
				})
				if qErr != nil {
					return err
				}
				var matched *control.DoorInfo
				for i := range doors {
					if control.MatchDoor(doors[i], args[0]) {
						matched = &doors[i]
						break
					}
				}
				if matched == nil {
					return fmt.Errorf("door %q not found", args[0])
				}
				dc = config.DoorConfig{
					Name:       matched.Name,
					GID:        matched.GID,
					DID:        matched.DID,
					Controller: matched.ControllerID,
					Type:       matched.Type,
					Disabled:   !matched.Active,
				}
				isNewOverride = true
			}

			fl := cmd.Flags()
			changed := false
			if fl.Changed("name") {
				dc.Name = strings.TrimSpace(name)
				changed = true
			}
			if fl.Changed("controller") {
				ctrlRef := strings.TrimSpace(controller)
				if ctrlRef != "" {
					cIdx, findErr := findTerminalIndex(cfg.Terminals, ctrlRef)
					if findErr != nil {
						return fmt.Errorf("resolve --controller %q: %w", ctrlRef, findErr)
					}
					ctrlRef = cfg.Terminals[cIdx].TerminalID()
				}
				dc.Controller = ctrlRef
				changed = true
			}
			if fl.Changed("gid") {
				dc.GID = gid
				changed = true
			}
			if fl.Changed("did") {
				dc.DID = did
				changed = true
			}
			if fl.Changed("type") {
				dc.Type = strings.TrimSpace(doorType)
				changed = true
			}
			if fl.Changed("access") {
				v := access
				dc.AccessEnabled = &v
				changed = true
			}
			if noAccess {
				v := false
				dc.AccessEnabled = &v
				changed = true
			}
			if fl.Changed("disabled") {
				dc.Disabled = disabled
				changed = true
			}
			if enable {
				dc.Disabled = false
				changed = true
			}
			if disable {
				dc.Disabled = true
				changed = true
			}
			if !changed {
				return errors.New("no modification flags specified")
			}

			if isNewOverride {
				cfg.Doors = append(cfg.Doors, dc)
				idx = len(cfg.Doors) - 1
			} else {
				cfg.Doors[idx] = dc
			}
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			updatedDoor := cfg.Doors[idx]
			reloaded, err := maybeReloadLiveDoors(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Modified door %s (%s, addr %s) in %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					updatedDoor.DoorID(), updatedDoor.Name, updatedDoor.TermProtoAddress(), cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Modified door %s (%s, addr %s) in %s.\n",
					updatedDoor.DoorID(), updatedDoor.Name, updatedDoor.TermProtoAddress(), cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "New door display name")
	cmd.Flags().StringVar(&controller, "controller", "", "New parent controller terminal ID, address, name, or IP")
	cmd.Flags().IntVar(&gid, "gid", 0, "New TermProto group ID (0..95)")
	cmd.Flags().IntVar(&did, "did", 0, "New TermProto device ID (0..95)")
	cmd.Flags().StringVar(&doorType, "type", "", "New door/reader type label")
	cmd.Flags().BoolVar(&access, "access", false, "Set access control enabled state (true/false)")
	cmd.Flags().BoolVar(&noAccess, "no-access", false, "Disable access control on this door")
	cmd.Flags().BoolVar(&disabled, "disabled", false, "Set disabled state explicitly (true/false)")
	cmd.Flags().BoolVar(&enable, "enable", false, "Enable the door (sets disabled=false)")
	cmd.Flags().BoolVar(&disable, "disable", false, "Disable the door (sets disabled=true)")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newDoorsDeleteCmd(opts *rootOpts) *cobra.Command {
	var noReload bool
	cmd := &cobra.Command{
		Use:     "delete <door-id|addr|teindex|name>",
		Aliases: []string{"rm", "remove"},
		Short:   "Remove a door from the config file and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			idx, err := findDoorConfigIndex(cfg.Doors, args[0])
			if err != nil {
				return err
			}
			removedDoor := cfg.Doors[idx]
			cfg.Doors = append(cfg.Doors[:idx], cfg.Doors[idx+1:]...)
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			reloaded, err := maybeReloadLiveDoors(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted door %s (%s, addr %s) from %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					removedDoor.DoorID(), removedDoor.Name, removedDoor.TermProtoAddress(), cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted door %s (%s, addr %s) from %s.\n",
					removedDoor.DoorID(), removedDoor.Name, removedDoor.TermProtoAddress(), cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newDoorsReloadCmd(opts *rootOpts) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "reload",
		Short: "Hot-reload door and terminal definitions in running sekid from its config file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.offlineMode {
				return errors.New("door reload requires a running sekid (cannot be used with --offline)")
			}
			cl := opts.client()
			defer cl.Close()
			resp, err := cl.ReloadDoors(cmd.Context())
			if err != nil {
				return err
			}
			if strings.EqualFold(strings.TrimSpace(output), "json") {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(resp)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Reloaded doors: added=%d updated=%d removed=%d total=%d\n",
				resp.Added, resp.Updated, resp.Removed, resp.Total)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: text or json")
	return cmd
}
