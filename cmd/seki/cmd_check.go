package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/influx"
)

const (
	checkStatusOK        = "OK"
	checkStatusFail      = "FAIL"
	checkStatusSkip      = "SKIP"
	checkStatusDisabled  = "DISABLED"
	checkStatusPassiveOK = "PASSIVE-OK"
)

func newCheckCmd(opts *rootOpts) *cobra.Command {
	parent := &cobra.Command{
		Use:     "check",
		Short:   "Run readiness and health verification checks (preflight, daemon, terminal, db, influx)",
		GroupID: groupTools,
	}
	parent.AddCommand(
		newCheckPreflightCmd(opts),
		newCheckDaemonCmd(opts),
		newCheckTerminalCmd(opts),
		newCheckDBCmd(opts),
		newCheckInfluxCmd(opts),
	)
	return parent
}

func newCheckDaemonCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:     groupDaemon,
		Aliases: []string{"ping", "d"},
		Short:   "Ping sekid over its local control socket / named pipe",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cl := opts.client()
			defer cl.Close()
			resp, err := cl.Ping(cmd.Context())
			if err != nil {
				return fmt.Errorf("ping sekid: %w", err)
			}
			model := tblx.Table{
				Title:   "sekid Status",
				Columns: []tblx.Column{tblx.LeftColumn("Field"), tblx.LeftColumn("Value")},
				Rows: []tblx.Row{
					{labelStatus, resp.Status},
					{"Endpoint", cl.Endpoint()},
					{"Version", resp.Version},
					{"PID", resp.PID},
					{"Platform", resp.OS + "/" + resp.Arch},
					{"Client/Stream", resp.ClientName + "/" + resp.StreamName},
					{"Terminal Mode", resp.TerminalMode},
					{"Read-Only", resp.ReadOnly},
					{"Pending Changes", resp.PendingChanges},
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

func formatTerminalProbeRow(r control.TerminalProbeResult, useT8 bool) (tblx.Row, bool) {
	status := checkStatusOK
	failed := false
	switch {
	case r.Disabled:
		status = checkStatusDisabled
	case !r.Reachable:
		status = checkStatusFail
		failed = true
	case r.ReadOnly && useT8:
		status = checkStatusPassiveOK
	}
	ackStr := ""
	if r.AckStatus != 0 {
		ackStr = fmt.Sprintf("0x%04x", r.AckStatus)
	}
	icmpStr := "-"
	if r.ICMPReachable != nil {
		if *r.ICMPReachable {
			icmpStr = fmt.Sprintf("OK (%.1f ms)", r.ICMPLatencyMS)
		} else {
			icmpStr = checkStatusFail
		}
	}
	return tblx.Row{
		r.TerminalID,
		r.Address,
		r.Name,
		r.IP,
		status,
		icmpStr,
		fmt.Sprintf("%.2f ms", r.LatencyMS),
		ackStr,
		r.ProgramNumber,
		formatTime(r.LastSeen),
		r.Error,
	}, failed
}

func newCheckTerminalCmd(opts *rootOpts) *cobra.Command {
	var (
		tf      tableFlags
		useICMP bool
		useT8   bool
	)
	cmd := &cobra.Command{
		Use:     "terminal [id]",
		Aliases: []string{"term", "t", "ping"},
		Short:   "Probe terminal reachability via ICMP echo and/or non-destructive TermProto T8 on sekid",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			want := ""
			if len(args) == 1 {
				want = args[0]
			}
			cl := opts.client()
			defer cl.Close()
			results, err := cl.ProbeTerminalsWithOptions(cmd.Context(), want, control.ProbeOptions{ICMP: useICMP, T8: useT8})
			if err != nil {
				return fmt.Errorf("probe terminals: %w", err)
			}
			rows := make([]tblx.Row, 0, len(results))
			failed := 0
			for _, r := range results {
				row, isFail := formatTerminalProbeRow(r, useT8)
				if isFail {
					failed++
				}
				rows = append(rows, row)
			}
			model := tblx.Table{
				Title: "TermProto Terminal Reachability",
				Columns: []tblx.Column{
					tblx.LeftColumn("ID"),
					tblx.LeftColumn("Addr"),
					tblx.LeftColumn("Name"),
					tblx.LeftColumn("IP"),
					tblx.LeftColumn("Status"),
					tblx.LeftColumn("ICMP"),
					tblx.RightColumn("RTT"),
					tblx.LeftColumn("ACK"),
					tblx.LeftColumn("Program"),
					tblx.LeftColumn("Last Seen"),
					tblx.LeftColumn("Error"),
				},
				Rows: rows,
			}
			if err := renderAndExport(cmd, model, tf); err != nil {
				return err
			}
			if failed > 0 {
				return fmt.Errorf("%d terminal(s) unreachable", failed)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&useICMP, "icmp", true, "Send IPv4 ICMP echo ping (refreshes L2/ARP; safe in all modes)")
	cmd.Flags().BoolVar(&useT8, "t8", true, "Send non-destructive TermProto T8 probe (skipped in read-only mode)")
	addTableFlags(cmd, &tf, "sekid-check-terminal")
	return cmd
}

func newCheckDBCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "db",
		Short: "Verify TimeAccess SQL Server connectivity, required tables, and SQL permissions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			sekiPath := resolveConfigPath(opts.configPath)
			accPath := resolveTimeAccessConfigPath(opts.timeaccessConfigPath, sekiPath)
			if accPath == "" {
				return errors.New("check db requires --bridge-config <path> (or SEKI_BRIDGE_CONFIG / bridge.yaml)")
			}
			accCfg, err := loadTimeAccessConfigWithFallback(accPath, sekiPath)
			if err != nil {
				return fmt.Errorf("load timeaccess config %q: %w", accPath, err)
			}
			store, err := timeaccess.OpenMSSQLStore(cmd.Context(), accCfg.SQLDSN)
			if err != nil {
				return fmt.Errorf("open timeaccess SQL store: %w", err)
			}
			defer func() { _ = store.Close() }()

			checks, err := store.VerifySchema(cmd.Context())
			if err != nil {
				return fmt.Errorf("verify SQL schema: %w", err)
			}
			rows := make([]tblx.Row, 0, len(checks))
			failed := 0
			for _, tc := range checks {
				status := checkStatusOK
				if !tc.OK {
					status = checkStatusFail
					failed++
				}
				rows = append(rows, tblx.Row{
					tc.Table,
					tc.Exists,
					strings.Join(tc.Required, ","),
					strings.Join(tc.Missing, ","),
					status,
					tc.Error,
				})
			}
			model := tblx.Table{
				Title: "TimeAccess SQL Schema & Permission Verification",
				Columns: []tblx.Column{
					tblx.LeftColumn("Table"),
					tblx.LeftColumn("Exists"),
					tblx.LeftColumn("Required Perms"),
					tblx.LeftColumn("Missing Perms"),
					tblx.LeftColumn("Status"),
					tblx.LeftColumn("Error"),
				},
				Rows: rows,
			}
			if err := renderAndExport(cmd, model, tf); err != nil {
				return err
			}
			if failed > 0 {
				return fmt.Errorf("%d SQL table/permission check(s) failed", failed)
			}
			return nil
		},
	}
	addTableFlags(cmd, &tf, "sekid-check-db")
	return cmd
}

func newCheckInfluxCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:   "influx",
		Short: "Verify InfluxDB v2 configuration, /health reachability, and token/bucket auth",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath := resolveConfigPath(opts.configPath)
			if cfgPath == "" {
				cfgPath = defaultConfigFile
			}
			cfg, err := config.Load(cfgPath)
			if err != nil {
				return fmt.Errorf("load config %q: %w", cfgPath, err)
			}
			if !cfg.InfluxDB.Enabled && strings.TrimSpace(cfg.InfluxDB.URL) == "" {
				return errors.New("influxdb is not configured in " + cfgPath)
			}
			res, checkErr := influx.CheckHealth(cmd.Context(), cfg.InfluxDB)
			status := checkStatusOK
			if checkErr != nil {
				status = checkStatusFail
			}
			model := tblx.Table{
				Title:   "InfluxDB v2 Verification",
				Columns: []tblx.Column{tblx.LeftColumn("Field"), tblx.LeftColumn("Value")},
				Rows: []tblx.Row{
					{"Status", status},
					{"URL", res.URL},
					{"Org", res.Org},
					{"Bucket", res.Bucket},
					{"/health OK", res.Healthy},
					{"Auth/Bucket OK", res.AuthOK},
					{"Latency", fmt.Sprintf("%.2f ms", res.LatencyMS)},
					{labelError, res.Error},
				},
			}
			if err := renderAndExport(cmd, model, tf); err != nil {
				return err
			}
			if checkErr != nil {
				return fmt.Errorf("influxdb health check: %w", checkErr)
			}
			return nil
		},
	}
	addTableFlags(cmd, &tf, "sekid-check-influx")
	return cmd
}

