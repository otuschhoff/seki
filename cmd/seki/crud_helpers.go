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
		return config.Config{}, "", fmt.Errorf("load config %q: %w", cfgPath, err)
	}
	return cfg, cfgPath, nil
}

func saveEditedConfig(cmd *cobra.Command, cfg *config.Config, cfgPath string) error {
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate updated config: %w", err)
	}
	return writeConfigOutput(cmd, *cfg, "", cfgPath)
}

func maybeReloadLive(
	ctx context.Context,
	opts *rootOpts,
	noReload bool,
	stderr io.Writer,
	reload func(*control.Client, context.Context) (control.ReloadResponse, error),
) (control.ReloadResponse, bool, error) {
	if opts.offlineMode || noReload {
		return control.ReloadResponse{}, false, nil
	}
	cl := opts.client()
	defer cl.Close()
	if _, pingErr := cl.Ping(ctx); pingErr != nil {
		_, _ = fmt.Fprintf(stderr, "Note: sekid is not reachable (%v); config saved to disk only.\n", pingErr)
		return control.ReloadResponse{}, false, nil
	}
	resp, err := reload(cl, ctx)
	if err != nil {
		return control.ReloadResponse{}, false, fmt.Errorf("config saved, but live reload failed: %w", err)
	}
	return resp, true, nil
}

func saveAndReloadConfig(
	cmd *cobra.Command,
	opts *rootOpts,
	cfg *config.Config,
	cfgPath string,
	noReload bool,
	reload func(*control.Client, context.Context) (control.ReloadResponse, error),
	summary string,
) error {
	if err := saveEditedConfig(cmd, cfg, cfgPath); err != nil {
		return err
	}
	reloaded, didReload, err := maybeReloadLive(cmd.Context(), opts, noReload, cmd.ErrOrStderr(), reload)
	if err != nil {
		return err
	}
	if didReload {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s and reloaded sekid (added=%d updated=%d removed=%d total=%d).\n",
			summary, reloaded.Added, reloaded.Updated, reloaded.Removed, reloaded.Total)
		return nil
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "%s.\n", summary)
	return nil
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
			if strings.EqualFold(strings.TrimSpace(output), formatJSON) {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				if err := enc.Encode(resp); err != nil {
					return fmt.Errorf("encode reload response: %w", err)
				}
				return nil
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), formatText(resp))
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output format: text or json")
	return cmd
}
