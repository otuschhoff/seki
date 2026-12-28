package main

import (
	"context"
	"errors"
	"fmt"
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
		teindex := strconv.Itoa(d.GID*config.TEIndexStride + d.DID)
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

func resolveDoorParentController(terminals []config.TerminalConfig, ctrlRef string, gid *int, did int, gidChanged bool) (string, error) {
	if ctrlRef == "" {
		return "", nil
	}
	cIdx, err := findTerminalIndex(terminals, ctrlRef)
	if err != nil {
		return "", fmt.Errorf("resolve --controller %q: %w", ctrlRef, err)
	}
	ctrl := &terminals[cIdx]
	if !gidChanged {
		*gid = ctrl.GID
	}
	if *gid == ctrl.GID && did != ctrl.DID {
		if ctrl.DeviceRangeStart == 0 && ctrl.DeviceRangeEnd == 0 {
			ctrl.DeviceRangeStart = did
			ctrl.DeviceRangeEnd = did
		} else {
			ctrl.DeviceRangeStart = min(ctrl.DeviceRangeStart, did)
			ctrl.DeviceRangeEnd = max(ctrl.DeviceRangeEnd, did)
		}
	}
	return ctrl.TerminalID(), nil
}

func resolveOrCreateDoorOverride(cmd *cobra.Command, opts *rootOpts, cfg *config.Config, query string) (int, config.DoorConfig, bool, error) {
	idx, findErr := findDoorConfigIndex(cfg.Doors, query)
	if findErr == nil {
		return idx, cfg.Doors[idx], false, nil
	}
	// Fallback: resolve an existing SQL or controller-derived door and create a config override entry.
	doors, _, qErr := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.DoorInfo, error) {
		return r.ListDoors(cmd.Context())
	})
	if qErr != nil {
		return -1, config.DoorConfig{}, false, findErr
	}
	for i := range doors {
		if control.MatchDoor(doors[i], query) {
			m := doors[i]
			return -1, config.DoorConfig{
				Name:       m.Name,
				GID:        m.GID,
				DID:        m.DID,
				Controller: m.ControllerID,
				Type:       m.Type,
				Disabled:   !m.Active,
			}, true, nil
		}
	}
	return -1, config.DoorConfig{}, false, fmt.Errorf("door %q not found", query)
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
		Use:   cmdAdd,
		Short: "Add a door to the config file and hot-reload sekid",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			ctrlRef, err := resolveDoorParentController(cfg.Terminals, strings.TrimSpace(controller), &gid, did, cmd.Flags().Changed("gid"))
			if err != nil {
				return err
			}
			accVal := access
			cfg.Doors = append(cfg.Doors, config.DoorConfig{
				Name:          strings.TrimSpace(name),
				GID:           gid,
				DID:           did,
				Controller:    ctrlRef,
				Type:          strings.TrimSpace(doorType),
				AccessEnabled: &accVal,
				Disabled:      disabled,
			})
			added := cfg.Doors[len(cfg.Doors)-1]
			return saveAndReloadConfig(cmd, opts, &cfg, cfgPath, noReload, (*control.Client).ReloadDoors,
				fmt.Sprintf("Added door %s (%s, addr %s) to %s", added.DoorID(), added.Name, added.TermProtoAddress(), cfgPath))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Door display name (required)")
	cmd.Flags().StringVar(&controller, "controller", "", "Parent controller terminal ID, address, name, or IP")
	cmd.Flags().IntVar(&gid, "gid", 0, "TermProto group ID (0..63; defaults to controller GID when --controller is set)")
	cmd.Flags().IntVar(&did, "did", 0, "TermProto device ID (0..63)")
	cmd.Flags().StringVar(&doorType, "type", "", "Optional door/reader type label")
	cmd.Flags().BoolVar(&access, "access", true, "Enable access control on this door")
	cmd.Flags().BoolVar(&disabled, "disabled", false, "Add door in disabled state")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	_ = cmd.MarkFlagRequired("name")
	return cmd
}

type doorModifyFlags struct {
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
}

