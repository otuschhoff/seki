package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/recorder"
)

const defaultShowLimit = 100

func newRecordCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "record",
		Aliases: []string{"rec"},
		Short:   "Manage and inspect rotating raw UDP I/O recordings for post-mortem / replay",
	}
	parent.AddCommand(
		newRecordStatusCmd(opts),
		newRecordConfigCmd(opts),
		newRecordFilesCmd(opts),
		newRecordShowCmd(opts),
	)
	return parent
}

func renderRecordStatus(cmd *cobra.Command, st recorder.Status, tf tableFlags) error {
	model := tblx.Table{
		Title:   "Raw I/O Recorder Status",
		Columns: []tblx.Column{tblx.LeftColumn("Setting"), tblx.LeftColumn("Value")},
		Rows: []tblx.Row{
			{"Enabled", st.Enabled},
			{"Directory", st.Dir},
			{"Max Storage", fmt.Sprintf("%s (%d B)", formatBytes(st.MaxBytes), st.MaxBytes)},
			{"Segment Size", fmt.Sprintf("%s (%d B)", formatBytes(st.SegmentBytes), st.SegmentBytes)},
			{"Current Usage", fmt.Sprintf("%s (%d B)", formatBytes(st.CurrentBytes), st.CurrentBytes)},
			{"Segment Files", st.FileCount},
			{"Entries Recorded", st.EntriesRecorded},
			{"Retired Files", st.RetiredFiles},
		},
	}
	return renderAndExport(cmd, model, tf)
}

func newRecordStatusCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show raw I/O recorder status and storage usage",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) (recorder.Status, error) {
				return r.RecordingStatus(cmd.Context())
			})
			if err != nil {
				return err
			}
			return renderRecordStatus(cmd, st, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-record-status")
	return cmd
}

func newRecordConfigCmd(opts *rootOpts) *cobra.Command {
	var (
		enable  bool
		disable bool
		maxSize string
		tf      tableFlags
	)
	cmd := &cobra.Command{
		Use:     "config",
		Aliases: []string{"set"},
		Short:   "Configure raw UDP I/O recording at runtime (enable/disable, max storage)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if enable && disable {
				return errors.New("cannot specify both --enable and --disable")
			}
			var req control.RecordingConfigRequest
			changed := false
			if enable {
				on := true
				req.Enabled = &on
				changed = true
			}
			if disable {
				off := false
				req.Enabled = &off
				changed = true
			}
			if cmd.Flags().Changed("max-size") {
				b, err := parseByteSize(maxSize)
				if err != nil {
					return err
				}
				req.MaxBytes = &b
				changed = true
			}
			if !changed {
				return errors.New("specify at least one of --enable, --disable, or --max-size")
			}
			cl := opts.client()
			defer cl.Close()
			st, err := cl.SetRecordingConfig(cmd.Context(), req)
			if err != nil {
				return err
			}
			return renderRecordStatus(cmd, st, tf)
		},
	}
	cmd.Flags().BoolVar(&enable, "enable", false, "Enable raw UDP I/O recording")
	cmd.Flags().BoolVar(&disable, "disable", false, "Disable raw UDP I/O recording")
	cmd.Flags().StringVar(&maxSize, "max-size", "", "Max storage cap (e.g. 100MB, 1GB, 512KB)")
	addTableFlags(cmd, &tf, "sekid-record-status")
	return cmd
}

func newRecordFilesCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:     "files",
		Aliases: []string{"list", "ls"},
		Short:   "List rotated raw I/O recording segment files",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			files, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]recorder.FileInfo, error) {
				return r.RecordingFiles(cmd.Context())
			})
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(files))
			for _, f := range files {
				rows = append(rows, tblx.Row{
					f.Name,
					formatBytes(f.SizeBytes),
					f.SizeBytes,
					f.ModifiedAt.UTC().Format(isoDateTimeFmt) + "Z",
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("Raw I/O Recording Files (%d)", len(files)),
				Columns: []tblx.Column{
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
	addTableFlags(cmd, &tf, "sekid-record-files")
	return cmd
}

func newRecordShowCmd(opts *rootOpts) *cobra.Command {
	var (
		fileName  string
		limit     int
		dirFilter string
		tf        tableFlags
	)
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Display recorded raw UDP I/O entries (newest first by default)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			entries, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]recorder.Entry, error) {
				return r.RecordingEntries(cmd.Context(), fileName, limit, dirFilter)
			})
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(entries))
			for _, e := range entries {
				rows = append(rows, tblx.Row{
					e.Timestamp.UTC().Format("2006-01-02 15:04:05.000Z"),
					e.Direction,
					e.Peer,
					fmt.Sprintf("0x%04x", e.BlockType),
					e.Seq,
					e.Len,
					e.RawHex,
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("Raw I/O Entries (%d)", len(entries)),
				Columns: []tblx.Column{
					tblx.LeftColumn("TimestampUTC"),
					tblx.LeftColumn("Dir"),
					tblx.LeftColumn("Peer"),
					tblx.LeftColumn("BlockType"),
					tblx.RightColumn("Seq"),
					tblx.RightColumn("Len"),
					tblx.LeftColumn("RawHex"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().StringVar(&fileName, "file", "", "Specific recording segment file name (empty = latest segments)")
	cmd.Flags().IntVarP(&limit, "limit", "n", defaultShowLimit, "Maximum number of entries to show")
	cmd.Flags().StringVar(&dirFilter, "dir", "", "Filter by direction: rx or tx")
	addTableFlags(cmd, &tf, "sekid-record-entries")
	return cmd
}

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
			{"Directory", st.Dir},
			{"Max Storage", maxStr},
			{"Current Usage", fmt.Sprintf("%s (%d B)", formatBytes(st.CurrentBytes), st.CurrentBytes)},
			{"Config Audit Files", st.ConfigFiles},
			{"Terminal Audit Files", st.TerminalFiles},
			{"Config Entries Recorded", st.ConfigEntries},
			{"Terminal Entries Recorded", st.TerminalEntries},
			{"Retired Files", st.RetiredFiles},
		},
	}
	return renderAndExport(cmd, model, tf)
}

func newAuditStatusCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show runtime status of both audit trails",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) (audit.Status, error) {
				return r.AuditStatus(cmd.Context())
			})
			if err != nil {
				return err
			}
			return renderAuditStatus(cmd, st, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-audit-status")
	return cmd
}

func buildAuditToggleReq(stream string, on bool) (control.AuditConfigRequest, error) {
	var req control.AuditConfigRequest
	switch strings.ToLower(strings.TrimSpace(stream)) {
	case "", "all":
		req.ConfigEnabled = &on
		req.TerminalEnabled = &on
	case audit.StreamConfig:
		req.ConfigEnabled = &on
	case audit.StreamTerminal:
		req.TerminalEnabled = &on
	default:
		return req, fmt.Errorf("invalid --stream %q (want all, config, terminal)", stream)
	}
	return req, nil
}

