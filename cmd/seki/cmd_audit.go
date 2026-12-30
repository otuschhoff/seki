package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/control"
)

const (
	defaultShowLimit  = 100
	auditTimestampFmt = "2006-01-02 15:04:05Z"
	bytesPerKiB       = 1 << 10
	bytesPerMiB       = 1 << 20
	bytesPerGiB       = 1 << 30
)

func newAuditCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "audit",
		Short:   "Manage and inspect persistent authorization/config & terminal-event audit trails",
		GroupID: groupTools,
	}
	parent.AddCommand(
		newAuditStatusCmd(opts),
		newAuditConfigCmd(opts),
		newAuditFilesCmd(opts),
		newAuditChangesCmd(opts),
		newAuditBookingsCmd(opts),
		newAuditSQLCmd(opts),
		newAuditBridgeCmd(opts),
	)
	return parent
}

func renderAuditStatus(cmd *cobra.Command, st audit.Status, tf tableFlags) error {
	maxStr := "unlimited"
	if st.MaxBytes > 0 {
		maxStr = fmt.Sprintf("%s (%d B)", formatBytes(st.MaxBytes), st.MaxBytes)
	}
	model := tblx.Table{
		Title:   "Audit Trail Status",
		Columns: []tblx.Column{tblx.LeftColumn("Setting"), tblx.LeftColumn("Value")},
		Rows: []tblx.Row{
			{"Config/Auth Audit Enabled", st.ConfigEnabled},
			{"Terminal Event Audit Enabled", st.TerminalEnabled},
			{"SQL Query Audit Enabled", st.SQLEnabled},
			{"Bridge Audit Enabled", st.BridgeEnabled},
			{"Directory", st.Dir},
			{"Max Storage", maxStr},
			{"Current Usage", fmt.Sprintf("%s (%d B)", formatBytes(st.CurrentBytes), st.CurrentBytes)},
			{"Config Audit Files", st.ConfigFiles},
			{"Terminal Audit Files", st.TerminalFiles},
			{"SQL Audit Files", st.SQLFiles},
			{"Bridge Audit Files", st.BridgeFiles},
			{"Config Entries Recorded", st.ConfigEntries},
			{"Terminal Entries Recorded", st.TerminalEntries},
			{"SQL Entries Recorded", st.SQLEntries},
			{"Bridge Entries Recorded", st.BridgeEntries},
			{"Retired Files", st.RetiredFiles},
		},
	}
	return renderAndExport(cmd, model, tf)
}

func newStatusCmd[T any](
	opts *rootOpts,
	short string,
	exportBase string,
	load func(stateReader, context.Context) (T, error),
	render func(*cobra.Command, T, tableFlags) error,
) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   cmdStatus,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) (T, error) {
				return load(r, cmd.Context())
			})
			if err != nil {
				return err
			}
			return render(cmd, st, tf)
		},
	}
	addTableFlags(cmd, &tf, exportBase)
	return cmd
}

func newAuditStatusCmd(opts *rootOpts) *cobra.Command {
	return newStatusCmd(opts, "Show runtime status of both audit trails", "sekid-audit-status",
		stateReader.AuditStatus, renderAuditStatus)
}

func buildAuditToggleReq(stream string, on bool) (control.AuditConfigRequest, error) {
	var req control.AuditConfigRequest
	switch strings.ToLower(strings.TrimSpace(stream)) {
	case "", "all":
		req.ConfigEnabled = &on
		req.TerminalEnabled = &on
		req.SQLEnabled = &on
		req.BridgeEnabled = &on
	case audit.StreamConfig:
		req.ConfigEnabled = &on
	case audit.StreamTerminal:
		req.TerminalEnabled = &on
	case audit.StreamSQL:
		req.SQLEnabled = &on
	case audit.StreamBridge:
		req.BridgeEnabled = &on
	default:
		return req, fmt.Errorf("invalid --stream %q (want all, config, terminal, sql, bridge)", stream)
	}
	return req, nil
}

