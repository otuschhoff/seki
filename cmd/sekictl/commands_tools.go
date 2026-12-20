package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/internal/fsutil"
	"github.com/otuschhoff/seki/pcapverify"
	"github.com/otuschhoff/seki/sim"
)

func newConfigCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "config",
		Aliases: []string{"cfg"},
		Short:   "Initialize, import, validate, and convert seki configuration files",
		GroupID: groupConfig,
	}
	parent.AddCommand(
		newConfigInitCmd(),
		newConfigImportCmd(),
		newConfigValidateCmd(opts),
		newConfigConvertCmd(),
	)
	return parent
}

func writeConfigOutput(cmd *cobra.Command, v any, format, outPath string) error {
	f := strings.ToLower(strings.TrimSpace(format))
	if f == "" {
		if config.IsYAMLPath(outPath) {
			f = "yaml"
		} else {
			f = "json"
		}
	}
	var (
		raw []byte
		err error
	)
	switch f {
	case "yaml", "yml":
		raw, err = config.MarshalYAML(v)
	case "json":
		raw, err = json.MarshalIndent(v, "", "  ")
		if err == nil {
			raw = append(raw, '\n')
		}
	default:
		return fmt.Errorf("unsupported config format %q (want json or yaml)", format)
	}
	if err != nil {
		return err
	}
	if outPath == "" {
		_, err = cmd.OutOrStdout().Write(raw)
		return err
	}
	return fsutil.AtomicWriteFile(outPath, raw, fsutil.FilePerm)
}

func newConfigInitCmd() *cobra.Command {
	var (
		outPath string
		format  string
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Write default STREAM01 config (JSON or YAML) to stdout or --out",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return writeConfigOutput(cmd, config.DefaultConfig(), format, outPath)
		},
	}
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Write config to file (default stdout; .yaml/.yml selects YAML automatically)")
	cmd.Flags().StringVar(&format, "format", "", "Output format: json or yaml (default: inferred from --out or json)")
	return cmd
}

func newConfigValidateCmd(opts *rootOpts) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate a seki JSON or YAML configuration file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath := resolveConfigPath(opts.configPath)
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

func newConfigImportCmd() *cobra.Command {
	var (
		iniPath string
		client  string
		stream  string
		format  string
		outPath string
	)
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Convert a stream*.ini stream file into JSON or YAML config (strips passwords)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.ImportStreamINI(iniPath, client, stream)
			if err != nil {
				return err
			}
			return writeConfigOutput(cmd, cfg, format, outPath)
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

func newConfigConvertCmd() *cobra.Command {
	var (
		inPath  string
		outPath string
		format  string
	)
	cmd := &cobra.Command{
		Use:   "convert",
		Short: "Convert a validated seki config between JSON and YAML formats",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(inPath)
			if err != nil {
				return err
			}
			targetFmt := format
			if strings.TrimSpace(targetFmt) == "" && strings.TrimSpace(outPath) == "" {
				// Toggle format automatically when writing to stdout without --format.
				if config.IsYAMLPath(inPath) {
					targetFmt = "json"
				} else {
					targetFmt = "yaml"
				}
			}
			return writeConfigOutput(cmd, cfg, targetFmt, outPath)
		},
	}
	cmd.Flags().StringVarP(&inPath, "in", "i", defaultConfigFile, "Source JSON or YAML config path")
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Destination file (default stdout; .yaml/.yml selects YAML automatically)")
	cmd.Flags().StringVar(&format, "format", "", "Target format: json or yaml (default: inferred from --out or toggled from --in)")
	return cmd
}

func newDebugCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "debug",
		Short:   "Packet inspection, wire encoding, and terminal simulation tools",
		GroupID: groupTools,
	}
	parent.AddCommand(
		newDebugPCAPCmd(),
		newDebugTerminalCmd(opts),
	)
	return parent
}

func newDebugPCAPCmd() *cobra.Command {
	parent := &cobra.Command{
		Use:   "pcap",
		Short: "Decode, encode, and re-encode TermProto UDP frames",
	}
	parent.AddCommand(
		newDebugPCAPDecodeCmd(),
		newDebugPCAPEncodeCmd(),
		newDebugPCAPReEncodeCmd(),
	)
	return parent
}