func newAuditConfigCmd(opts *rootOpts) *cobra.Command {
	var (
		stream        string
		enable        bool
		disable       bool
		configEnable  bool
		configDisable bool
		termEnable    bool
		termDisable   bool
		maxSize       string
		tf            tableFlags
	)
	cmd := &cobra.Command{
		Use:     "config",
		Aliases: []string{"set"},
		Short:   "Configure audit trail streams and storage retention at runtime",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if enable && disable {
				return errors.New("cannot specify both --enable and --disable")
			}
			if configEnable && configDisable {
				return errors.New("cannot specify both --config-enable and --config-disable")
			}
			if termEnable && termDisable {
				return errors.New("cannot specify both --terminal-enable and --terminal-disable")
			}
			var req control.AuditConfigRequest
			changed := false
			if enable || disable {
				r, err := buildAuditToggleReq(stream, enable)
				if err != nil {
					return err
				}
				req = r
				changed = true
			}
			if configEnable {
				on := true
				req.ConfigEnabled = &on
				changed = true
			}
			if configDisable {
				off := false
				req.ConfigEnabled = &off
				changed = true
			}
			if termEnable {
				on := true
				req.TerminalEnabled = &on
				changed = true
			}
			if termDisable {
				off := false
				req.TerminalEnabled = &off
				changed = true
			}
			if cmd.Flags().Changed("max-size") {
				b, err := parseByteSize(maxSize)
				if err != nil {
					return err
				}
				req.MaxBytes = &b
				changed = true
			}
			if !changed {
				return errors.New("specify at least one of --enable, --disable, --config-enable, --config-disable, --terminal-enable, --terminal-disable, or --max-size")
			}
			cl := opts.client()
			defer cl.Close()
			st, err := cl.SetAuditConfig(cmd.Context(), req)
			if err != nil {
				return err
			}
			return renderAuditStatus(cmd, st, tf)
		},
	}
	cmd.Flags().StringVar(&stream, "stream", "all", "Stream targeted by --enable/--disable: all, config, terminal")
	cmd.Flags().BoolVar(&enable, "enable", false, "Enable the selected audit stream(s)")
	cmd.Flags().BoolVar(&disable, "disable", false, "Disable the selected audit stream(s)")
	cmd.Flags().BoolVar(&configEnable, "config-enable", false, "Enable the config/authorization audit stream")
	cmd.Flags().BoolVar(&configDisable, "config-disable", false, "Disable the config/authorization audit stream")
	cmd.Flags().BoolVar(&termEnable, "terminal-enable", false, "Enable the terminal-event audit stream")
	cmd.Flags().BoolVar(&termDisable, "terminal-disable", false, "Disable the terminal-event audit stream")
	cmd.Flags().StringVar(&maxSize, "max-size", "", "Max combined storage cap (e.g. 512MB, 1GB, or 0 for unlimited)")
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
		Aliases: []string{"list", "ls"},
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
	cmd.Flags().StringVar(&stream, "stream", "all", "Filter by stream: all, config, terminal")
	addTableFlags(cmd, &tf, "sekid-audit-files")
	return cmd
}

func newAuditChangesCmd(opts *rootOpts) *cobra.Command {
	var (
		fileName   string
		limit      int
		terminal   string
		badge      string
		typeFilter string
		tf         tableFlags
	)
	cmd := &cobra.Command{
		Use:   "changes",
		Short: "Show authorization & configuration changes sent to terminals (badge auth/revoke, rules, DST, mode)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return showConfigAudit(cmd, opts, fileName, limit, terminal, badge, typeFilter, tf)
		},
	}
	cmd.Flags().StringVar(&fileName, "file", "", "Specific config audit file name")
	cmd.Flags().IntVarP(&limit, "limit", "n", defaultShowLimit, "Maximum number of entries to show")
	cmd.Flags().StringVar(&terminal, "terminal", "", "Filter by terminal ID, name, or TermProto address")
	cmd.Flags().StringVar(&badge, "badge", "", "Filter by badge ID")
	cmd.Flags().StringVar(&typeFilter, "type", "", "Filter by change type (e.g. badge_authorize, badge_revoke, access_rule)")
	addTableFlags(cmd, &tf, "sekid-audit-changes")
	return cmd
}

func newAuditBookingsCmd(opts *rootOpts) *cobra.Command {
	var (
		fileName   string
		limit      int
		terminal   string
		badge      string
		typeFilter string
		tf         tableFlags
	)
	cmd := &cobra.Command{
		Use:   "bookings",
		Short: "Show terminal-originated swipes, timelogs, and events",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return showTerminalAudit(cmd, opts, fileName, limit, terminal, badge, typeFilter, tf)
		},
	}
	cmd.Flags().StringVar(&fileName, "file", "", "Specific terminal audit file name")
	cmd.Flags().IntVarP(&limit, "limit", "n", defaultShowLimit, "Maximum number of entries to show")
	cmd.Flags().StringVar(&terminal, "terminal", "", "Filter by terminal ID, IP, or TermProto address")
	cmd.Flags().StringVar(&badge, "badge", "", "Filter by badge ID")
	cmd.Flags().StringVar(&typeFilter, "type", "", "Filter by event type (e.g. time_booking, access_booking, status)")
	addTableFlags(cmd, &tf, "sekid-audit-bookings")
	return cmd
}

