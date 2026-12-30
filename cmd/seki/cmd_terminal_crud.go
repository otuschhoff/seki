package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

func findTerminalIndex(terminals []config.TerminalConfig, query string) (int, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return -1, errors.New("terminal identifier is required")
	}
	var matches []int
	for i, t := range terminals {
		if t.TerminalID() == q ||
			t.TerminalAddress() == q ||
			t.IP == q ||
			strings.EqualFold(t.Name, q) {
			matches = append(matches, i)
		}
	}
	if len(matches) == 0 {
		return -1, fmt.Errorf("terminal %q not found in config", q)
	}
	if len(matches) > 1 {
		return -1, fmt.Errorf("terminal %q matches %d entries; specify ID, address, or IP", q, len(matches))
	}
	return matches[0], nil
}

func parseDSTExtendedFlag(v string) (bool, bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "auto":
		return false, false, nil
	case "true", "1", "yes":
		return true, true, nil
	case "false", "0", "no":
		return false, true, nil
	default:
		return false, false, fmt.Errorf("invalid --dst-extended %q (want auto, true, or false)", v)
	}
}

func dstExtendedPtr(val, isSet bool) *bool {
	if !isSet {
		return nil
	}
	b := val
	return &b
}

type terminalEditFlags struct {
	name          string
	ip            string
	port          int
	gid           int
	did           int
	rangeStart    int
	rangeEnd      int
	model         string
	programNumber string
	dstExtended   string
	color         string
	bps           int
	mode          int
	ifaceType     int
	flags         int
	encoding      string
	disabled      bool
	enable        bool
	disable       bool
	noReload      bool
}

func newTerminalsAddCmd(opts *rootOpts) *cobra.Command {
	var f terminalEditFlags
	cmd := &cobra.Command{
		Use:   cmdAdd,
		Short: "Add a terminal to the config file and hot-reload sekid",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			dstVal, dstSet, err := parseDSTExtendedFlag(f.dstExtended)
			if err != nil {
				return err
			}
			fl := cmd.Flags()
			rangeStart, rangeEnd := f.rangeStart, f.rangeEnd
			if !fl.Changed("range-start") && !fl.Changed("range-end") {
				rangeStart, rangeEnd = f.did, f.did
			} else if fl.Changed("range-start") && !fl.Changed("range-end") {
				rangeEnd = rangeStart
			}
			cfg.Terminals = append(cfg.Terminals, config.TerminalConfig{
				Name:             strings.TrimSpace(f.name),
				IP:               strings.TrimSpace(f.ip),
				Port:             f.port,
				GID:              f.gid,
				DID:              f.did,
				DeviceRangeStart: rangeStart,
				DeviceRangeEnd:   rangeEnd,
				Model:            strings.TrimSpace(f.model),
				ProgramNumber:    strings.TrimSpace(f.programNumber),
				DSTExtended:      dstExtendedPtr(dstVal, dstSet),
				Color:            strings.TrimSpace(f.color),
				BPS:              f.bps,
				Mode:             f.mode,
				Type:             f.ifaceType,
				Flags:            f.flags,
				Encoding:         charset.Encoding(strings.TrimSpace(f.encoding)),
				Disabled:         f.disabled,
			})
			added := cfg.Terminals[len(cfg.Terminals)-1]
			return saveAndReloadConfig(cmd, opts, &cfg, cfgPath, f.noReload, (*control.Client).ReloadTerminals,
				fmt.Sprintf("Added terminal %s (%s, %s, addr %s) to %s", added.TerminalID(), added.Name, added.IP, added.TerminalAddress(), cfgPath))
		},
	}
	cmd.Flags().StringVar(&f.name, "name", "", "Terminal display name (required)")
	cmd.Flags().StringVar(&f.ip, "ip", "", "Terminal IPv4 address (required)")
	cmd.Flags().IntVar(&f.port, "port", config.DefaultUDPPort, "Terminal UDP port")
	cmd.Flags().IntVar(&f.gid, "gid", 0, "TermProto group ID (0..63)")
	cmd.Flags().IntVar(&f.did, "did", 0, "TermProto device ID (0..63)")
	cmd.Flags().IntVar(&f.rangeStart, "range-start", 0, "RS-485 sub-device range start DID")
	cmd.Flags().IntVar(&f.rangeEnd, "range-end", 0, "RS-485 sub-device range end DID")
	cmd.Flags().StringVar(&f.model, "model", "", "Terminal model (e.g. 'AccessCtrl-9290', 'TimeTerm-9300')")
	cmd.Flags().StringVar(&f.programNumber, "program-number", "", "Terminal program number (e.g. '660-00-X-001')")
	cmd.Flags().StringVar(&f.dstExtended, "dst-extended", "auto", "Extended DST format: auto, true, or false")
	cmd.Flags().StringVar(&f.color, "color", "", "Optional UI hex colour (#RRGGBB)")
	cmd.Flags().IntVar(&f.bps, "bps", 0, "RS-485 baud rate (default 9600)")
	cmd.Flags().IntVar(&f.mode, "mode", 0, "ConfigData mode bitmask (default 123 / 0x7B for 7E1)")
	cmd.Flags().IntVar(&f.ifaceType, "type", 0, "ConfigData interface type (0=RS232, 1=RS485-4W, 3=RS485-2W)")
	cmd.Flags().IntVar(&f.flags, "flags", 0, "ConfigData flags bitmask")
	cmd.Flags().StringVar(&f.encoding, "encoding", "", "Terminal charset encoding (default ISO-8859-1)")
	cmd.Flags().BoolVar(&f.disabled, "disabled", false, "Add terminal in disabled state")
	cmd.Flags().BoolVar(&f.noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	_ = cmd.MarkFlagRequired("name")
	_ = cmd.MarkFlagRequired("ip")
	return cmd
}

