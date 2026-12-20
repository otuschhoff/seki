package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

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

func saveEditedConfig(cmd *cobra.Command, cfg *config.Config, cfgPath string) error {
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return err
	}
	return writeConfigOutput(cmd, *cfg, "", cfgPath)
}

func maybeReloadLive[R any](ctx context.Context, opts *rootOpts, noReload bool, stderr io.Writer, reload func(*control.Client) (R, error)) (*R, error) {
	if opts.offlineMode || noReload {
		return nil, nil
	}
	cl := opts.client()
	defer cl.Close()
	if _, pingErr := cl.Ping(ctx); pingErr != nil {
		_, _ = fmt.Fprintf(stderr, "Note: sekid is not reachable (%v); config saved to disk only.\n", pingErr)
		return nil, nil
	}
	resp, err := reload(cl)
	if err != nil {
		return nil, fmt.Errorf("config saved, but live reload failed: %w", err)
	}
	return &resp, nil
}

func maybeReloadLiveDaemon(ctx context.Context, opts *rootOpts, noReload bool, stderr io.Writer) (*control.TerminalReloadResponse, error) {
	return maybeReloadLive(ctx, opts, noReload, stderr, func(cl *control.Client) (control.TerminalReloadResponse, error) {
		return cl.ReloadTerminals(ctx)
	})
}

func maybeReloadLiveDoors(ctx context.Context, opts *rootOpts, noReload bool, stderr io.Writer) (*control.DoorReloadResponse, error) {
	return maybeReloadLive(ctx, opts, noReload, stderr, func(cl *control.Client) (control.DoorReloadResponse, error) {
		return cl.ReloadDoors(ctx)
	})
}

func maybeReloadLiveGroups(ctx context.Context, opts *rootOpts, noReload bool, stderr io.Writer) (*control.GroupReloadResponse, error) {
	return maybeReloadLive(ctx, opts, noReload, stderr, func(cl *control.Client) (control.GroupReloadResponse, error) {
		return cl.ReloadGroups(ctx)
	})
}

func newReloadCmd[R any](
	opts *rootOpts,
	short string,
	offlineErrMsg string,
	reload func(context.Context, *control.Client) (R, error),
	formatText func(R) string,
) *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "reload",
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if opts.offlineMode {
				return errors.New(offlineErrMsg)
			}
			cl := opts.client()
			defer cl.Close()
			resp, err := reload(cmd.Context(), cl)
			if err != nil {
				return err
			}
			if strings.EqualFold(strings.TrimSpace(output), "json") {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(resp)
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), formatText(resp))
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: text or json")
	return cmd
}
