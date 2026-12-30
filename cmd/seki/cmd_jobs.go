package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/adapters/timeaccess/engine"
)

const defaultJobsHistoryLimit = 25

func newJobsCmd(opts *rootOpts) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "jobs",
		Short:   "Inspect, enable/disable, configure, and trigger modular TimeEngine components",
		GroupID: groupDB,
	}
	cmd.AddCommand(
		newJobsListCmd(opts),
		newJobsToggleCmd(opts, true),
		newJobsToggleCmd(opts, false),
		newJobsConfigCmd(opts),
		newJobsRunCmd(opts),
		newJobsHistoryCmd(opts),
	)
	return cmd
}

func newJobsListCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:     cmdList,
		Aliases: []string{"ls"},
		Short:   "List all modular TimeEngine components and their live status",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cl := opts.client()
			defer cl.Close()
			jobs, err := cl.Jobs(cmd.Context())
			if err != nil {
				return fmt.Errorf("list jobs: %w", err)
			}
			rows := make([]tblx.Row, 0, len(jobs))
			for _, j := range jobs {
				state := "off"
				if j.Enabled {
					state = "enabled"
				}
				if j.Running {
					state = "running"
				}
				if j.DryRun {
					state += " (dry-run)"
				}
				rows = append(rows, tblx.Row{
					j.ID,
					state,
					j.ScheduleDesc,
					j.LastStatus,
					fmt.Sprintf("%d/%d", j.RunsTotal, j.RunsFailed),
					j.ItemsTotal,
					j.LastSummary,
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("TimeEngine Components (%d)", len(jobs)),
				Columns: []tblx.Column{
					tblx.LeftColumn("ID"),
					tblx.LeftColumn("State"),
					tblx.LeftColumn("Schedule"),
					tblx.LeftColumn("Last"),
					tblx.RightColumn("Runs/Err"),
					tblx.RightColumn("Items"),
					tblx.LeftColumn("Summary"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	addTableFlags(cmd, &tf, "sekid-jobs")
	return cmd
}

func newJobsToggleCmd(opts *rootOpts, enable bool) *cobra.Command {
	use := "disable <component-id>"
	short := "Disable a modular TimeEngine component"
	if enable {
		use = "enable <component-id>"
		short = "Enable a modular TimeEngine component"
	}
	var dryRun bool
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl := opts.client()
			defer cl.Close()
			upd := engine.JobConfigUpdate{Enabled: &enable}
			if cmd.Flags().Changed("dry-run") {
				upd.DryRun = &dryRun
			}
			st, err := cl.SetJobConfig(cmd.Context(), args[0], upd)
			if err != nil {
				return fmt.Errorf("update job %s: %w", args[0], err)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s: enabled=%v dry_run=%v schedule=%q\n", st.ID, st.Enabled, st.DryRun, st.ScheduleDesc)
			if err != nil {
				return fmt.Errorf("write output: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Set dry-run (shadow) mode alongside enable/disable")
	return cmd
}

func newJobsConfigCmd(opts *rootOpts) *cobra.Command {
	var (
		dryRun      bool
		interval    string
		windowStart string
		windowEnd   string
		weekdays    string
		dailyTimes  string
		logLevel    string
	)
	cmd := &cobra.Command{
		Use:   "config <component-id>",
		Short: "Update a TimeEngine component's dry-run mode, schedule, or log level",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl := opts.client()
			defer cl.Close()
			var upd engine.JobConfigUpdate
			if cmd.Flags().Changed("dry-run") {
				upd.DryRun = &dryRun
			}
			if cmd.Flags().Changed("interval") {
				upd.Interval = &interval
			}
			if cmd.Flags().Changed("window-start") {
				upd.WindowStart = &windowStart
			}
			if cmd.Flags().Changed("window-end") {
				upd.WindowEnd = &windowEnd
			}
			if cmd.Flags().Changed("weekdays") {
				upd.Weekdays = splitCSVFlags(weekdays)
			}
			if cmd.Flags().Changed("daily-times") {
				upd.DailyTimes = splitCSVFlags(dailyTimes)
			}
			if cmd.Flags().Changed("log-level") {
				upd.LogLevel = &logLevel
			}
			st, err := cl.SetJobConfig(cmd.Context(), args[0], upd)
			if err != nil {
				return fmt.Errorf("configure job %s: %w", args[0], err)
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			if err := enc.Encode(st); err != nil {
				return fmt.Errorf("encode job status: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Enable or disable dry-run shadow mode")
	cmd.Flags().StringVar(&interval, "interval", "", "Polling interval (e.g. 2s, 5m, 30m)")
	cmd.Flags().StringVar(&windowStart, "window-start", "", "Active window start HH:MM")
	cmd.Flags().StringVar(&windowEnd, "window-end", "", "Active window end HH:MM")
	cmd.Flags().StringVar(&weekdays, "weekdays", "", "Comma-separated weekdays (e.g. Mon,Tue,Wed,Thu,Fri)")
	cmd.Flags().StringVar(&dailyTimes, "daily-times", "", "Comma-separated daily HH:MM triggers (e.g. 00:12)")
	cmd.Flags().StringVar(&logLevel, "log-level", "", "Per-component slog level (debug, info, warn, error)")
	return cmd
}

func newJobsRunCmd(opts *rootOpts) *cobra.Command {
	var dryRun bool
	cmd := &cobra.Command{
		Use:   "run <component-id>",
		Short: "Manually trigger a TimeEngine component immediately",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl := opts.client()
			defer cl.Close()
			var override *bool
			if cmd.Flags().Changed("dry-run") {
				override = &dryRun
			}
			run, err := cl.TriggerJob(cmd.Context(), args[0], override)
			if err != nil {
				return fmt.Errorf("trigger job %s: %w", args[0], err)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s [%s] dry_run=%v items=%d duration=%.2fms summary=%s\n",
				run.Component, run.Status, run.DryRun, run.Items, run.DurationMs, run.Summary)
			if err != nil {
				return fmt.Errorf("write output: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Override dry-run mode for this single manual run")
	return cmd
}

func newJobsHistoryCmd(opts *rootOpts) *cobra.Command {
	var (
		limit int
		tf    tableFlags
	)
	cmd := &cobra.Command{
		Use:   "history <component-id>",
		Short: "Show dedicated execution history for a TimeEngine component",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cl := opts.client()
			defer cl.Close()
			runs, err := cl.JobRuns(cmd.Context(), args[0], limit)
			if err != nil {
				return fmt.Errorf("job history %s: %w", args[0], err)
			}
			rows := make([]tblx.Row, 0, len(runs))
			for _, r := range runs {
				detail := r.Summary
				if r.Error != "" {
					detail = r.Error
				}
				rows = append(rows, tblx.Row{
					r.StartedUTC,
					r.Trigger,
					r.DryRun,
					r.Status,
					fmt.Sprintf("%.2f ms", r.DurationMs),
					r.Items,
					detail,
				})
			}
			model := tblx.Table{
				Title: fmt.Sprintf("Run History: %s (%d)", args[0], len(runs)),
				Columns: []tblx.Column{
					tblx.LeftColumn("StartedUTC"),
					tblx.LeftColumn("Trigger"),
					tblx.LeftColumn("DryRun"),
					tblx.LeftColumn("Status"),
					tblx.RightColumn("Duration"),
					tblx.RightColumn("Items"),
					tblx.LeftColumn("Summary / Error"),
				},
				Rows: rows,
			}
			return renderAndExport(cmd, model, tf)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", defaultJobsHistoryLimit, "Maximum number of recent runs to return")
	addTableFlags(cmd, &tf, "sekid-job-history")
	return cmd
}

func splitCSVFlags(s string) []string {
	if strings.TrimSpace(s) == "" {
		return []string{}
	}
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