func applyTerminalStringAndIntFlags(cmd *cobra.Command, tc *config.TerminalConfig, f terminalEditFlags) bool {
	fl := cmd.Flags()
	changed := false
	setStr := func(flagName string, dst *string, val string) {
		if fl.Changed(flagName) {
			*dst = strings.TrimSpace(val)
			changed = true
		}
	}
	setInt := func(flagName string, dst *int, val int) {
		if fl.Changed(flagName) {
			*dst = val
			changed = true
		}
	}
	setStr("name", &tc.Name, f.name)
	setStr("ip", &tc.IP, f.ip)
	setStr("model", &tc.Model, f.model)
	setStr("program-number", &tc.ProgramNumber, f.programNumber)
	setStr("color", &tc.Color, f.color)
	setInt("port", &tc.Port, f.port)
	setInt("gid", &tc.GID, f.gid)
	setInt("did", &tc.DID, f.did)
	setInt("range-start", &tc.DeviceRangeStart, f.rangeStart)
	setInt("range-end", &tc.DeviceRangeEnd, f.rangeEnd)
	setInt("bps", &tc.BPS, f.bps)
	setInt("mode", &tc.Mode, f.mode)
	setInt("type", &tc.Type, f.ifaceType)
	setInt("flags", &tc.Flags, f.flags)
	return changed
}

func applyTerminalModifyFlags(cmd *cobra.Command, tc *config.TerminalConfig, f terminalEditFlags) (bool, error) {
	changed := applyTerminalStringAndIntFlags(cmd, tc, f)
	fl := cmd.Flags()
	if fl.Changed("dst-extended") {
		dstVal, dstSet, err := parseDSTExtendedFlag(f.dstExtended)
		if err != nil {
			return false, err
		}
		tc.DSTExtended = dstExtendedPtr(dstVal, dstSet)
		changed = true
	}
	if fl.Changed("encoding") {
		tc.Encoding = charset.Encoding(strings.TrimSpace(f.encoding))
		changed = true
	}
	if fl.Changed("disabled") {
		tc.Disabled = f.disabled
		changed = true
	}
	if f.enable {
		tc.Disabled = false
		changed = true
	}
	if f.disable {
		tc.Disabled = true
		changed = true
	}
	return changed, nil
}

