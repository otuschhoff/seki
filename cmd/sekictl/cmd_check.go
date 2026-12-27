package main

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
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
		Use:     "daemon",
		Aliases: []string{"ping", "d"},
		Short:   "Ping sekid over its local control socket / named pipe",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cl := opts.client()
			defer cl.Close()
			resp, err := cl.Ping(cmd.Context())
			if err != nil {
				return err
			}
			model := tblx.Table{
				Title:   "sekid Status",
				Columns: []tblx.Column{tblx.LeftColumn("Field"), tblx.LeftColumn("Value")},
				Rows: []tblx.Row{
					{"Status", resp.Status},
					{"Endpoint", cl.Endpoint()},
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

func newCheckTerminalCmd(opts *rootOpts) *cobra.Command {
	var tf tableFlags
	cmd := &cobra.Command{
		Use:     "terminal [id]",
		Aliases: []string{"term", "t"},
		Short:   "Probe TermProto terminal reachability via non-destructive T8 command on sekid",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			want := ""
			if len(args) == 1 {
				want = args[0]
			}
			cl := opts.client()
			defer cl.Close()
			results, err := cl.ProbeTerminals(cmd.Context(), want)
			if err != nil {
				return err
			}
			rows := make([]tblx.Row, 0, len(results))
			failed := 0
			for _, r := range results {
				status := checkStatusOK
				switch {
				case r.Disabled:
					status = checkStatusDisabled
				case !r.Reachable:
					status = checkStatusFail
					failed++
				case r.ReadOnly:
					status = checkStatusPassiveOK
				}
				ackStr := ""
				if r.AckStatus != 0 {
					ackStr = fmt.Sprintf("0x%04x", r.AckStatus)
				}
				rows = append(rows, tblx.Row{
					r.TerminalID,
					r.Address,
					r.Name,
					r.IP,
					status,
					fmt.Sprintf("%.2f ms", r.LatencyMS),
					ackStr,
					r.ProgramNumber,
					formatTime(r.LastSeen),
					r.Error,
				})
			}
			model := tblx.Table{
				Title: "TermProto Terminal Reachability (T8 Probe)",
				Columns: []tblx.Column{
					tblx.LeftColumn("ID"),
					tblx.LeftColumn("Addr"),
					tblx.LeftColumn("Name"),
					tblx.LeftColumn("IP"),
					tblx.LeftColumn("Status"),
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
			accPath := resolveTimeAccessConfigPath(opts.TimeAccessConfigPath, resolveConfigPath(opts.configPath))
			if accPath == "" {
				return errors.New("check db requires --bridge-config <path> (or SEKI_BRIDGE_CONFIG / bridge.yaml)")
			}
			accCfg, err := TimeAccess.LoadConfig(accPath)
			if err != nil {
				return err
			}
			store, err := TimeAccess.OpenMSSQLStore(cmd.Context(), accCfg.SQLDSN)
			if err != nil {
				return err
			}
			defer func() { _ = store.Close() }()

			checks, err := store.VerifySchema(cmd.Context())
			if err != nil {
				return err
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
				return err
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
					{"Error", res.Error},
				},
			}
			if err := renderAndExport(cmd, model, tf); err != nil {
				return err
			}
			return checkErr
		},
	}
	addTableFlags(cmd, &tf, "sekid-check-influx")
	return cmd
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

			// 1. seki config validation.
			cfg, err := config.Load(cfgPath)
			if err != nil {
				addRow("config", checkStatusFail, err.Error())
			} else {
				addRow("config", checkStatusOK, fmt.Sprintf("%s/%s (%d terminal(s)) from %s", cfg.ClientName, cfg.StreamName, len(cfg.Terminals), cfgPath))
			}

			// 2. InfluxDB v2 check (when enabled).
			if err == nil && cfg.InfluxDB.Enabled {
				res, ierr := influx.CheckHealth(cmd.Context(), cfg.InfluxDB)
				if ierr != nil {
					addRow("influx", checkStatusFail, ierr.Error())
				} else {
					addRow("influx", checkStatusOK, fmt.Sprintf("%s org=%s bucket=%s (%.1f ms)", res.URL, res.Org, res.Bucket, res.LatencyMS))
				}
			} else {
				addRow("influx", checkStatusSkip, "disabled")
			}

			// 3. TimeAccess SQL connectivity & schema check (when --bridge-config or auto-discovered).
			if accPath := resolveTimeAccessConfigPath(opts.TimeAccessConfigPath, cfgPath); accPath != "" {
				accCfg, aerr := TimeAccess.LoadConfig(accPath)
				if aerr != nil {
					addRow("db", checkStatusFail, aerr.Error())
				} else {
					store, serr := TimeAccess.OpenMSSQLStore(cmd.Context(), accCfg.SQLDSN)
					if serr != nil {
						addRow("db", checkStatusFail, serr.Error())
					} else {
						checks, verr := store.VerifySchema(cmd.Context())
						_ = store.Close()
						if verr != nil {
							addRow("db", checkStatusFail, verr.Error())
						} else {
							bad := 0
							for _, c := range checks {
								if !c.OK {
									bad++
								}
							}
							if bad > 0 {
								addRow("db", checkStatusFail, fmt.Sprintf("%d/%d table/permission check(s) failed", bad, len(checks)))
							} else {
								addRow("db", checkStatusOK, fmt.Sprintf("all %d TimeAccess tables & permissions verified", len(checks)))
							}
						}
					}
				}
			} else {
				addRow("db", checkStatusSkip, "no --bridge-config specified")
			}

			// 4. Live sekid IPC & terminal reachability (skipped if --offline).
			if opts.offlineMode {
				addRow("terminals", checkStatusSkip, "--offline mode")
			} else {
				cl := opts.client()
				defer cl.Close()
				start := time.Now()
				results, perr := cl.ProbeTerminals(cmd.Context(), "")
				if perr != nil {
					addRow("terminals", checkStatusSkip, fmt.Sprintf("sekid unreachable (%v)", perr))
				} else {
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
					if okCount < enabledCount {
						addRow("terminals", checkStatusFail, fmt.Sprintf("%d/%d enabled terminal(s) reachable (%d ms)", okCount, enabledCount, time.Since(start).Milliseconds()))
					} else {
						addRow("terminals", checkStatusOK, fmt.Sprintf("%d/%d enabled terminal(s) reachable (%d ms)", okCount, enabledCount, time.Since(start).Milliseconds()))
					}
				}
			}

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
