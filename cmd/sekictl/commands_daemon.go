package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/control"
)

func newPingCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:     "ping",
		Short:   "Ping sekid over its local control socket / named pipe",
		GroupID: groupDaemon,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resp, err := opts.client().Ping(cmd.Context())
			if err != nil {
				return err
			}
			model := tblx.Table{
				Title:   "sekid Status",
				Columns: []tblx.Column{tblx.LeftColumn("Field"), tblx.LeftColumn("Value")},
				Rows: []tblx.Row{
					{"Status", resp.Status},
					{"Endpoint", opts.client().Endpoint()},
					{"Version", resp.Version},
					{"PID", resp.PID},
					{"Platform", resp.OS + "/" + resp.Arch},
					{"Client/Stream", resp.ClientName + "/" + resp.StreamName},
					{"Read-Only", resp.ReadOnly},
					{"Started At", formatTime(resp.StartedAt)},
					{"Uptime", (time.Duration(resp.UptimeSeconds) * time.Second).String()},
					{"Dropped UDP Packets", resp.DroppedPackets},
				},
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-ping")
	return cmd
}

func newTerminalsCmd(opts *rootOpts) *cobra.Command {
	listCmd := newTerminalsListCmd(opts)
	parent := &cobra.Command{
		Use:     "terminals",
		Aliases: []string{"term", "t"},
		Short:   "List and inspect registered TermProto terminals",
		GroupID: groupDaemon,
		RunE:    listCmd.RunE,
	}
	// Allow running `sekictl terminals` directly with the same list/export flags.
	parent.Flags().AddFlagSet(listCmd.Flags())
	parent.AddCommand(listCmd, newTerminalsShowCmd(opts))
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
			terms, err := opts.client().ListTerminals(cmd.Context())
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(terms))
			for _, t := range terms {
				state := "offline"
				if t.Disabled {
					state = "disabled"
				} else if t.Online {
					state = "online"
				}
				rows = append(rows, tblx.Row{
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
				})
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

func newTerminalsShowCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "show <id|name|addr|ip>",
		Short: "Show detailed configuration and live counters for one terminal",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := opts.client().GetTerminal(cmd.Context(), args[0])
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
		{"TermProto Address", t.Address},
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
		{"Disabled", t.Disabled},
		{"Configured", t.Configured},
		{"Online", t.Online},
		{"Last Seen", formatTime(t.LastSeen)},
		{"Last Recv / Sent Seq", fmt.Sprintf("%d / %d", t.LastRecvSeq, t.LastSentSeq)},
		{"Packets In / Out", fmt.Sprintf("%d / %d", t.PacketsIn, t.PacketsOut)},
		{"Retransmits", t.Retransmits},
		{"Bookings Total", t.BookingsTotal},
	}
}

func newOrdersCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:     "orders",
		Short:   "List retained Seki orders",
		GroupID: groupDaemon,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resp, err := opts.client().ListOrders(cmd.Context())
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(resp.Orders))
			for _, o := range resp.Orders {
				rows = append(rows, tblx.Row{
					o.ID,
					o.OrderType,
					o.State,
					o.File,
					fmt.Sprintf("%d/%d", o.RecordsSent, o.RecordsTotal),
					formatTime(o.CreatedAt),
					formatTime(o.FinishedAt),
					o.ErrorMessage,
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("Seki Orders (%d)", len(resp.Orders)),
				Columns: []tblx.Column{
					tblx.LeftColumn("OrderID"),
					tblx.LeftColumn("Type"),
					tblx.LeftColumn("State"),
					tblx.LeftColumn("File"),
					tblx.RightColumn("Sent/Total"),
					tblx.LeftColumn("CreatedAt"),
					tblx.LeftColumn("FinishedAt"),
					tblx.LeftColumn("Error"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-orders")
	return cmd
}

func newDBCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "db",
		Short:   "Inspect TimeAccess SQL Server configuration, health, and catch-up buffer",
		GroupID: groupDB,
	}
	parent.AddCommand(
		newDBConfigCmd(opts),
		newDBHealthCmd(opts),
		newDBSyncCmd(opts),
	)
	return parent
}

func newDBConfigCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show TimeAccess DB connection configuration (credentials redacted)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := opts.client().DBConfig(cmd.Context())
			if err != nil {
				return err
			}
			rows := []tblx.Row{
				{"Configured", cfg.Configured},
				{"Transport Mode", cfg.Mode},
				{"Driver", cfg.Driver},
				{"Server", cfg.Server},
				{"Port", cfg.Port},
				{"Database", cfg.Database},
				{"Username", cfg.Username},
				{"TLS Encrypt", cfg.Encrypt},
				{"DSN (Redacted)", cfg.RedactedDSN},
				{"Timezone", cfg.Timezone},
				{"Sync Times", strings.Join(cfg.SyncTimes, ", ")},
				{"Staging Dir", cfg.StagingDir},
				{"Audit Dir", cfg.AuditDir},
				{"Buffer Spool File", cfg.BufferFile},
				{"Write Audit Log", cfg.WriteAuditLog},
				{"Send DateTime / DST", fmt.Sprintf("%v / %v", cfg.SendDateTime, cfg.SendDST)},
			}
			model := tblx.Table{
				Title:   "TimeAccess Database Configuration",
				Columns: []tblx.Column{tblx.LeftColumn("Setting"), tblx.LeftColumn("Value")},
				Rows:    rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-db-config")
	return cmd
}

func newDBHealthCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "health",
		Short: "Check live TimeAccess SQL Server connectivity and local catch-up buffer status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := opts.client().DBHealth(cmd.Context())
			if err != nil {
				return err
			}
			rows := []tblx.Row{
				{"Configured", h.Configured},
				{"Reachable", h.Reachable},
				{"Latency (ms)", fmt.Sprintf("%.2f", h.LatencyMS)},
				{"Checked At", formatTime(h.CheckedAt)},
				{"Error", h.Error},
				{"Buffered Bookings (Pending)", h.BufferedPending},
				{"Replayed Bookings (Total)", h.ReplayedTotal},
				{"Buffer File", h.BufferFile},
				{"Last Replay At", formatTime(h.LastReplayAt)},
				{"Buffer Last Error", h.BufferLastError},
				{"Bookings Received / Stored", fmt.Sprintf("%d / %d", h.BookingsReceived, h.BookingsStored)},
				{"Syncs Completed / Failed", fmt.Sprintf("%d / %d", h.SyncsCompleted, h.SyncsFailed)},
			}
			model := tblx.Table{
				Title:   "TimeAccess Database Health",
				Columns: []tblx.Column{tblx.LeftColumn("Metric"), tblx.LeftColumn("Value")},
				Rows:    rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-db-health")
	return cmd
}

func newDBSyncCmd(opts *rootOpts) *cobra.Command {
	return &cobra.Command{
		Use:   "sync",
		Short: "Trigger an immediate TimeAccess provisioning provisioning sync on sekid",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.client().TriggerDBSync(cmd.Context()); err != nil {
				return err
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), "TimeAccess terminal sync completed OK")
			return err
		},
	}
}
