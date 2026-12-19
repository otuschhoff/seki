package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/internal/fsutil"
	"github.com/otuschhoff/seki/pcapverify"
	"github.com/otuschhoff/seki/sim"
)

func marshalConfigOutput(v any, format, outPath string) ([]byte, error) {
	f := strings.ToLower(strings.TrimSpace(format))
	if f == "" {
		if config.IsYAMLPath(outPath) {
			f = "yaml"
		} else {
			f = "json"
		}
	}
	switch f {
	case "yaml", "yml":
		return config.MarshalYAML(v)
	case "json":
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(raw, '\n'), nil
	default:
		return nil, fmt.Errorf("unsupported config format %q (want json or yaml)", format)
	}
}

func newInitConfigCmd() *cobra.Command {
	var (
		outPath string
		format  string
	)
	cmd := &cobra.Command{
		Use:     "init-config",
		Short:   "Write default STREAM01 config (JSON or YAML) to stdout or --out",
		GroupID: groupConfig,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			raw, err := marshalConfigOutput(config.DefaultConfig(), format, outPath)
			if err != nil {
				return err
			}
			if outPath == "" {
				_, err = cmd.OutOrStdout().Write(raw)
				return err
			}
			return fsutil.AtomicWriteFile(outPath, raw, fsutil.FilePerm)
		},
	}
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Write config to file (default stdout; .yaml/.yml selects YAML automatically)")
	cmd.Flags().StringVar(&format, "format", "", "Output format: json or yaml (default: inferred from --out or json)")
	return cmd
}

func newValidateConfigCmd(opts *rootOpts) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "validate-config",
		Short:   "Validate a seki JSON or YAML configuration file",
		GroupID: groupConfig,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath := opts.configPath
			if cfgPath == "" {
				cfgPath = defaultConfigFile
			}
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "OK: %s/%s with %d configured terminal(s)\n", cfg.ClientName, cfg.StreamName, len(cfg.Terminals))
			return err
		},
	}
	return cmd
}

func newImportINICmd() *cobra.Command {
	var (
		iniPath string
		client  string
		stream  string
		format  string
		outPath string
	)
	cmd := &cobra.Command{
		Use:     "import-ini",
		Short:   "Convert a stream*.ini stream file into JSON or YAML config (strips passwords)",
		GroupID: groupConfig,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.ImportStreamINI(iniPath, client, stream)
			if err != nil {
				return err
			}
			raw, err := marshalConfigOutput(cfg, format, outPath)
			if err != nil {
				return err
			}
			if outPath == "" {
				_, err = cmd.OutOrStdout().Write(raw)
				return err
			}
			return fsutil.AtomicWriteFile(outPath, raw, fsutil.FilePerm)
		},
	}
	cmd.Flags().StringVar(&iniPath, "ini", "", "Path to legacy stream*.ini file")
	cmd.Flags().StringVar(&client, "client", "EXAMPLE", "Client name")
	cmd.Flags().StringVar(&stream, "stream", "STREAM01", "Stream name")
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Write converted config to file (default stdout; .yaml/.yml selects YAML automatically)")
	cmd.Flags().StringVar(&format, "format", "", "Output format: json or yaml (default: inferred from --out or json)")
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
	cmd.Flags().StringVar(&server, "server", "127.0.0.1:30464", "Target sekid UDP address")
	cmd.Flags().StringVar(&booking, "booking", "", "Optional sample TermProto booking record to send after ConfigRequest")
	return cmd
}
