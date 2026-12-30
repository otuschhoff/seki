package main

import (
	"fmt"
	"strings"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/control"
)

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
		Use:   groupConfig,
		Short: "Show TimeAccess DB connection configuration (credentials redacted)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) (control.DBConfigResponse, error) {
				return r.DBConfig(cmd.Context())
			})
			if err != nil {
				return err
			}
			rows := []tblx.Row{
				{labelConfigured, cfg.Configured},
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
			h, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) (control.DBHealthResponse, error) {
				return r.DBHealth(cmd.Context())
			})
			if err != nil {
				return err
			}
			rows := []tblx.Row{
				{labelConfigured, h.Configured},
				{"Reachable", h.Reachable},
				{"Latency (ms)", fmt.Sprintf("%.2f", h.LatencyMS)},
				{"Checked At", formatTime(h.CheckedAt)},
				{labelError, h.Error},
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
			cl := opts.client()
			defer cl.Close()
			if err := cl.TriggerDBSync(cmd.Context()); err != nil {
				return fmt.Errorf("trigger DB sync: %w", err)
			}
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), "TimeAccess terminal sync completed OK"); err != nil {
				return fmt.Errorf("write sync status: %w", err)
			}
			return nil
		},
	}
}
