package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/adapters/timeaccess"
)

const configFilePerm = 0o600

var version = "0.3.5"

type rootOpts struct {
	logLevel  string
	logFormat string
	logger    *slog.Logger
}

func main() {
	opts := &rootOpts{}
	cmd := newRootCmd(opts)
	if err := cmd.Execute(); err != nil {
		l := opts.logger
		if l == nil {
			l = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
		}
		l.Error("command failed", "err", err)
		os.Exit(1)
	}
}

func newRootCmd(opts *rootOpts) *cobra.Command {
	root := &cobra.Command{
		Use:           "TimeAccess-seki",
		Short:         "TimeAccess TimeAccess adapter for TermProto-compatible terminals (in-memory or file/network)",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			l, err := buildLogger(cmd.ErrOrStderr(), opts.logLevel, opts.logFormat)
			if err != nil {
				return err
			}
			opts.logger = l
			return nil
		},
	}
	root.PersistentFlags().StringVar(&opts.logLevel, "log-level", "info", "Log level: debug, info, warn, error")
	root.PersistentFlags().StringVar(&opts.logFormat, "log-format", "json", "Log format: json, text")

	root.AddCommand(
		newRunCmd(opts),
		newSyncNowCmd(opts),
		newInitConfigCmd(),
		newValidateConfigCmd(),
		newVersionCmd(),
	)
	return root
}

func newRunCmd(opts *rootOpts) *cobra.Command {
	var cfgPath string
	var modeOverride string

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the TimeAccess terminal adapter daemon",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := TimeAccess.LoadConfig(cfgPath)
			if err != nil {
				return err
			}
			warnPermissiveConfig(cfgPath, opts.logger)
			if modeOverride != "" {
				cfg.Mode = TimeAccess.TransportMode(strings.ToLower(strings.TrimSpace(modeOverride)))
				if err := cfg.Validate(); err != nil {
					return err
				}
			}

			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			store, err := TimeAccess.OpenMSSQLStore(ctx, cfg.SQLDSN)
			if err != nil {
				return err
			}
			defer store.Close()

			bridge, err := TimeAccess.NewBridge(cfg, store, nil, opts.logger)
			if err != nil {
				return err
			}
			opts.logger.Info("starting TimeAccess-seki bridge", "mode", cfg.Mode, "version", version)
			return bridge.Run(ctx)
		},
	}
	cmd.Flags().StringVarP(&cfgPath, "config", "c", "TimeAccess-seki.json", "Path to TimeAccess-seki JSON config file")
	cmd.Flags().StringVar(&modeOverride, "mode", "", "Override transport mode: inmem or network")
	return cmd
}

func newSyncNowCmd(opts *rootOpts) *cobra.Command {
	var cfgPath string

	cmd := &cobra.Command{
		Use:   "sync-now",
		Short: "Run a single full provisioning provisioning cycle (SEND.REC, PARA.rec, time/DST, ZUTRITT.*)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := TimeAccess.LoadConfig(cfgPath)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()

			store, err := TimeAccess.OpenMSSQLStore(ctx, cfg.SQLDSN)
			if err != nil {
				return err
			}
			defer store.Close()

			bridge, err := TimeAccess.NewBridge(cfg, store, nil, opts.logger)
			if err != nil {
				return err
			}
			if err := bridge.Start(ctx); err != nil {
				return err
			}
			defer func() {
				shutCtx, shutCancel := context.WithTimeout(context.Background(), seki.DefaultShutdownTimeout)
				defer shutCancel()
				if err := bridge.Stop(shutCtx); err != nil {
					opts.logger.Warn("bridge stop error after sync-now", "err", err)
				}
			}()

			return bridge.SyncNow(ctx, nil)
		},
	}
	cmd.Flags().StringVarP(&cfgPath, "config", "c", "TimeAccess-seki.json", "Path to TimeAccess-seki JSON config file")
	return cmd
}

func newInitConfigCmd() *cobra.Command {
	var outPath string
	var mode string

	cmd := &cobra.Command{
		Use:   "init-config",
		Short: "Write a starter TimeAccess-seki.json configuration (inmem or network mode)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg := TimeAccess.DefaultConfig(TimeAccess.TransportMode(strings.ToLower(strings.TrimSpace(mode))))
			raw, err := json.MarshalIndent(cfg, "", "  ")
			if err != nil {
				return err
			}
			raw = append(raw, '\n')
			if outPath == "-" {
				_, err = cmd.OutOrStdout().Write(raw)
				return err
			}
			if err := TimeAccess.AtomicWriteFile(outPath, raw, configFilePerm); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (mode=%s, perm=0600)\n", outPath, cfg.Mode)
			return nil
		},
	}
	cmd.Flags().StringVarP(&outPath, "output", "o", "TimeAccess-seki.json", "Output path ('-' for stdout)")
	cmd.Flags().StringVar(&mode, "mode", string(TimeAccess.ModeInMemory), "Transport mode: inmem or network")
	return cmd
}

func newValidateConfigCmd() *cobra.Command {
	var cfgPath string
	cmd := &cobra.Command{
		Use:   "validate-config",
		Short: "Validate an TimeAccess-seki JSON configuration file",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := TimeAccess.LoadConfig(cfgPath)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "config OK (mode=%s, sync_times=%v)\n", cfg.Mode, cfg.SyncTimes)
			return nil
		},
	}
	cmd.Flags().StringVarP(&cfgPath, "config", "c", "TimeAccess-seki.json", "Path to TimeAccess-seki JSON config file")
	return cmd
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print TimeAccess-seki version",
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Fprintf(cmd.OutOrStdout(), "TimeAccess-seki %s\n", version)
		},
	}
}

func warnPermissiveConfig(path string, logger *slog.Logger) {
	if logger == nil {
		return
	}
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o077 != 0 {
		logger.Warn("config file is group/world readable; recommend chmod 0600 or using TIMEACCESS_SQL_DSN env var", "path", path, "mode", fmt.Sprintf("%04o", info.Mode().Perm()))
	}
}

func buildLogger(w io.Writer, levelStr, formatStr string) (*slog.Logger, error) {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(levelStr)) {
	case "debug":
		lvl = slog.LevelDebug
	case "info", "":
		lvl = slog.LevelInfo
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return nil, fmt.Errorf("invalid --log-level %q", levelStr)
	}
	hOpts := &slog.HandlerOptions{Level: lvl}
	switch strings.ToLower(strings.TrimSpace(formatStr)) {
	case "json", "":
		return slog.New(slog.NewJSONHandler(w, hOpts)), nil
	case "text":
		return slog.New(slog.NewTextHandler(w, hOpts)), nil
	default:
		return nil, fmt.Errorf("invalid --log-format %q", formatStr)
	}
}
