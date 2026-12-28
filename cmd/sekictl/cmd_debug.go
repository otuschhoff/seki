package main

import (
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
	"github.com/otuschhoff/seki/pcapverify"
	"github.com/otuschhoff/seki/sim"
)

const defaultPCAPDecodeLimit = 100

func newDebugCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     cmdDebug,
		Short:   "Packet inspection, wire recording, and terminal simulation tools",
		GroupID: groupTools,
	}
	parent.AddCommand(
		newDebugPCAPCmd(),
		newDebugDiffSyncCmd(opts),
		newDebugBundleCmd(opts),
		newRecordCmd(opts),
		newDebugSimulateCmd(opts),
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
				return fmt.Errorf("decode pcap %q: %w", file, err)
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
	cmd.Flags().IntVarP(&limit, "limit", "n", defaultPCAPDecodeLimit, "Maximum frames to decode (0 = all)")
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
				return fmt.Errorf("encode TermProto packet: %w", err)
			}
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), hex.EncodeToString(wire)); err != nil {
				return fmt.Errorf("write encoded hex: %w", err)
			}
			return nil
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
				return fmt.Errorf("verify pcap %q: %w", file, err)
			}
			raw, err := json.MarshalIndent(rep, "", "  ")
			if err != nil {
				return fmt.Errorf("marshal verification report: %w", err)
			}
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(raw)); err != nil {
				return fmt.Errorf("write verification report: %w", err)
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

func newDebugSimulateCmd(opts *rootOpts) *cobra.Command {
	var (
		listen  string
		server  string
		booking string
	)
	cmd := &cobra.Command{
		Use:     "simulate",
		Aliases: []string{"sim"},
		Short:   "Run a simulated TermProto UDP terminal for local testing",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			logger := opts.logger
			if logger == nil {
				return errors.New("logger not initialized")
			}
			t, err := sim.NewTerminal(listen, server, logger)
			if err != nil {
				return fmt.Errorf("create simulated terminal: %w", err)
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()
			t.Start(ctx)
			defer func() { _ = t.Stop() }()

			if err := t.SendConfigRequest(1); err != nil {
				return fmt.Errorf("send ConfigRequest: %w", err)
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
					return fmt.Errorf("send simulated booking: %w", err)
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