func newDebugPCAPDecodeCmd() *cobra.Command {
	var (
		file  string
		port  uint16
		limit int
		tf    tableFlags
	)
	cmd := &cobra.Command{
		Use:   "decode",
		Short: "Decode and display TermProto UDP frames from a .pcap/.pcapng capture",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			frames, err := pcapverify.DecodeFile(file, port, limit)
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(frames))
			for _, f := range frames {
				ack := ""
				if f.AckStatus != 0 {
					ack = fmt.Sprintf("0x%04x", f.AckStatus)
				}
				rows = append(rows, tblx.Row{
					f.FrameIndex,
					f.Seq,
					fmt.Sprintf("0x%04x", uint16(f.BlockType)),
					f.PayloadLen,
					ack,
					f.Payload,
					f.RawHex,
					f.Error,
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("Decoded TermProto Frames (%d)", len(frames)),
				Columns: []tblx.Column{
					tblx.RightColumn("Frame"),
					tblx.RightColumn("Seq"),
					tblx.LeftColumn("Block"),
					tblx.RightColumn("Bytes"),
					tblx.LeftColumn("ACK"),
					tblx.LeftColumn("Payload"),
					tblx.LeftColumn("Raw Hex"),
					tblx.LeftColumn("Error"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "Path to .pcap or .pcapng capture")
	cmd.Flags().Uint16VarP(&port, "port", "p", config.DefaultUDPPort, "TermProto UDP port to filter")
	cmd.Flags().IntVarP(&limit, "limit", "n", 100, "Maximum frames to decode (0 = all)")
	_ = cmd.MarkFlagRequired("file")
	addTableFlags(cmd, &tf, "sekid-pcap-decode")
	return cmd
}

func newDebugPCAPEncodeCmd() *cobra.Command {
	var (
		blockName  string
		seq        uint16
		payload    string
		payloadHex string
		ackStatus  uint16
	)
	cmd := &cobra.Command{
		Use:   "encode",
		Short: "Encode a single TermProto UDP packet to hex for wire debugging",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			bt, err := parseTermProtoBlockType(blockName)
			if err != nil {
				return err
			}
			var rawPayload []byte
			if strings.TrimSpace(payloadHex) != "" {
				rawPayload, err = hex.DecodeString(strings.TrimSpace(payloadHex))
				if err != nil {
					return fmt.Errorf("invalid --payload-hex: %w", err)
				}
			} else if payload != "" {
				rawPayload = charset.Encode(payload, charset.ISO88591)
			}
			pkt := TermProto.Packet{
				Seq:        seq,
				Type:       bt,
				AckStatus:  ackStatus,
				HasPayload: len(rawPayload) > 0,
				RawPayload: rawPayload,
			}
			wire, err := TermProto.Encode(pkt)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), hex.EncodeToString(wire))
			return err
		},
	}
	cmd.Flags().StringVarP(&blockName, "type", "t", "data11", "Block type: livepulse, configreq, reset, data8, data8ack, data11, data12, dataack")
	cmd.Flags().Uint16Var(&seq, "seq", 1, "TermProto sequence number (uint16)")
	cmd.Flags().StringVar(&payload, "payload", "", "ASCII/ISO-8859-1 record payload (e.g. '@@ T8')")
	cmd.Flags().StringVar(&payloadHex, "payload-hex", "", "Raw hex payload bytes (overrides --payload)")
	cmd.Flags().Uint16Var(&ackStatus, "ack-status", TermProto.AckStatusOK, "AckStatus for dataack packets (default 0x0003)")
	return cmd
}

func parseTermProtoBlockType(name string) (TermProto.BlockType, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "livepulse", "0x0000":
		return TermProto.BlockLivePulse, nil
	case "configreq", "0x0001":
		return TermProto.BlockConfigRequest, nil
	case "reset", "0x0003":
		return TermProto.BlockReset, nil
	case "data8", "0x0008":
		return TermProto.BlockDataEight, nil
	case "data8ack", "0x0009":
		return TermProto.BlockDataEightAck, nil
	case "data11", "0x0011":
		return TermProto.BlockDataEleven, nil
	case "data12", "0x0012":
		return TermProto.BlockDataTwelve, nil
	case "dataack", "0x0013":
		return TermProto.BlockDataAck, nil
	default:
		return 0, fmt.Errorf("unknown TermProto block type %q", name)
	}
}

func newDebugPCAPReEncodeCmd() *cobra.Command {
	var (
		file string
		port uint16
	)
	cmd := &cobra.Command{
		Use:   "re-encode",
		Short: "Decode and re-encode UDP 30464 frames from a .pcap/.pcapng capture to verify byte-for-byte parity",
		Args:  cobra.NoArgs,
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

func newDebugTerminalCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "terminal",
		Aliases: []string{"term"},
		Short:   "Terminal debugging and simulation tools",
	}
	parent.AddCommand(newDebugTerminalSimulateCmd(opts))
	return parent
}

func newDebugTerminalSimulateCmd(opts *rootOpts) *cobra.Command {
	var (
		listen  string
		server  string
		booking string
	)
	cmd := &cobra.Command{
		Use:   "simulate",
		Short: "Run a simulated TermProto UDP terminal for local testing",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			logger := opts.logger
			if logger == nil {
				return errors.New("logger not initialized")
			}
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
			logger.Info("simulated terminal running; press Ctrl-C to stop", "server", server)
			<-ctx.Done()
			return nil
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:0", "Local UDP bind address")
	cmd.Flags().StringVar(&server, "server", "127.0.0.1:30464", "Target sekid UDP address")
	cmd.Flags().StringVar(&booking, "booking", "", "Optional sample TermProto booking record to send after ConfigRequest")
	return cmd
}
