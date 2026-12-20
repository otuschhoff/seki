package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

func loadEditableConfig(opts *rootOpts) (config.Config, string, error) {
	cfgPath := resolveConfigPath(opts.configPath)
	if cfgPath == "" {
		return config.Config{}, "", errors.New("no seki config file found (pass --config <path>)")
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return config.Config{}, "", err
	}
	return cfg, cfgPath, nil
}

func findTerminalIndex(terminals []config.TerminalConfig, query string) (int, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return -1, errors.New("terminal identifier is required")
	}
	var matches []int
	for i, t := range terminals {
		if t.TerminalID() == q ||
			t.TermProtoAddress() == q ||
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

func parseDSTExtendedFlag(v string) (*bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "auto":
		return nil, nil
	case "true", "1", "yes":
		b := true
		return &b, nil
	case "false", "0", "no":
		b := false
		return &b, nil
	default:
		return nil, fmt.Errorf("invalid --dst-extended %q (want auto, true, or false)", v)
	}
}

func maybeReloadLiveDaemon(ctx context.Context, opts *rootOpts, noReload bool, stderr io.Writer) (*control.TerminalReloadResponse, error) {
	if opts.offlineMode || noReload {
		return nil, nil
	}
	cl := opts.client()
	defer cl.Close()
	if _, pingErr := cl.Ping(ctx); pingErr != nil {
		_, _ = fmt.Fprintf(stderr, "Note: sekid is not reachable (%v); config saved to disk only.\n", pingErr)
		return nil, nil
	}
	resp, err := cl.ReloadTerminals(ctx)
	if err != nil {
		return nil, fmt.Errorf("config saved, but live reload failed: %w", err)
	}
	return &resp, nil
}