func newTerminalsModifyCmd(opts *rootOpts) *cobra.Command {
	var f terminalEditFlags
	cmd := &cobra.Command{
		Use:     "modify <id|name|addr|ip>",
		Aliases: []string{cmdMod, cmdEdit, cmdSet},
		Short:   "Modify a terminal in the config file and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if f.enable && f.disable {
				return errors.New("cannot specify both --enable and --disable")
			}
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			idx, err := findTerminalIndex(cfg.Terminals, args[0])
			if err != nil {
				return err
			}
			tc := cfg.Terminals[idx]
			changed, err := applyTerminalModifyFlags(cmd, &tc, f)
			if err != nil {
				return err
			}
			if !changed {
				return errors.New("no modification flags specified")
			}
			cfg.Terminals[idx] = tc
			updated := cfg.Terminals[idx]
			return saveAndReloadConfig(cmd, opts, &cfg, cfgPath, f.noReload, (*control.Client).ReloadTerminals,
				fmt.Sprintf("Modified terminal %s (%s, %s, addr %s) in %s", updated.TerminalID(), updated.Name, updated.IP, updated.TerminalAddress(), cfgPath))
		},
	}
	cmd.Flags().StringVar(&f.name, "name", "", "New terminal display name")
	cmd.Flags().StringVar(&f.ip, "ip", "", "New terminal IPv4 address")
	cmd.Flags().IntVar(&f.port, "port", 0, "New terminal UDP port")
	cmd.Flags().IntVar(&f.gid, "gid", 0, "New TermProto group ID (0..63)")
	cmd.Flags().IntVar(&f.did, "did", 0, "New TermProto device ID (0..63)")
	cmd.Flags().IntVar(&f.rangeStart, "range-start", 0, "New RS-485 sub-device range start DID")
	cmd.Flags().IntVar(&f.rangeEnd, "range-end", 0, "New RS-485 sub-device range end DID")
	cmd.Flags().StringVar(&f.model, "model", "", "New terminal model")
	cmd.Flags().StringVar(&f.programNumber, "program-number", "", "New terminal program number")
	cmd.Flags().StringVar(&f.dstExtended, "dst-extended", "", "Extended DST format: auto, true, or false")
	cmd.Flags().StringVar(&f.color, "color", "", "New UI hex colour (#RRGGBB, or empty to reset to auto)")
	cmd.Flags().IntVar(&f.bps, "bps", 0, "New RS-485 baud rate")
	cmd.Flags().IntVar(&f.mode, "mode", 0, "New ConfigData mode bitmask")
	cmd.Flags().IntVar(&f.ifaceType, "type", 0, "New ConfigData interface type")
	cmd.Flags().IntVar(&f.flags, "flags", 0, "New ConfigData flags bitmask")
	cmd.Flags().StringVar(&f.encoding, "encoding", "", "New terminal charset encoding")
	cmd.Flags().BoolVar(&f.disabled, "disabled", false, "Set disabled state explicitly (true/false)")
	cmd.Flags().BoolVar(&f.enable, "enable", false, "Enable the terminal (sets disabled=false)")
	cmd.Flags().BoolVar(&f.disable, "disable", false, "Disable the terminal (sets disabled=true)")
	cmd.Flags().BoolVar(&f.noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newTerminalsDeleteCmd(opts *rootOpts) *cobra.Command {
	var noReload bool
	cmd := &cobra.Command{
		Use:     "delete <id|name|addr|ip>",
		Aliases: []string{"rm", cmdRemove},
		Short:   "Remove a terminal from the config file and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			idx, err := findTerminalIndex(cfg.Terminals, args[0])
			if err != nil {
				return err
			}
			removed := cfg.Terminals[idx]
			cfg.Terminals = append(cfg.Terminals[:idx], cfg.Terminals[idx+1:]...)
			return saveAndReloadConfig(cmd, opts, &cfg, cfgPath, noReload, (*control.Client).ReloadTerminals,
				fmt.Sprintf("Deleted terminal %s (%s, %s, addr %s) from %s", removed.TerminalID(), removed.Name, removed.IP, removed.TerminalAddress(), cfgPath))
		},
	}
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newTerminalsReloadCmd(opts *rootOpts) *cobra.Command {
	return newReloadCmd(
		opts,
		"Hot-reload terminal definitions in running sekid from its config file",
		"terminal reload requires a running sekid (cannot be used with --offline)",
		func(ctx context.Context, cl *control.Client) (control.TerminalReloadResponse, error) {
			return cl.ReloadTerminals(ctx)
		},
		func(resp control.TerminalReloadResponse) string {
			return fmt.Sprintf("Reloaded terminals: added=%d updated=%d removed=%d total=%d",
				resp.Added, resp.Updated, resp.Removed, resp.Total)
		},
	)
}