type auditConfigFlags struct {
	stream        string
	enable        bool
	disable       bool
	configEnable  bool
	configDisable bool
	termEnable    bool
	termDisable   bool
	sqlEnable     bool
	sqlDisable    bool
	bridgeEnable  bool
	bridgeDisable bool
	maxSize       string
}

func applyBoolToggle(dst **bool, on, off bool, flagPair string) (bool, error) {
	if on && off {
		return false, fmt.Errorf("cannot specify both %s", flagPair)
	}
	if !on && !off {
		return false, nil
	}
	v := on
	*dst = &v
	return true, nil
}

func buildAuditConfigRequest(f auditConfigFlags, maxSizeChanged bool) (control.AuditConfigRequest, error) {
	if f.enable && f.disable {
		return control.AuditConfigRequest{}, errors.New("cannot specify both --enable and --disable")
	}
	var req control.AuditConfigRequest
	changed := false
	if f.enable || f.disable {
		r, err := buildAuditToggleReq(f.stream, f.enable)
		if err != nil {
			return req, err
		}
		req = r
		changed = true
	}
	if ok, err := applyBoolToggle(&req.ConfigEnabled, f.configEnable, f.configDisable, "--config-enable and --config-disable"); err != nil {
		return req, err
	} else if ok {
		changed = true
	}
	if ok, err := applyBoolToggle(&req.TerminalEnabled, f.termEnable, f.termDisable, "--terminal-enable and --terminal-disable"); err != nil {
		return req, err
	} else if ok {
		changed = true
	}
	if ok, err := applyBoolToggle(&req.SQLEnabled, f.sqlEnable, f.sqlDisable, "--sql-enable and --sql-disable"); err != nil {
		return req, err
	} else if ok {
		changed = true
	}
	if ok, err := applyBoolToggle(&req.BridgeEnabled, f.bridgeEnable, f.bridgeDisable, "--bridge-enable and --bridge-disable"); err != nil {
		return req, err
	} else if ok {
		changed = true
	}
	if maxSizeChanged {
		b, err := parseByteSize(f.maxSize)
		if err != nil {
			return req, err
		}
		req.MaxBytes = &b
		changed = true
	}
	if !changed {
		return req, errors.New("specify at least one of --enable, --disable, --config-enable, --config-disable, --terminal-enable, --terminal-disable, --sql-enable, --sql-disable, --bridge-enable, --bridge-disable, or --max-size")
	}
	return req, nil
}

func newAuditConfigCmd(opts *rootOpts) *cobra.Command {
	var (
		f  auditConfigFlags
		tf tableFlags
	)
	cmd := &cobra.Command{
		Use:     groupConfig,
		Aliases: []string{cmdSet},
		Short:   "Configure audit trail streams and storage retention at runtime",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			req, err := buildAuditConfigRequest(f, cmd.Flags().Changed("max-size"))
			if err != nil {
				return err
			}
			cl := opts.client()
			defer cl.Close()
			st, err := cl.SetAuditConfig(cmd.Context(), req)
			if err != nil {
				return fmt.Errorf("set audit config: %w", err)
			}
			return renderAuditStatus(cmd, st, tf)
		},
	}
	cmd.Flags().StringVar(&f.stream, "stream", "all", "Stream targeted by --enable/--disable: all, config, terminal, sql")
	cmd.Flags().BoolVar(&f.enable, "enable", false, "Enable the selected audit stream(s)")
	cmd.Flags().BoolVar(&f.disable, "disable", false, "Disable the selected audit stream(s)")
	cmd.Flags().BoolVar(&f.configEnable, "config-enable", false, "Enable the config/authorization audit stream")
	cmd.Flags().BoolVar(&f.configDisable, "config-disable", false, "Disable the config/authorization audit stream")
	cmd.Flags().BoolVar(&f.termEnable, "terminal-enable", false, "Enable the terminal-event audit stream")
	cmd.Flags().BoolVar(&f.termDisable, "terminal-disable", false, "Disable the terminal-event audit stream")
	cmd.Flags().BoolVar(&f.sqlEnable, "sql-enable", false, "Enable the SQL query execution audit stream")
	cmd.Flags().BoolVar(&f.sqlDisable, "sql-disable", false, "Disable the SQL query execution audit stream")
	cmd.Flags().BoolVar(&f.bridgeEnable, "bridge-enable", false, "Enable the LegacyBridge interaction audit stream (Helper XML, TCP :3005 push, file parse)")
	cmd.Flags().BoolVar(&f.bridgeDisable, "bridge-disable", false, "Disable the LegacyBridge interaction audit stream")
	cmd.Flags().StringVar(&f.maxSize, "max-size", "", "Max combined storage cap (e.g. 512MB, 1GB, or 0 for unlimited)")
	addTableFlags(cmd, &tf, "sekid-audit-status")
	return cmd
}

