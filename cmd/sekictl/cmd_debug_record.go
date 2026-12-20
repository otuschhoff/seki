package main

import (
	"errors"
	"fmt"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/recorder"
)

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