func applyDoorModifyFlags(cmd *cobra.Command, dc *config.DoorConfig, terminals []config.TerminalConfig, f doorModifyFlags) (bool, error) {
	fl := cmd.Flags()
	changed := false
	if fl.Changed("name") {
		dc.Name = strings.TrimSpace(f.name)
		changed = true
	}
	if fl.Changed("controller") {
		ctrlRef := strings.TrimSpace(f.controller)
		if ctrlRef != "" {
			cIdx, err := findTerminalIndex(terminals, ctrlRef)
			if err != nil {
				return false, fmt.Errorf("resolve --controller %q: %w", ctrlRef, err)
			}
			ctrlRef = terminals[cIdx].TerminalID()
		}
		dc.Controller = ctrlRef
		changed = true
	}
	if fl.Changed("gid") {
		dc.GID = f.gid
		changed = true
	}
	if fl.Changed("did") {
		dc.DID = f.did
		changed = true
	}
	if fl.Changed("type") {
		dc.Type = strings.TrimSpace(f.doorType)
		changed = true
	}
	if fl.Changed("access") {
		v := f.access
		dc.AccessEnabled = &v
		changed = true
	}
	if f.noAccess {
		v := false
		dc.AccessEnabled = &v
		changed = true
	}
	if fl.Changed("disabled") {
		dc.Disabled = f.disabled
		changed = true
	}
	if f.enable {
		dc.Disabled = false
		changed = true
	}
	if f.disable {
		dc.Disabled = true
		changed = true
	}
	return changed, nil
}

func newDoorsModifyCmd(opts *rootOpts) *cobra.Command {
	var f doorModifyFlags
	cmd := &cobra.Command{
		Use:     "modify <door-id|addr|teindex|name>",
		Aliases: []string{cmdMod, cmdEdit, cmdSet},
		Short:   "Modify a door in the config file and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if f.enable && f.disable {
				return errors.New("cannot specify both --enable and --disable")
			}
			if f.access && f.noAccess {
				return errors.New("cannot specify both --access and --no-access")
			}
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			idx, dc, isNew, err := resolveOrCreateDoorOverride(cmd, opts, &cfg, args[0])
			if err != nil {
				return err
			}
			changed, err := applyDoorModifyFlags(cmd, &dc, cfg.Terminals, f)
			if err != nil {
				return err
			}
			if !changed {
				return errors.New("no modification flags specified")
			}
			if isNew {
				cfg.Doors = append(cfg.Doors, dc)
				idx = len(cfg.Doors) - 1
			} else {
				cfg.Doors[idx] = dc
			}
			updated := cfg.Doors[idx]
			return saveAndReloadConfig(cmd, opts, &cfg, cfgPath, f.noReload, (*control.Client).ReloadDoors,
				fmt.Sprintf("Modified door %s (%s, addr %s) in %s", updated.DoorID(), updated.Name, updated.TermProtoAddress(), cfgPath))
		},
	}
	cmd.Flags().StringVar(&f.name, "name", "", "New door display name")
	cmd.Flags().StringVar(&f.controller, "controller", "", "New parent controller terminal ID, address, name, or IP")
	cmd.Flags().IntVar(&f.gid, "gid", 0, "New TermProto group ID (0..63)")
	cmd.Flags().IntVar(&f.did, "did", 0, "New TermProto device ID (0..63)")
	cmd.Flags().StringVar(&f.doorType, "type", "", "New door/reader type label")
	cmd.Flags().BoolVar(&f.access, "access", false, "Set access control enabled state (true/false)")
	cmd.Flags().BoolVar(&f.noAccess, "no-access", false, "Disable access control on this door")
	cmd.Flags().BoolVar(&f.disabled, "disabled", false, "Set disabled state explicitly (true/false)")
	cmd.Flags().BoolVar(&f.enable, "enable", false, "Enable the door (sets disabled=false)")
	cmd.Flags().BoolVar(&f.disable, "disable", false, "Disable the door (sets disabled=true)")
	cmd.Flags().BoolVar(&f.noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newDoorsDeleteCmd(opts *rootOpts) *cobra.Command {
	var noReload bool
	cmd := &cobra.Command{
		Use:     "delete <door-id|addr|teindex|name>",
		Aliases: []string{"rm", cmdRemove},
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
			removed := cfg.Doors[idx]
			cfg.Doors = append(cfg.Doors[:idx], cfg.Doors[idx+1:]...)
			return saveAndReloadConfig(cmd, opts, &cfg, cfgPath, noReload, (*control.Client).ReloadDoors,
				fmt.Sprintf("Deleted door %s (%s, addr %s) from %s", removed.DoorID(), removed.Name, removed.TermProtoAddress(), cfgPath))
		},
	}
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newDoorsReloadCmd(opts *rootOpts) *cobra.Command {
	return newReloadCmd(
		opts,
		"Hot-reload door and terminal definitions in running sekid from its config file",
		"door reload requires a running sekid (cannot be used with --offline)",
		func(ctx context.Context, cl *control.Client) (control.DoorReloadResponse, error) {
			return cl.ReloadDoors(ctx)
		},
		func(resp control.DoorReloadResponse) string {
			return fmt.Sprintf("Reloaded doors: added=%d updated=%d removed=%d total=%d",
				resp.Added, resp.Updated, resp.Removed, resp.Total)
		},
	)
}