func newAuditFilesCmd(opts *rootOpts) *cobra.Command {
	var (
		stream string
		tf     tableFlags
	)
	cmd := &cobra.Command{
		Use:     "files",
		Aliases: []string{cmdList, "ls"},
		Short:   "List persistent daily audit NDJSON files",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			filter := stream
			if strings.EqualFold(filter, "all") {
				filter = ""
			}
			files, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]audit.FileInfo, error) {
				return r.AuditFiles(cmd.Context(), filter)
			})
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(files))
			for _, f := range files {
				rows = append(rows, tblx.Row{
					f.Stream,
					f.Name,
					formatBytes(f.SizeBytes),
					f.SizeBytes,
					f.ModifiedAt.UTC().Format(isoDateTimeFmt) + "Z",
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("Audit Trail Files (%d)", len(files)),
				Columns: []tblx.Column{
					tblx.LeftColumn("Stream"),
					tblx.LeftColumn("File"),
					tblx.RightColumn("Size"),
					tblx.RightColumn("Bytes"),
					tblx.LeftColumn("ModifiedUTC"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVar(&stream, "stream", "all", "Filter by stream: all, config, terminal, sql")
	addTableFlags(cmd, &tf, "sekid-audit-files")
	return cmd
}

type auditQuerySpec[T any] struct {
	use         string
	short       string
	titlePrefix string
	fileHelp    string
	termHelp    string
	typeHelp    string
	baseName    string
	extraCols   []tblx.Column
	load        func(stateReader, context.Context, string, int, string, string, string) ([]T, error)
	toRow       func(T) tblx.Row
}

func newAuditQueryCmd[T any](opts *rootOpts, spec auditQuerySpec[T]) *cobra.Command {
	var (
		fileName   string
		limit      int
		terminal   string
		badge      string
		typeFilter string
		tf         tableFlags
	)
	const baseColCount = 4
	cols := make([]tblx.Column, 0, baseColCount+len(spec.extraCols))
	cols = append(cols,
		tblx.LeftColumn("TimestampUTC"),
		tblx.LeftColumn("Terminal"),
		tblx.LeftColumn("Addr"),
		tblx.LeftColumn("Badge"),
	)
	cols = append(cols, spec.extraCols...)

	cmd := &cobra.Command{
		Use:   spec.use,
		Short: spec.short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			entries, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]T, error) {
				return spec.load(r, cmd.Context(), fileName, limit, terminal, badge, typeFilter)
			})
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(entries))
			for _, e := range entries {
				rows = append(rows, spec.toRow(e))
			}
			return renderAndExport(cmd, tblx.Table{
				Title:   fmt.Sprintf("%s (%d)", spec.titlePrefix, len(entries)),
				Columns: cols,
				Rows:    rows,
			}, tf)
		},
	}
	cmd.Flags().StringVar(&fileName, "file", "", spec.fileHelp)
	cmd.Flags().IntVarP(&limit, "limit", "n", defaultShowLimit, "Maximum number of entries to show")
	cmd.Flags().StringVar(&terminal, "terminal", "", spec.termHelp)
	cmd.Flags().StringVar(&badge, "badge", "", "Filter by badge ID")
	cmd.Flags().StringVar(&typeFilter, "type", "", spec.typeHelp)
	addTableFlags(cmd, &tf, spec.baseName)
	return cmd
}

