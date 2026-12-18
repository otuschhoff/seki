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
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/internal/fsutil"
	"github.com/otuschhoff/seki/internal/sdnotify"
	"github.com/otuschhoff/seki/pcapverify"
	"github.com/otuschhoff/seki/sim"
)

// version is the semantic release version (override via -ldflags "-X main.version=...").
var version = "0.3.0"

const (
	groupCore   = "core"
	groupConfig = "config"
	groupTools  = "tools"
	groupMeta   = "meta"

	simStartupDelay = 150 * time.Millisecond
)

type rootOpts struct {
	logLevel  string
	logFormat string
	logger    *slog.Logger
}

func main() {
	opts := &rootOpts{}
	root := newRootCmd(opts)
	if err := root.Execute(); err != nil {
		logger := opts.logger
		if logger == nil {
			logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
		}
		logger.Error("command failed", "err", err)
		os.Exit(1)
	}
}

func newRootCmd(opts *rootOpts) *cobra.Command {
	root := &cobra.Command{
		Use:           "seki",
		Short:         "Manage TermProto-compatible door access and time-attendance terminals",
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
	_ = root.RegisterFlagCompletionFunc("log-level", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{"debug", "info", "warn", "error"}, cobra.ShellCompDirectiveNoFileComp
	})
	_ = root.RegisterFlagCompletionFunc("log-format", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return []string{"json", "text"}, cobra.ShellCompDirectiveNoFileComp
	})

	// Register command groups BEFORE AddCommand so help renders distinct sections.
	root.AddGroup(
		&cobra.Group{ID: groupCore, Title: "Core Commands:"},
		&cobra.Group{ID: groupConfig, Title: "Configuration Commands:"},
		&cobra.Group{ID: groupTools, Title: "Verification & Testing Commands:"},
		&cobra.Group{ID: groupMeta, Title: "Utility Commands:"},
	)
	root.SetHelpCommandGroupID(groupMeta)
	root.SetCompletionCommandGroupID(groupMeta)

	root.AddCommand(
		newRunCmd(opts),
		newInitConfigCmd(),
		newValidateConfigCmd(),
		newImportINICmd(),
		newVerifyPCAPCmd(),
		newSimTerminalCmd(opts),
		newVersionCmd(),
	)
	return root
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
		return nil, fmt.Errorf("invalid --log-level %q (want debug, info, warn, error)", levelStr)
	}

	hOpts := &slog.HandlerOptions{Level: lvl}
	switch strings.ToLower(strings.TrimSpace(formatStr)) {
	case "json", "":
		return slog.New(slog.NewJSONHandler(w, hOpts)), nil
	case "text":
		return slog.New(slog.NewTextHandler(w, hOpts)), nil
	default:
		return nil, fmt.Errorf("invalid --log-format %q (want json, text)", formatStr)
	}
}

func newRunCmd(opts *rootOpts) *cobra.Command {
	var (
		cfgPath  string
		readOnly bool
	)
	cmd := &cobra.Command{
		Use:     "run",
		Short:   "Run the unified Seki Server + Helper daemon",
		GroupID: groupCore,
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			logger := opts.logger
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return err
			}

			dOpts := []seki.Option{seki.WithLogger(logger)}
			if readOnly {
				dOpts = append(dOpts, seki.WithReadOnly(true))
			}
			daemon, err := seki.New(cfg, dOpts...)
			if err != nil {
				return err
			}

			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			logger.Info("seki starting", "version", version, "client", cfg.ClientName, "stream", cfg.StreamName, "read_only", cfg.ReadOnly || readOnly)
			if err := daemon.Start(ctx); err != nil {
				return err
			}

			if err := sdnotify.Ready(fmt.Sprintf("serving %s/%s", cfg.ClientName, cfg.StreamName)); err != nil {
				logger.Warn("systemd READY=1 notification failed", "err", err)
			}
			stopWatchdog := sdnotify.StartWatchdog(ctx, logger)
			defer stopWatchdog()

			<-ctx.Done()
			logger.Info("shutdown signal received; draining cleanly")
			stopWatchdog()
			if err := sdnotify.Stopping(); err != nil {
				logger.Warn("systemd STOPPING=1 notification failed", "err", err)
			}

			shutCtx, cancel := context.WithTimeout(context.Background(), seki.DefaultShutdownTimeout)
			defer cancel()
			if err := daemon.Stop(shutCtx); err != nil {
				logger.Warn("seki stopped with errors", "err", err)
				return err
			}
			logger.Info("seki stopped cleanly")
			return nil
		},
	}
	cmd.Flags().StringVarP(&cfgPath, "config", "c", "seki.json", "Path to JSON config file")
	cmd.Flags().BoolVar(&readOnly, "read-only-terminals", false, "Safety flag: suppress all outbound DataEleven/Offline packets to terminals")
	return cmd
}