func showConfigAudit(cmd *cobra.Command, opts *rootOpts, fileName string, limit int, terminal, badge, changeType string, tf tableFlags) error {
	entries, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]audit.ConfigEntry, error) {
		return r.AuditConfigEntries(cmd.Context(), fileName, limit, terminal, badge, changeType)
	})
	if err != nil {
		return err
	}
	rows := make([]tblx.Row, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, tblx.Row{
			e.Timestamp.UTC().Format("2006-01-02 15:04:05Z"),
			e.TerminalID,
			e.Address,
			e.Badge,
			e.ChangeType,
			e.Details,
			e.AckStatus,
			e.Error,
		})
	}
	model := tblx.Table{
		Title: fmt.Sprintf("Authorization & Config Audit (%d)", len(entries)),
		Columns: []tblx.Column{
			tblx.LeftColumn("TimestampUTC"),
			tblx.LeftColumn("Terminal"),
			tblx.LeftColumn("Addr"),
			tblx.LeftColumn("Badge"),
			tblx.LeftColumn("ChangeType"),
			tblx.LeftColumn("Details"),
			tblx.LeftColumn("Ack"),
			tblx.LeftColumn("Error"),
		},
		Rows: rows,
	}
	return renderAndExport(cmd, model, tf)
}

func showTerminalAudit(cmd *cobra.Command, opts *rootOpts, fileName string, limit int, terminal, badge, eventType string, tf tableFlags) error {
	entries, _, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) ([]audit.TerminalEntry, error) {
		return r.AuditTerminalEntries(cmd.Context(), fileName, limit, terminal, badge, eventType)
	})
	if err != nil {
		return err
	}
	rows := make([]tblx.Row, 0, len(entries))
	for _, e := range entries {
		rows = append(rows, tblx.Row{
			e.Timestamp.UTC().Format("2006-01-02 15:04:05Z"),
			e.TerminalID,
			e.Address,
			e.Badge,
			e.EventType,
			e.Code,
			e.Seq,
			e.Raw,
		})
	}
	model := tblx.Table{
		Title: fmt.Sprintf("Terminal-Originated Event Audit (%d)", len(entries)),
		Columns: []tblx.Column{
			tblx.LeftColumn("TimestampUTC"),
			tblx.LeftColumn("Terminal"),
			tblx.LeftColumn("Addr"),
			tblx.LeftColumn("Badge"),
			tblx.LeftColumn("EventType"),
			tblx.LeftColumn("Code"),
			tblx.RightColumn("Seq"),
			tblx.LeftColumn("Raw"),
		},
		Rows: rows,
	}
	return renderAndExport(cmd, model, tf)
}

// parseByteSize parses human-readable byte sizes such as "64KB", "256MB", "1GB", or raw integers.
func parseByteSize(s string) (int64, error) {
	raw := strings.ToUpper(strings.TrimSpace(s))
	if raw == "" {
		return 0, fmt.Errorf("empty byte size")
	}
	mult := int64(1)
	suffixes := []struct {
		sfx string
		mul int64
	}{
		{"GIB", 1 << 30},
		{"GB", 1 << 30},
		{"G", 1 << 30},
		{"MIB", 1 << 20},
		{"MB", 1 << 20},
		{"M", 1 << 20},
		{"KIB", 1 << 10},
		{"KB", 1 << 10},
		{"K", 1 << 10},
		{"B", 1},
	}
	for _, item := range suffixes {
		if strings.HasSuffix(raw, item.sfx) {
			raw = strings.TrimSpace(strings.TrimSuffix(raw, item.sfx))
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
	case b >= 1<<30:
		return fmt.Sprintf("%.2f GiB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.2f MiB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.2f KiB", float64(b)/(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}
