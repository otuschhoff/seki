package main

import (
	"fmt"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/control"
)

func newTerminalsCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "terminal",
		Aliases: []string{"term", "t"},
		Short:   "Manage and inspect registered TermProto terminals",
		GroupID: groupDaemon,
	}
	parent.AddCommand(
		newTerminalsListCmd(opts),
		newTerminalsShowCmd(opts),
		newTerminalsResetCmd(opts),
		newTerminalsAddCmd(opts),
		newTerminalsModifyCmd(opts),
		newTerminalsDeleteCmd(opts),
		newTerminalsReloadCmd(opts),
	)
	return parent
}

func newTerminalsListCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List all registered terminals and live status",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			terms, isOffline, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]control.TerminalInfo, error) {
				return r.ListTerminals(cmd.Context())
			})
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(terms))
			for _, t := range terms {
				state := "offline"
				switch {
				case t.Disabled:
					state = "disabled"
				case isOffline:
					state = offlineTerminalStatus
				case t.Online:
					state = "online"
				}
				row := tblx.Row{
					t.TerminalID,
					t.Address,
					t.Name,
					t.IP,
					t.Model,
					state,
					t.Configured,
					t.PacketsIn,
					t.PacketsOut,
					t.Retransmits,
					t.BookingsTotal,
					formatTime(t.LastSeen),
				}
				if t.Disabled {
					muteRow(row)
				}
				rows = append(rows, row)
			}
			model := tblx.Table{
				Title: fmt.Sprintf("Registered Terminals (%d)", len(terms)),
				Columns: []tblx.Column{
					tblx.LeftColumn("ID"),
					tblx.LeftColumn("Addr"),
					tblx.LeftColumn("Name"),
					tblx.LeftColumn("IP"),
					tblx.LeftColumn("Model"),
					tblx.LeftColumn("Status"),
					tblx.LeftColumn("Configured"),
					tblx.RightColumn("PktsIn"),
					tblx.RightColumn("PktsOut"),
					tblx.RightColumn("Retries"),
					tblx.RightColumn("Bookings"),
					tblx.LeftColumn("LastSeen"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-terminals")
	return cmd
}

func newTerminalsResetCmd(opts *rootOpts) *cobra.Command {
	return &cobra.Command{
		Use:   "reset <id|name|addr|ip>",
		Short: "Send a TermProto BlockReset (0x0003) to force a controller ConfigRequest re-handshake",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl := opts.client()
			defer cl.Close()
			res, err := cl.ResetTerminal(cmd.Context(), args[0])
			if err != nil {
				return fmt.Errorf("reset terminal %q: %w", args[0], err)
			}
			status := "BlockReset (0x0003) sent"
			if res.ReadOnly {
				status = "suppressed (read-only mode)"
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s (%s / %s @ %s): %s\n",
				res.Name, res.TerminalID, res.Address, res.IP, status); err != nil {
				return fmt.Errorf("write reset result: %w", err)
			}
			return nil
		},
	}
}

func newTerminalsShowCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "show <id|name|addr|ip>",
		Short: "Show detailed configuration and live counters for one terminal",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) (control.TerminalInfo, error) {
				return r.GetTerminal(cmd.Context(), args[0])
			})
			if err != nil {
				return err
			}
			model := tblx.Table{
				Title:   fmt.Sprintf("Terminal %s (%s)", t.Name, t.TerminalID),
				Columns: []tblx.Column{tblx.LeftColumn("Field"), tblx.LeftColumn("Value")},
				Rows:    terminalDetailRows(t),
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-terminal-detail")
	return cmd
}

func terminalDetailRows(t control.TerminalInfo) []tblx.Row {
	return []tblx.Row{
		{"Name", t.Name},
		{"Terminal ID", t.TerminalID},
		{labelTermProtoAddress, t.Address},
		{"IP", t.IP},
		{"Port", t.Port},
		{"GID / DID", fmt.Sprintf("%d / %d", t.GID, t.DID)},
		{"Device Range", fmt.Sprintf("%d..%d", t.DeviceRangeStart, t.DeviceRangeEnd)},
		{"Model", t.Model},
		{"Program Number", t.ProgramNumber},
		{"DST Extended (23B)", t.DSTExtended},
		{"Serial BPS", t.BPS},
		{"Mode / Type / Flags", fmt.Sprintf("%d / %d / %d", t.Mode, t.Type, t.Flags)},
		{"Encoding", t.Encoding},
		{labelDisabled, t.Disabled},
		{labelConfigured, t.Configured},
		{"Online", t.Online},
		{"Last Seen", formatTime(t.LastSeen)},
		{"Last Recv / Sent Seq", fmt.Sprintf("%d / %d", t.LastRecvSeq, t.LastSentSeq)},
		{"Packets In / Out", fmt.Sprintf("%d / %d", t.PacketsIn, t.PacketsOut)},
		{"Retransmits", t.Retransmits},
		{"NACKs (0x0004)", t.Nacks},
		{"Config Requests (Reboots)", t.ConfigRequests},
		{"Consecutive Timeouts", t.ConsecutiveTimeouts},
		{"Last ACK RTT (ms)", t.LastAckRTTMs},
		{"Bookings Total", t.BookingsTotal},
	}
}