func configAuditRow(e audit.ConfigEntry) tblx.Row {
	return tblx.Row{
		e.Timestamp.UTC().Format(auditTimestampFmt),
		e.TerminalID, e.Address, e.Badge, e.ChangeType, e.Details, e.AckStatus, e.Error,
	}
}

func terminalAuditRow(e audit.TerminalEntry) tblx.Row {
	return tblx.Row{
		e.Timestamp.UTC().Format(auditTimestampFmt),
		e.TerminalID, e.Address, e.Badge, e.EventType, e.Code, e.Seq, e.Raw,
	}
}

func newAuditChangesCmd(opts *rootOpts) *cobra.Command {
	return newAuditQueryCmd(opts, auditQuerySpec[audit.ConfigEntry]{
		use:         "changes",
		short:       "Show authorization & configuration changes sent to terminals (badge auth/revoke, rules, DST, mode)",
		titlePrefix: "Authorization & Config Audit",
		fileHelp:    "Specific config audit file name",
		termHelp:    "Filter by terminal ID, name, or TermProto address",
		typeHelp:    "Filter by change type (e.g. badge_authorize, badge_revoke, access_rule)",
		baseName:    "sekid-audit-changes",
		extraCols:   []tblx.Column{tblx.LeftColumn("ChangeType"), tblx.LeftColumn("Details"), tblx.LeftColumn("Ack"), tblx.LeftColumn("Error")},
		load:        stateReader.AuditConfigEntries,
		toRow:       configAuditRow,
	})
}

func newAuditBookingsCmd(opts *rootOpts) *cobra.Command {
	return newAuditQueryCmd(opts, auditQuerySpec[audit.TerminalEntry]{
		use:         "bookings",
		short:       "Show terminal-originated swipes, timelogs, and events",
		titlePrefix: "Terminal-Originated Event Audit",
		fileHelp:    "Specific terminal audit file name",
		termHelp:    "Filter by terminal ID, IP, or TermProto address",
		typeHelp:    "Filter by event type (e.g. time_booking, access_booking, status)",
		baseName:    "sekid-audit-bookings",
		extraCols:   []tblx.Column{tblx.LeftColumn("EventType"), tblx.LeftColumn("Code"), tblx.RightColumn("Seq"), tblx.LeftColumn("Raw")},
		load:        stateReader.AuditTerminalEntries,
		toRow:       terminalAuditRow,
	})
}