func newInitConfigCmd() *cobra.Command {
	var outPath string
	cmd := &cobra.Command{
		Use:     "init-config",
		Short:   "Write default STREAM01 JSON config to stdout or --out",
		GroupID: groupConfig,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			raw, err := json.MarshalIndent(config.DefaultConfig(), "", "  ")
			if err != nil {
				return err
			}
			raw = append(raw, '\n')
			if outPath == "" {
				_, err = cmd.OutOrStdout().Write(raw)
				return err
			}
			return fsutil.AtomicWriteFile(outPath, raw, fsutil.FilePerm)
		},
	}
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Write config to file (default stdout)")
	return cmd
}

func newValidateConfigCmd() *cobra.Command {
	var cfgPath string
	cmd := &cobra.Command{
		Use:     "validate-config",
		Short:   "Validate a JSON configuration file",
		GroupID: groupConfig,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "OK: %s/%s with %d configured terminal(s)\n", cfg.ClientName, cfg.StreamName, len(cfg.Terminals))
			return err
		},
	}
	cmd.Flags().StringVarP(&cfgPath, "config", "c", "seki.json", "Path to JSON config file")
	return cmd
}

func newImportINICmd() *cobra.Command {
	var (
		iniPath string
		client  string
		stream  string
	)
	cmd := &cobra.Command{
		Use:     "import-ini",
		Short:   "Convert a stream*.ini stream file into JSON config (strips passwords)",
		GroupID: groupConfig,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.ImportStreamINI(iniPath, client, stream)
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(cfg, "", "  ")
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(raw))
			return err
		},
	}
	cmd.Flags().StringVar(&iniPath, "ini", "", "Path to legacy stream*.ini file")
	cmd.Flags().StringVar(&client, "client", "EXAMPLE", "Client name")
	cmd.Flags().StringVar(&stream, "stream", "STREAM01", "Stream name")
	_ = cmd.MarkFlagRequired("ini")
	return cmd
}

func newVerifyPCAPCmd() *cobra.Command {
	var (
		file string
		port uint16
	)
	cmd := &cobra.Command{
		Use:     "verify-pcap",
		Short:   "Decode & re-encode UDP 30464 frames from a .pcap/.pcapng capture",
		GroupID: groupTools,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rep, err := pcapverify.VerifyFile(file, port)
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(rep, "", "  ")
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(raw)); err != nil {
				return err
			}
			if len(rep.DecodeErrors) > 0 || len(rep.Mismatches) > 0 {
				return fmt.Errorf("verification failed: %d decode errors, %d mismatches", len(rep.DecodeErrors), len(rep.Mismatches))
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Path to .pcap or .pcapng capture")
	cmd.Flags().Uint16VarP(&port, "port", "p", config.DefaultUDPPort, "TermProto UDP port to filter")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newSimTerminalCmd(opts *rootOpts) *cobra.Command {
	var (
		listen  string
		server  string
		booking string
	)
	cmd := &cobra.Command{
		Use:     "sim-terminal",
		Short:   "Run a simulated TermProto UDP terminal for local testing",
		GroupID: groupTools,
		Args:    cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			logger := opts.logger
			t, err := sim.NewTerminal(listen, server, logger)
			if err != nil {
				return err
			}
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			t.Start(ctx)
			defer t.Stop()

			if err := t.SendConfigRequest(1); err != nil {
				return err
			}
			if booking != "" {
				timer := time.NewTimer(simStartupDelay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return nil
				case <-timer.C:
				}
				if _, err := t.SendBooking(booking); err != nil {
					return err
				}
			}
			logger.Info("sim-terminal running; press Ctrl-C to stop", "server", server)
			<-ctx.Done()
			return nil
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:0", "Local UDP bind address")
	cmd.Flags().StringVar(&server, "server", "127.0.0.1:30464", "Target seki UDP address")
	cmd.Flags().StringVar(&booking, "booking", "", "Optional DataEight booking record to send after ConfigRequest")
	return cmd
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "version",
		Short:   "Print seki version",
		GroupID: groupMeta,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "seki %s\n", version)
			return err
		},
	}
}