func newTerminalsAddCmd(opts *rootOpts) *cobra.Command {
	var (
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
		bps           int
		mode          int
		ifaceType     int
		flags         int
		encoding      string
		disabled      bool
		noReload      bool
	)
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add a terminal to the config file and hot-reload sekid",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, cfgPath, err := loadEditableConfig(opts)
			if err != nil {
				return err
			}
			dstPtr, err := parseDSTExtendedFlag(dstExtended)
			if err != nil {
				return err
			}
			fl := cmd.Flags()
			if !fl.Changed("range-start") && !fl.Changed("range-end") {
				rangeStart = did
				rangeEnd = did
			} else if fl.Changed("range-start") && !fl.Changed("range-end") {
				rangeEnd = rangeStart
			}
			tc := config.TerminalConfig{
				Name:             strings.TrimSpace(name),
				IP:               strings.TrimSpace(ip),
				Port:             port,
				GID:              gid,
				DID:              did,
				DeviceRangeStart: rangeStart,
				DeviceRangeEnd:   rangeEnd,
				Model:            strings.TrimSpace(model),
				ProgramNumber:    strings.TrimSpace(programNumber),
				DSTExtended:      dstPtr,
				BPS:              bps,
				Mode:             mode,
				Type:             ifaceType,
				Flags:            flags,
				Encoding:         charset.Encoding(strings.TrimSpace(encoding)),
				Disabled:         disabled,
			}
			cfg.Terminals = append(cfg.Terminals, tc)
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			addedTerm := cfg.Terminals[len(cfg.Terminals)-1]
			reloaded, err := maybeReloadLiveDaemon(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added terminal %s (%s, %s, addr %s) to %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					addedTerm.TerminalID(), addedTerm.Name, addedTerm.IP, addedTerm.TermProtoAddress(), cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Added terminal %s (%s, %s, addr %s) to %s.\n",
					addedTerm.TerminalID(), addedTerm.Name, addedTerm.IP, addedTerm.TermProtoAddress(), cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Terminal display name (required)")
	cmd.Flags().StringVar(&ip, "ip", "", "Terminal IPv4 address (required)")
	cmd.Flags().IntVar(&port, "port", config.DefaultUDPPort, "Terminal UDP port")
	cmd.Flags().IntVar(&gid, "gid", 0, "TermProto group ID (0..95)")
	cmd.Flags().IntVar(&did, "did", 0, "TermProto device ID (0..95)")
	cmd.Flags().IntVar(&rangeStart, "range-start", 0, "RS-485 sub-device range start DID")
	cmd.Flags().IntVar(&rangeEnd, "range-end", 0, "RS-485 sub-device range end DID")
	cmd.Flags().StringVar(&model, "model", "", "Terminal model (e.g. 'AccessCtrl-9290', 'TimeTerm-9300')")
	cmd.Flags().StringVar(&programNumber, "program-number", "", "Terminal program number (e.g. '660-00-X-001')")
	cmd.Flags().StringVar(&dstExtended, "dst-extended", "auto", "Extended DST format: auto, true, or false")
	cmd.Flags().IntVar(&bps, "bps", 0, "RS-485 baud rate (default 9600)")
	cmd.Flags().IntVar(&mode, "mode", 0, "ConfigData mode bitmask (default 120)")
	cmd.Flags().IntVar(&ifaceType, "type", 0, "ConfigData interface type (0=RS232, 1=RS485-4W, 3=RS485-2W)")
	cmd.Flags().IntVar(&flags, "flags", 0, "ConfigData flags bitmask")
	cmd.Flags().StringVar(&encoding, "encoding", "", "Terminal charset encoding (default iso-8859-1)")
	cmd.Flags().BoolVar(&disabled, "disabled", false, "Add terminal in disabled state")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	_ = cmd.MarkFlagRequired("name")
	_ = cmd.MarkFlagRequired("ip")
	return cmd
}

func newTerminalsModifyCmd(opts *rootOpts) *cobra.Command {
	var (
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
		bps           int
		mode          int
		ifaceType     int
		flags         int
		encoding      string
		disabled      bool
		enable        bool
		disable       bool
		noReload      bool
	)
	cmd := &cobra.Command{
		Use:     "modify <id|name|addr|ip>",
		Aliases: []string{"mod", "edit", "set"},
		Short:   "Modify a terminal in the config file and hot-reload sekid",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if enable && disable {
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
			fl := cmd.Flags()
			changed := false
			if fl.Changed("name") {
				tc.Name = strings.TrimSpace(name)
				changed = true
			}
			if fl.Changed("ip") {
				tc.IP = strings.TrimSpace(ip)
				changed = true
			}
			if fl.Changed("port") {
				tc.Port = port
				changed = true
			}
			if fl.Changed("gid") {
				tc.GID = gid
				changed = true
			}
			if fl.Changed("did") {
				tc.DID = did
				changed = true
			}
			if fl.Changed("range-start") {
				tc.DeviceRangeStart = rangeStart
				changed = true
			}
			if fl.Changed("range-end") {
				tc.DeviceRangeEnd = rangeEnd
				changed = true
			}
			if fl.Changed("model") {
				tc.Model = strings.TrimSpace(model)
				changed = true
			}
			if fl.Changed("program-number") {
				tc.ProgramNumber = strings.TrimSpace(programNumber)
				changed = true
			}
			if fl.Changed("dst-extended") {
				dstPtr, parseErr := parseDSTExtendedFlag(dstExtended)
				if parseErr != nil {
					return parseErr
				}
				tc.DSTExtended = dstPtr
				changed = true
			}
			if fl.Changed("bps") {
				tc.BPS = bps
				changed = true
			}
			if fl.Changed("mode") {
				tc.Mode = mode
				changed = true
			}
			if fl.Changed("type") {
				tc.Type = ifaceType
				changed = true
			}
			if fl.Changed("flags") {
				tc.Flags = flags
				changed = true
			}
			if fl.Changed("encoding") {
				tc.Encoding = charset.Encoding(strings.TrimSpace(encoding))
				changed = true
			}
			if fl.Changed("disabled") {
				tc.Disabled = disabled
				changed = true
			}
			if enable {
				tc.Disabled = false
				changed = true
			}
			if disable {
				tc.Disabled = true
				changed = true
			}
			if !changed {
				return errors.New("no modification flags specified")
			}

			cfg.Terminals[idx] = tc
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			updatedTerm := cfg.Terminals[idx]
			reloaded, err := maybeReloadLiveDaemon(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Modified terminal %s (%s, %s, addr %s) in %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					updatedTerm.TerminalID(), updatedTerm.Name, updatedTerm.IP, updatedTerm.TermProtoAddress(), cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Modified terminal %s (%s, %s, addr %s) in %s.\n",
					updatedTerm.TerminalID(), updatedTerm.Name, updatedTerm.IP, updatedTerm.TermProtoAddress(), cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "New terminal display name")
	cmd.Flags().StringVar(&ip, "ip", "", "New terminal IPv4 address")
	cmd.Flags().IntVar(&port, "port", 0, "New terminal UDP port")
	cmd.Flags().IntVar(&gid, "gid", 0, "New TermProto group ID (0..95)")
	cmd.Flags().IntVar(&did, "did", 0, "New TermProto device ID (0..95)")
	cmd.Flags().IntVar(&rangeStart, "range-start", 0, "New RS-485 sub-device range start DID")
	cmd.Flags().IntVar(&rangeEnd, "range-end", 0, "New RS-485 sub-device range end DID")
	cmd.Flags().StringVar(&model, "model", "", "New terminal model")
	cmd.Flags().StringVar(&programNumber, "program-number", "", "New terminal program number")
	cmd.Flags().StringVar(&dstExtended, "dst-extended", "", "Extended DST format: auto, true, or false")
	cmd.Flags().IntVar(&bps, "bps", 0, "New RS-485 baud rate")
	cmd.Flags().IntVar(&mode, "mode", 0, "New ConfigData mode bitmask")
	cmd.Flags().IntVar(&ifaceType, "type", 0, "New ConfigData interface type")
	cmd.Flags().IntVar(&flags, "flags", 0, "New ConfigData flags bitmask")
	cmd.Flags().StringVar(&encoding, "encoding", "", "New terminal charset encoding")
	cmd.Flags().BoolVar(&disabled, "disabled", false, "Set disabled state explicitly (true/false)")
	cmd.Flags().BoolVar(&enable, "enable", false, "Enable the terminal (sets disabled=false)")
	cmd.Flags().BoolVar(&disable, "disable", false, "Disable the terminal (sets disabled=true)")
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newTerminalsDeleteCmd(opts *rootOpts) *cobra.Command {
	var noReload bool
	cmd := &cobra.Command{
		Use:     "delete <id|name|addr|ip>",
		Aliases: []string{"rm", "remove"},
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
			removedTerm := cfg.Terminals[idx]
			cfg.Terminals = append(cfg.Terminals[:idx], cfg.Terminals[idx+1:]...)
			cfg.ApplyDefaults()
			if err := cfg.Validate(); err != nil {
				return err
			}
			if err := writeConfigOutput(cmd, cfg, "", cfgPath); err != nil {
				return err
			}
			reloaded, err := maybeReloadLiveDaemon(cmd.Context(), opts, noReload, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if reloaded != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted terminal %s (%s, %s, addr %s) from %s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
					removedTerm.TerminalID(), removedTerm.Name, removedTerm.IP, removedTerm.TermProtoAddress(), cfgPath,
					reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Deleted terminal %s (%s, %s, addr %s) from %s.\n",
					removedTerm.TerminalID(), removedTerm.Name, removedTerm.IP, removedTerm.TermProtoAddress(), cfgPath)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&noReload, "no-reload", false, "Update config file without triggering live sekid reload")
	return cmd
}

func newTerminalsReloadCmd(opts *rootOpts) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "reload",
		Short: "Hot-reload terminal definitions in running sekid from its config file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.offlineMode {
				return errors.New("terminal reload requires a running sekid (cannot be used with --offline)")
			}
			cl := opts.client()
			defer cl.Close()
			resp, err := cl.ReloadTerminals(cmd.Context())
			if err != nil {
				return err
			}
			if strings.EqualFold(strings.TrimSpace(output), "json") {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(resp)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Reloaded terminals: added=%d updated=%d removed=%d total=%d\n",
				resp.Added, resp.Updated, resp.Removed, resp.Total)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: text or json")
	return cmd
}