func preflightInflux(ctx context.Context, cfg config.Config, cfgOK bool) (string, string) {
	if !cfgOK || !cfg.InfluxDB.Enabled {
		return checkStatusSkip, "disabled"
	}
	res, err := influx.CheckHealth(ctx, cfg.InfluxDB)
	if err != nil {
		return checkStatusFail, err.Error()
	}
	return checkStatusOK, fmt.Sprintf("%s org=%s bucket=%s (%.1f ms)", res.URL, res.Org, res.Bucket, res.LatencyMS)
}

func preflightDB(ctx context.Context, opts *rootOpts, cfgPath string) (string, string) {
	accPath := resolveTimeAccessConfigPath(opts.timeaccessConfigPath, cfgPath)
	if accPath == "" {
		return checkStatusSkip, "no --bridge-config specified"
	}
	accCfg, err := loadTimeAccessConfigWithFallback(accPath, cfgPath)
	if err != nil {
		return checkStatusFail, err.Error()
	}
	store, err := timeaccess.OpenMSSQLStore(ctx, accCfg.SQLDSN)
	if err != nil {
		return checkStatusFail, err.Error()
	}
	defer func() { _ = store.Close() }()

	checks, err := store.VerifySchema(ctx)
	if err != nil {
		return checkStatusFail, err.Error()
	}
	bad := 0
	for _, c := range checks {
		if !c.OK {
			bad++
		}
	}
	if bad > 0 {
		return checkStatusFail, fmt.Sprintf("%d/%d table/permission check(s) failed", bad, len(checks))
	}
	return checkStatusOK, fmt.Sprintf("all %d TimeAccess tables & permissions verified", len(checks))
}

func preflightTerminals(ctx context.Context, opts *rootOpts) (string, string) {
	if opts.offlineMode {
		return checkStatusSkip, "--offline mode"
	}
	cl := opts.client()
	defer cl.Close()
	start := time.Now()
	results, err := cl.ProbeTerminals(ctx, "")
	if err != nil {
		return checkStatusSkip, fmt.Sprintf("sekid unreachable (%v)", err)
	}
	okCount, enabledCount := 0, 0
	for _, r := range results {
		if r.Disabled {
			continue
		}
		enabledCount++
		if r.Reachable {
			okCount++
		}
	}
	detail := fmt.Sprintf("%d/%d enabled terminal(s) reachable (%d ms)", okCount, enabledCount, time.Since(start).Milliseconds())
	if okCount < enabledCount {
		return checkStatusFail, detail
	}
	return checkStatusOK, detail
}

func newCheckPreflightCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:     "preflight",
		Aliases: []string{"all"},
		Short:   "Run all readiness checks (config, DB schema, InfluxDB, and terminals)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfgPath := resolveConfigPath(opts.configPath)
			if cfgPath == "" {
				cfgPath = defaultConfigFile
			}
			var rows []tblx.Row
			failed := 0
			addRow := func(component, status, detail string) {
				if status == checkStatusFail {
					failed++
				}
				rows = append(rows, tblx.Row{component, status, detail})
			}

			cfg, cfgErr := config.Load(cfgPath)
			if cfgErr != nil {
				addRow(groupConfig, checkStatusFail, cfgErr.Error())
			} else {
				addRow(groupConfig, checkStatusOK, fmt.Sprintf("%s/%s (%d terminal(s)) from %s", cfg.ClientName, cfg.StreamName, len(cfg.Terminals), cfgPath))
			}

			st, det := preflightInflux(cmd.Context(), cfg, cfgErr == nil)
			addRow("influx", st, det)

			st, det = preflightDB(cmd.Context(), opts, cfgPath)
			addRow(groupDB, st, det)

			st, det = preflightTerminals(cmd.Context(), opts)
			addRow("terminals", st, det)

			model := tblx.Table{
				Title: "seki Preflight Readiness Check",
				Columns: []tblx.Column{
					tblx.LeftColumn("Check"),
					tblx.LeftColumn("Status"),
					tblx.LeftColumn("Details"),
				},
				Rows: rows,
			}
			if err := renderAndExport(cmd, model, tf); err != nil {
				return err
			}
			if failed > 0 {
				return fmt.Errorf("preflight failed: %d check(s) failed", failed)
			}
			return nil
		},
	}
	addTableFlags(cmd, &tf, "sekid-check-preflight")
	return cmd
}