func newAuditSQLCmd(opts *rootOpts) *cobra.Command {
	var (
		fileName   string
		limit      int
		opFilter   string
		errorsOnly bool
		tf         tableFlags
	)
	cmd := &cobra.Command{
		Use:     "sql",
		Aliases: []string{"queries"},
		Short:   "Show SQL query execution audit entries (parameterized statements, durations, rows, errors)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			entries, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]audit.SQLEntry, error) {
				return r.AuditSQLEntries(cmd.Context(), fileName, limit, opFilter, errorsOnly)
			})
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(entries))
			for _, e := range entries {
				rows = append(rows, tblx.Row{
					e.Timestamp.UTC().Format(auditTimestampFmt),
					e.Op,
					fmt.Sprintf("%.2f ms", e.DurationMs),
					e.Rows,
					e.Error,
					e.Query,
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("SQL Query Audit (%d)", len(entries)),
				Columns: []tblx.Column{
					tblx.LeftColumn("TimestampUTC"),
					tblx.LeftColumn("Operation"),
					tblx.RightColumn("Duration"),
					tblx.RightColumn("Rows"),
					tblx.LeftColumn("Error"),
					tblx.LeftColumn("Query"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVar(&fileName, "file", "", "Specific SQL audit file name (sql-YYYY-MM-DD.ndjson)")
	cmd.Flags().IntVarP(&limit, "limit", "n", defaultShowLimit, "Maximum number of entries to show")
	cmd.Flags().StringVar(&opFilter, "op", "", "Filter by SQL operation name (e.g. InsertBooking, PollAndClearFlag)")
	cmd.Flags().BoolVar(&errorsOnly, "errors-only", false, "Only show failed SQL statements")
	addTableFlags(cmd, &tf, "sekid-audit-sql")
	return cmd
}

func newAuditBridgeCmd(opts *rootOpts) *cobra.Command {
	var (
		fileName      string
		limit         int
		channelFilter string
		errorsOnly    bool
		tf            tableFlags
	)
	cmd := &cobra.Command{
		Use:     "bridge",
		Aliases: []string{"helper", "onlinedienst"},
		Short:   "Show LegacyBridge interaction audit entries (Helper XML :3001, TCP :3005 push, staging file parses)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			entries, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]audit.BridgeEntry, error) {
				return r.AuditBridgeEntries(cmd.Context(), fileName, limit, channelFilter, errorsOnly)
			})
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(entries))
			for _, e := range entries {
				rows = append(rows, tblx.Row{
					e.Timestamp.UTC().Format(auditTimestampFmt),
					e.Channel,
					e.Direction,
					e.Peer,
					e.Command,
					e.Status,
					fmt.Sprintf("%.2f ms", e.DurationMs),
					e.File,
					e.Records,
					e.Error,
					e.Payload,
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("LegacyBridge Interaction Audit (%d)", len(entries)),
				Columns: []tblx.Column{
					tblx.LeftColumn("TimestampUTC"),
					tblx.LeftColumn("Channel"),
					tblx.LeftColumn("Dir"),
					tblx.LeftColumn("Peer"),
					tblx.LeftColumn("Command"),
					tblx.LeftColumn("Status"),
					tblx.RightColumn("Duration"),
					tblx.LeftColumn("File"),
					tblx.RightColumn("Records"),
					tblx.LeftColumn("Error"),
					tblx.LeftColumn("Payload"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVar(&fileName, "file", "", "Specific bridge audit file name (bridge-YYYY-MM-DD.ndjson)")
	cmd.Flags().IntVarP(&limit, "limit", "n", defaultShowLimit, "Maximum number of entries to show")
	cmd.Flags().StringVar(&channelFilter, "channel", "", "Filter by channel: helper_xml, booking_push, file_parse")
	cmd.Flags().BoolVar(&errorsOnly, "errors-only", false, "Only show errors, NACKs, or rejected peers")
	addTableFlags(cmd, &tf, "sekid-audit-bridge")
	return cmd
}

// parseByteSize parses human-readable byte sizes such as "64KB", "256MB", "1GB", or raw integers.
func parseByteSize(s string) (int64, error) {
	raw := strings.ToUpper(strings.TrimSpace(s))
	if raw == "" {
		return 0, errors.New("empty byte size")
	}
	mult := int64(1)
	suffixes := []struct {
		sfx string
		mul int64
	}{
		{"GIB", bytesPerGiB},
		{"GB", bytesPerGiB},
		{"G", bytesPerGiB},
		{"MIB", bytesPerMiB},
		{"MB", bytesPerMiB},
		{"M", bytesPerMiB},
		{"KIB", bytesPerKiB},
		{"KB", bytesPerKiB},
		{"K", bytesPerKiB},
		{"B", 1},
	}
	for _, item := range suffixes {
		if trimmed, ok := strings.CutSuffix(raw, item.sfx); ok {
			raw = strings.TrimSpace(trimmed)
			mult = item.mul
			break
		}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid byte size %q", s)
	}
	if mult > 1 && n > math.MaxInt64/mult {
		return 0, fmt.Errorf("byte size %q overflows int64", s)
	}
	return n * mult, nil
}

func formatBytes(b int64) string {
	switch {
	case b >= bytesPerGiB:
		return fmt.Sprintf("%.2f GiB", float64(b)/float64(bytesPerGiB))
	case b >= bytesPerMiB:
		return fmt.Sprintf("%.2f MiB", float64(b)/float64(bytesPerMiB))
	case b >= bytesPerKiB:
		return fmt.Sprintf("%.2f KiB", float64(b)/float64(bytesPerKiB))
	default:
		return fmt.Sprintf("%d B", b)
	}
}
