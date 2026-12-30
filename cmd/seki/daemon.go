package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/adapters/timeaccess/engine"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/internal/fsutil"
	"github.com/otuschhoff/seki/logging"
)

type daemonFlags struct {
	cfgPath             string
	bridgeCfgPath       string
	webCfgPath          string
	controlSocket       string
	controlAllowAccount string
	foreground          bool
	readOnly            bool
	terminalMode        string
	allowOnlineConflict bool
	logLevel            string
	logFormat           string
	osLog               bool
	syslogAddr          string
	syslogNetwork       string
	syslogFacility      string
	syslogTag           string
	showVersion         bool
}

func newServeCmd() *cobra.Command {
	var f daemonFlags
	cmd := &cobra.Command{
		Use:     cmdServe,
		Aliases: []string{groupDaemon, "run"},
		Short:   "Run the Seki TermProto daemon (with optional embedded web UI and TimeAccess SQL bridge)",
		GroupID: groupDaemon,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if f.showVersion {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "seki %s\n", version)
				if err != nil {
					return fmt.Errorf("write version: %w", err)
				}
				return nil
			}
			return runService(f.foreground, func(ctx context.Context, notifyReady func(string, func(context.Context) error)) error {
				return runDaemon(ctx, f, notifyReady)
			})
		},
	}
	fs := cmd.Flags()
	fs.StringVarP(&f.cfgPath, "config", "c", "seki.json", "Path to seki JSON or YAML configuration file")
	fs.StringVar(&f.bridgeCfgPath, "bridge-config", "", "Optional path to TimeAccess SQL bridge JSON/YAML config")
	fs.StringVar(&f.webCfgPath, "web-config", "", "Optional path to sekiweb JSON/YAML config to serve the embedded HTTPS web UI in-process")
	fs.StringVar(&f.controlSocket, "control-socket", "", "Local management IPC path (Unix socket or Windows named pipe)")
	fs.StringVar(&f.controlAllowAccount, "control-allow-account", "", "Comma-separated Windows account/group names or SIDs granted access to the control named pipe")
	fs.BoolVarP(&f.foreground, "foreground", "f", false, "Run directly in foreground without systemd/Windows Service integration")
	fs.BoolVar(&f.readOnly, "read-only-terminals", false, "Suppress all outbound DataEleven/Offline packets to terminals (shorthand for --terminal-mode read-only)")
	fs.StringVar(&f.terminalMode, "terminal-mode", "", "Terminal outbound operating mode: active, manual-confirm, or read-only")
	fs.BoolVar(&f.allowOnlineConflict, "allow-legacy-conflict", false, "Override startup safety check when a conflicting local service or TCP :3005 listener is detected")
	fs.StringVar(&f.logLevel, "log-level", "", "Override log level: debug, info, warn, error")
	fs.StringVar(&f.logFormat, "log-format", "", "Override log format: json, text")
	fs.BoolVar(&f.osLog, "os-log", true, "Enable native OS logging (Windows Event Log / systemd journald)")
	fs.StringVar(&f.syslogAddr, "syslog-addr", "", "Enable separate syslog sink at address (e.g. 127.0.0.1:514 or /dev/log)")
	fs.StringVar(&f.syslogNetwork, "syslog-network", "", "Syslog network: udp, tcp, unix")
	fs.StringVar(&f.syslogFacility, "syslog-facility", "", "Syslog facility: daemon, local0..local7")
	fs.StringVar(&f.syslogTag, "syslog-tag", "", "Syslog app-name tag (default seki)")
	fs.BoolVar(&f.showVersion, "version", false, "Print seki version and exit")
	return cmd
}

func applyLogFlags(base config.LoggingConfig, f daemonFlags) config.LoggingConfig {
	logCfg := base
	if f.foreground {
		if f.logFormat == "" && logCfg.Format == "" {
			logCfg.Format = formatText
		}
		logCfg.OSLog = false
	} else if f.osLog {
		logCfg.OSLog = true
	}
	if f.logLevel != "" {
		logCfg.Level = f.logLevel
	}
	if f.logFormat != "" {
		logCfg.Format = f.logFormat
	}
	if f.syslogAddr != "" {
		logCfg.Syslog.Enabled = true
		logCfg.Syslog.Address = f.syslogAddr
	}
	if f.syslogNetwork != "" {
		logCfg.Syslog.Network = f.syslogNetwork
	}
	if f.syslogFacility != "" {
		logCfg.Syslog.Facility = f.syslogFacility
	}
	if f.syslogTag != "" {
		logCfg.Syslog.Tag = f.syslogTag
	}
	return logCfg
}

type timeaccessRuntime struct {
	daemon     *seki.Daemon
	dbProvider control.DBProvider
	bridge     *timeaccess.Bridge
	store      *timeaccess.BufferedStore
	rawStore   *timeaccess.MSSQLStore
	accCfg     timeaccess.Config
	timeEngine *engine.Engine
}

type bridgeSyncActions struct {
	bridge *timeaccess.Bridge
}

func (b bridgeSyncActions) SyncAll(ctx context.Context) error {
	if b.bridge == nil {
		return errors.New("timeaccess bridge is read-only / not running")
	}
	if err := b.bridge.SyncNow(ctx, nil); err != nil {
		return fmt.Errorf("bridge SyncNow: %w", err)
	}
	return nil
}

func (b bridgeSyncActions) SyncBadges(ctx context.Context, targets []engine.BadgeTarget) error {
	if b.bridge == nil {
		return errors.New("timeaccess bridge is read-only / not running")
	}
	items := make([]timeaccess.BadgeQueueItem, 0, len(targets))
	for _, t := range targets {
		items = append(items, timeaccess.BadgeQueueItem{CompanyID: t.CompanyID, EmployeeNo: t.EmployeeNo})
	}
	if err := b.bridge.SyncNow(ctx, items); err != nil {
		return fmt.Errorf("bridge SyncNow badges: %w", err)
	}
	return nil
}

func resolveBridgeTerminalMode(cfg config.Config, accCfg *timeaccess.Config, f daemonFlags) (string, error) {
	effectiveMode := cfg.EffectiveTerminalMode()
	if accCfg.Seki == nil {
		return effectiveMode, nil
	}
	if strings.TrimSpace(accCfg.Seki.TerminalMode) == "" && !accCfg.Seki.ReadOnly {
		accCfg.Seki.TerminalMode = effectiveMode
	}
	switch {
	case f.readOnly:
		accCfg.Seki.TerminalMode = config.TerminalModeReadOnly
		accCfg.Seki.ReadOnly = true
	case strings.TrimSpace(f.terminalMode) != "":
		norm, err := config.NormalizeTerminalMode(f.terminalMode)
		if err != nil {
			return "", fmt.Errorf("invalid --terminal-mode %q: %w", f.terminalMode, err)
		}
		accCfg.Seki.TerminalMode = norm
		accCfg.Seki.ReadOnly = norm == config.TerminalModeReadOnly
	}
	return accCfg.Seki.EffectiveTerminalMode(), nil
}

func openReadOnlyTimeAccessStore(ctx context.Context, accCfg timeaccess.Config, cfg config.Config, logger *slog.Logger) (timeaccessRuntime, error) {
	rawStore, err := timeaccess.OpenMSSQLStoreLazy(accCfg.SQLDSN)
	if err != nil {
		return timeaccessRuntime{}, fmt.Errorf("init read-only timeaccess sql store: %w", err)
	}
	bufPath := resolveBridgeBufferPath(accCfg, cfg)
	accStore, err := timeaccess.NewBufferedStore(rawStore, bufPath, accCfg.BufferReplayInterval.Std(), logger)
	if err != nil {
		_ = rawStore.Close()
		return timeaccessRuntime{}, fmt.Errorf("init read-only timeaccess buffer metadata: %w", err)
	}
	logger.InfoContext(ctx, "app_push enabled: forwarding live bookings to LegacyBridge TCP receiver; SQL store mounted read-only for inventory/health",
		"app_push_target", cfg.AppPush.TargetAddr)
	return timeaccessRuntime{
		dbProvider: &timeaccessDBProvider{cfg: accCfg, store: accStore},
		store:      accStore,
		rawStore:   rawStore,
		accCfg:     accCfg,
	}, nil
}

func startTimeAccessBridge(ctx context.Context, cfg config.Config, f daemonFlags, logger *slog.Logger) (timeaccessRuntime, error) {
	if strings.TrimSpace(f.bridgeCfgPath) == "" {
		return timeaccessRuntime{}, nil
	}
	accCfg, err := timeaccess.LoadConfigWithSeki(f.bridgeCfgPath, &cfg)
	if err != nil {
		return timeaccessRuntime{}, fmt.Errorf("load timeaccess config: %w", err)
	}
	if conflictErr := checkLocalLegacyBridgeConflict(ctx, cfg, accCfg, defaultConflictProbeDeps()); conflictErr != nil {
		if !f.allowOnlineConflict {
			return timeaccessRuntime{}, conflictErr
		}
		logger.WarnContext(ctx, "starting despite detected local LegacyBridge conflict (--allow-legacy-conflict)", "err", conflictErr)
	}
	// Option B (app_push -> LegacyBridge TCP :3005): keep SQL strictly read-only
	// for sekiweb/sekictl inventory & health views while LegacyBridge owns SQL
	// booking persistence, FLAGS/queue polling, and tariff calculation.
	if cfg.AppPush.Enabled && f.allowOnlineConflict {
		return openReadOnlyTimeAccessStore(ctx, accCfg, cfg, logger)
	}
	if accCfg.Mode == timeaccess.ModeInMemory && accCfg.Seki == nil {
		cfgCopy := cfg
		accCfg.Seki = &cfgCopy
	}
	effectiveMode, err := resolveBridgeTerminalMode(cfg, &accCfg, f)
	if err != nil {
		return timeaccessRuntime{}, err
	}
	readOnly := effectiveMode == config.TerminalModeReadOnly
	var transport timeaccess.Transport
	if accCfg.Mode == timeaccess.ModeInMemory {
		// Use direct native in-memory Go structs without LegacyBridge TCP :3001/:3005 protocols.
		tOpts := []seki.Option{
			seki.WithAppPush(false),
			seki.WithHelperServer(false),
			seki.WithTerminalMode(effectiveMode),
		}
		logger.InfoContext(ctx, "TimeAccess bridge running in direct native in-memory mode (LegacyBridge TCP :3001/:3005 disabled)",
			"terminal_mode", effectiveMode, "read_only", readOnly)
		transport = timeaccess.NewInMemoryTransport(accCfg, logger, tOpts...)
	}
	rawStore, err := timeaccess.OpenMSSQLStoreLazy(accCfg.SQLDSN)
	if err != nil {
		return timeaccessRuntime{}, fmt.Errorf("init timeaccess sql store: %w", err)
	}
	bufPath := resolveBridgeBufferPath(accCfg, cfg)
	accStore, err := timeaccess.NewBufferedStore(rawStore, bufPath, accCfg.BufferReplayInterval.Std(), logger)
	if err != nil {
		_ = rawStore.Close()
		return timeaccessRuntime{}, fmt.Errorf("init timeaccess booking buffer: %w", err)
	}
	accBridge, err := timeaccess.NewBridge(accCfg, accStore, transport, logger)
	if err != nil {
		_ = accStore.Close()
		return timeaccessRuntime{}, fmt.Errorf("init timeaccess bridge: %w", err)
	}
	if !readOnly {
		accStore.StartReplay(ctx)
	}
	if err := accBridge.Start(ctx); err != nil {
		_ = accStore.Close()
		return timeaccessRuntime{}, fmt.Errorf("start timeaccess bridge: %w", err)
	}
	var daemon *seki.Daemon
	if inmem, ok := accBridge.Transport().(*timeaccess.InMemoryTransport); ok {
		daemon = inmem.Daemon()
	}
	return timeaccessRuntime{
		daemon:     daemon,
		dbProvider: &timeaccessDBProvider{cfg: accCfg, store: accStore, bridge: accBridge},
		bridge:     accBridge,
		store:      accStore,
		rawStore:   rawStore,
		accCfg:     accCfg,
	}, nil
}

func resolveBridgeBufferPath(accCfg timeaccess.Config, cfg config.Config) string {
	if bufPath := strings.TrimSpace(accCfg.BufferFile); bufPath != "" {
		return bufPath
	}
	dir := accCfg.AuditDir
	if dir == "" {
		dir = cfg.DataDir
	}
	return filepath.Join(dir, timeaccess.DefaultBufferFileName)
}

func registerReloadHandlers(ctrlSrv *control.Server, daemon *seki.Daemon, cfgPath string) {
	type reloadSummary struct {
		terminals control.TerminalReloadResponse
		doors     control.DoorReloadResponse
		groups    control.GroupReloadResponse
	}
	var reloadMu sync.Mutex
	reloadAll := func() (reloadSummary, error) {
		reloadMu.Lock()
		defer reloadMu.Unlock()
		newCfg, loadErr := config.Load(cfgPath)
		if loadErr != nil {
			return reloadSummary{}, fmt.Errorf("load %s: %w", cfgPath, loadErr)
		}
		tAdd, tUpd, tRem, reloadErr := daemon.ReloadTerminals(newCfg.Terminals)
		if reloadErr != nil {
			return reloadSummary{}, fmt.Errorf("reload terminals: %w", reloadErr)
		}
		dAdd, dUpd, dRem := daemon.ReloadDoors(newCfg.Doors)
		agAdd, agUpd, agRem := daemon.ReloadAccessGroups(newCfg.AccessGroups)
		arAdd, arUpd, arRem := daemon.ReloadAccessRules(newCfg.AccessRules)
		return reloadSummary{
			terminals: control.TerminalReloadResponse{Added: tAdd, Updated: tUpd, Removed: tRem, Total: len(newCfg.Terminals)},
			doors:     control.DoorReloadResponse{Added: dAdd, Updated: dUpd, Removed: dRem, Total: len(newCfg.Doors)},
			groups:    control.GroupReloadResponse{Added: agAdd + arAdd, Updated: agUpd + arUpd, Removed: agRem + arRem, Total: len(newCfg.AccessGroups) + len(newCfg.AccessRules)},
		}, nil
	}
	ctrlSrv.SetTerminalReloader(func(_ context.Context) (control.TerminalReloadResponse, error) {
		sum, err := reloadAll()
		return sum.terminals, err
	})
	ctrlSrv.SetDoorReloader(func(_ context.Context) (control.DoorReloadResponse, error) {
		sum, err := reloadAll()
		return sum.doors, err
	})
	ctrlSrv.SetGroupReloader(func(_ context.Context) (control.GroupReloadResponse, error) {
		sum, err := reloadAll()
		return sum.groups, err
	})
	ctrlSrv.SetConfigMutator(func(_ context.Context, actor, action, target string, mutate func(*config.Config) error) (control.ReloadResponse, error) {
		reloadMu.Lock()
		defer reloadMu.Unlock()
		newCfg, loadErr := config.Load(cfgPath)
		if loadErr != nil {
			return control.ReloadResponse{}, fmt.Errorf("load %s: %w", cfgPath, loadErr)
		}
		if err := mutate(&newCfg); err != nil {
			recordConfigAdminAudit(daemon, actor, action, target, err)
			return control.ReloadResponse{}, err
		}
		newCfg.ApplyDefaults()
		if err := newCfg.Validate(); err != nil {
			recordConfigAdminAudit(daemon, actor, action, target, err)
			return control.ReloadResponse{}, fmt.Errorf("validate updated config: %w", err)
		}
		if err := persistDaemonConfig(cfgPath, newCfg); err != nil {
			recordConfigAdminAudit(daemon, actor, action, target, err)
			return control.ReloadResponse{}, err
		}
		//nolint:contextcheck // ReloadTerminals spawns background actors owned by the daemon lifecycle, not the IPC request ctx
		tAdd, tUpd, tRem, reloadErr := daemon.ReloadTerminals(newCfg.Terminals)
		if reloadErr != nil {
			recordConfigAdminAudit(daemon, actor, action, target, reloadErr)
			return control.ReloadResponse{}, fmt.Errorf("reload terminals: %w", reloadErr)
		}
		dAdd, dUpd, dRem := daemon.ReloadDoors(newCfg.Doors)
		agAdd, agUpd, agRem := daemon.ReloadAccessGroups(newCfg.AccessGroups)
		arAdd, arUpd, arRem := daemon.ReloadAccessRules(newCfg.AccessRules)
		recordConfigAdminAudit(daemon, actor, action, target, nil)
		return reloadResponseForAction(action, newCfg, tAdd, tUpd, tRem, dAdd, dUpd, dRem, agAdd+arAdd, agUpd+arUpd, agRem+arRem), nil
	})
}

func recordConfigAdminAudit(daemon *seki.Daemon, actor, action, target string, err error) {
	if tr := daemon.AuditTrail(); tr != nil {
		tr.RecordAdminAction(actor, action, target, "", err)
	}
}

func persistDaemonConfig(cfgPath string, cfg config.Config) error {
	var (
		raw []byte
		err error
	)
	if config.IsYAMLPath(cfgPath) {
		raw, err = config.MarshalYAML(cfg)
	} else {
		raw, err = json.MarshalIndent(cfg, "", "  ")
		if err == nil {
			raw = append(raw, '\n')
		}
	}
	if err != nil {
		return fmt.Errorf("marshal updated config: %w", err)
	}
	perm := fsutil.FilePerm
	if info, statErr := os.Stat(cfgPath); statErr == nil {
		if existing := info.Mode().Perm() & fsutil.FilePerm; existing != 0 {
			perm = existing
		}
	}
	if err := fsutil.AtomicWriteFile(cfgPath, raw, perm); err != nil {
		return fmt.Errorf("persist config %q: %w", cfgPath, err)
	}
	return nil
}

func reloadResponseForAction(
	action string,
	cfg config.Config,
	tAdd, tUpd, tRem int,
	dAdd, dUpd, dRem int,
	gAdd, gUpd, gRem int,
) control.ReloadResponse {
	switch {
	case strings.HasPrefix(action, "config_door_"):
		return control.ReloadResponse{Added: dAdd, Updated: dUpd, Removed: dRem, Total: len(cfg.Doors)}
	case strings.HasPrefix(action, "config_group_"), strings.HasPrefix(action, "config_rule_"):
		return control.ReloadResponse{Added: gAdd, Updated: gUpd, Removed: gRem, Total: len(cfg.AccessGroups) + len(cfg.AccessRules)}
	default:
		return control.ReloadResponse{Added: tAdd, Updated: tUpd, Removed: tRem, Total: len(cfg.Terminals)}
	}
}

func runDaemon(ctx context.Context, f daemonFlags, notifyReady func(string, func(context.Context) error)) error {
	cfg, err := config.Load(f.cfgPath)
	if err != nil {
		return fmt.Errorf("load config %q: %w", f.cfgPath, err)
	}
	if strings.TrimSpace(f.terminalMode) != "" {
		norm, normErr := config.NormalizeTerminalMode(f.terminalMode)
		if normErr != nil {
			return fmt.Errorf("invalid --terminal-mode %q: %w", f.terminalMode, normErr)
		}
		cfg.TerminalMode = norm
		cfg.ReadOnly = norm == config.TerminalModeReadOnly
	}
	if f.readOnly {
		cfg.ReadOnly = true
		cfg.TerminalMode = config.TerminalModeReadOnly
	}

	eventHub := control.NewEventHub(0)
	//nolint:contextcheck // logging.Setup initializes static sinks before daemon lifecycle begins
	logger, closeLog, err := logging.Setup(applyLogFlags(cfg.Logging, f), os.Stderr, eventHub.LogHandler(slog.LevelDebug))
	if err != nil {
		return fmt.Errorf("setup logging: %w", err)
	}
	defer func() { _ = closeLog() }()
	slog.SetDefault(logger)

	endpoint := resolveControlEndpoint(f.controlSocket, cfg.ControlSocket)
	accRT, err := startTimeAccessBridge(ctx, cfg, f, logger)
	if err != nil {
		return err
	}
	daemon, err := ensureDaemonStarted(ctx, accRT, cfg, f.readOnly, logger)
	if err != nil {
		return err
	}

	if accRT.store != nil {
		daemon.SetBufferMetrics(accRT.store)
	}
	if accRT.rawStore != nil && daemon.AuditTrail() != nil {
		accRT.rawStore.SetSQLTracer(daemon.AuditTrail().RecordSQLQuery)
	}
	ctrlSrv := control.NewServer(endpoint, version, daemon, accRT.dbProvider, logger)
	ctrlSrv.SetEventHub(eventHub)
	if engErr := attachTimeEngine(ctx, &accRT, ctrlSrv, eventHub, logger); engErr != nil {
		return engErr
	}
	if allowed := control.ParseAllowedAccounts(f.controlAllowAccount); len(allowed) > 0 {
		ctrlSrv.SetAllowedAccounts(allowed)
	}
	//nolint:contextcheck // ReloadTerminals spawns background actors owned by the daemon lifecycle, not the IPC request ctx
	registerReloadHandlers(ctrlSrv, daemon, f.cfgPath)
	if err := ctrlSrv.Start(ctx); err != nil {
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), seki.DefaultShutdownTimeout)
		_ = daemon.Stop(shutCtx)
		cancel()
		cleanupTimeAccess(ctx, accRT.bridge, accRT.store)
		return fmt.Errorf("start control IPC: %w", err)
	}

	var embeddedWeb *embeddedWebServer
	if strings.TrimSpace(f.webCfgPath) != "" {
		webSrv, webErr := startEmbeddedWebServer(ctx, f.webCfgPath, endpoint, logger)
		if webErr != nil {
			_ = shutdownDaemon(ctx, ctrlSrv, daemon, accRT, nil, logger)
			return fmt.Errorf("start embedded web UI: %w", webErr)
		}
		embeddedWeb = webSrv
	}

	logger.InfoContext(ctx, "sekid started",
		"version", version,
		"client", cfg.ClientName,
		"stream", cfg.StreamName,
		"control_socket", endpoint,
		"timeaccess_db", accRT.dbProvider != nil,
		"embedded_web", embeddedWeb != nil,
		"terminal_mode", daemon.TerminalMode(),
		"read_only", daemon.TerminalMode() == config.TerminalModeReadOnly,
	)
	if notifyReady != nil {
		notifyDaemonReady(notifyReady, daemon, cfg, endpoint, embeddedWeb)
	}

	if err := waitForDaemonStop(ctx, embeddedWeb, logger); err != nil {
		_ = shutdownDaemon(ctx, ctrlSrv, daemon, accRT, embeddedWeb, logger)
		return err
	}
	logger.InfoContext(ctx, "sekid shutting down")
	return shutdownDaemon(ctx, ctrlSrv, daemon, accRT, embeddedWeb, logger)
}

func notifyDaemonReady(notifyReady func(string, func(context.Context) error), daemon *seki.Daemon, cfg config.Config, endpoint string, embeddedWeb *embeddedWebServer) {
	livenessCheck := func(_ context.Context) error {
		if daemon.UDPAddr() == nil {
			return errors.New("termproto UDP listener not bound")
		}
		_ = daemon.Health()
		return nil
	}
	readyMsg := fmt.Sprintf("serving %s/%s (ipc=%s)", cfg.ClientName, cfg.StreamName, endpoint)
	if embeddedWeb != nil {
		readyMsg = fmt.Sprintf("serving %s/%s (ipc=%s web=%s)", cfg.ClientName, cfg.StreamName, endpoint, embeddedWeb.addr)
	}
	notifyReady(readyMsg, livenessCheck)
}

func waitForDaemonStop(ctx context.Context, embeddedWeb *embeddedWebServer, logger *slog.Logger) error {
	if embeddedWeb == nil {
		<-ctx.Done()
		return nil
	}
	select {
	case <-ctx.Done():
		return nil
	case webErr := <-embeddedWeb.errCh:
		if webErr != nil {
			logger.ErrorContext(ctx, "embedded web UI exited unexpectedly", "err", webErr)
			return fmt.Errorf("embedded web UI: %w", webErr)
		}
		return nil
	}
}

func attachTimeEngine(ctx context.Context, accRT *timeaccessRuntime, ctrlSrv *control.Server, eventHub *control.EventHub, logger *slog.Logger) error {
	if accRT.rawStore == nil {
		return nil
	}
	var syncer engine.SyncActions
	if accRT.bridge != nil {
		syncer = bridgeSyncActions{bridge: accRT.bridge}
	}
	eng, dayCalc, err := engine.NewDefaultEngine(accRT.accCfg.Engine, accRT.rawStore, syncer, logger)
	if err != nil {
		return fmt.Errorf("init time engine: %w", err)
	}
	eng.SetOnRunComplete(func(run engine.JobRun) {
		lvl := "INFO"
		if run.Status == levelError {
			lvl = "ERROR"
		}
		eventHub.Publish(control.Event{
			Timestamp: time.Now().UTC(),
			Level:     lvl,
			Component: "timeengine." + run.Component,
			Message:   fmt.Sprintf("%s (%d items, %.1fms)", run.Summary, run.Items, run.DurationMs),
			Attrs: map[string]any{
				"job":     run.Component,
				"trigger": run.Trigger,
				"dry_run": run.DryRun,
				cmdStatus: run.Status,
				"items":   run.Items,
			},
		})
	})
	accRT.rawStore.SetTimeBookingHook(func(hCtx context.Context, finr, penr int, day time.Time) {
		dayCalc.EnqueueDay(finr, penr, day)
		eng.NotifyEvent(hCtx, engine.ComponentDayCalc)
	})
	if err := eng.Start(ctx); err != nil {
		return fmt.Errorf("start time engine: %w", err)
	}
	accRT.timeEngine = eng
	ctrlSrv.SetEngineProvider(eng)
	return nil
}

func resolveControlEndpoint(flagVal, cfgVal string) string {
	if ep := strings.TrimSpace(flagVal); ep != "" {
		return ep
	}
	if ep := strings.TrimSpace(cfgVal); ep != "" {
		return ep
	}
	return control.DefaultEndpoint()
}

func ensureDaemonStarted(ctx context.Context, accRT timeaccessRuntime, cfg config.Config, readOnly bool, logger *slog.Logger) (*seki.Daemon, error) {
	if accRT.daemon != nil {
		return accRT.daemon, nil
	}
	dOpts := []seki.Option{
		seki.WithLogger(logger),
		seki.WithTerminalMode(cfg.EffectiveTerminalMode()),
	}
	if readOnly {
		dOpts = append(dOpts, seki.WithReadOnly(true))
	}
	daemon, err := seki.New(cfg, dOpts...)
	if err != nil {
		cleanupTimeAccess(ctx, accRT.bridge, accRT.store)
		return nil, fmt.Errorf("init daemon: %w", err)
	}
	if err := daemon.Start(ctx); err != nil {
		cleanupTimeAccess(ctx, accRT.bridge, accRT.store)
		return nil, fmt.Errorf("start daemon: %w", err)
	}
	return daemon, nil
}

func shutdownDaemon(ctx context.Context, ctrlSrv *control.Server, daemon *seki.Daemon, accRT timeaccessRuntime, embeddedWeb *embeddedWebServer, logger *slog.Logger) error {
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), seki.DefaultShutdownTimeout)
	defer cancel()

	var errs []error
	if embeddedWeb != nil {
		if err := embeddedWeb.Stop(shutCtx); err != nil {
			errs = append(errs, fmt.Errorf("embedded web UI stop: %w", err))
		}
	}
	if err := ctrlSrv.Stop(shutCtx); err != nil {
		errs = append(errs, fmt.Errorf("control IPC stop: %w", err))
	}
	if accRT.timeEngine != nil {
		if err := accRT.timeEngine.Stop(shutCtx); err != nil {
			errs = append(errs, fmt.Errorf("time engine stop: %w", err))
		}
	}
	if accRT.bridge != nil {
		if err := accRT.bridge.Stop(shutCtx); err != nil {
			errs = append(errs, fmt.Errorf("timeaccess bridge stop: %w", err))
		}
	}
	// If daemon was embedded in InMemoryTransport, Stop() is idempotent.
	if err := daemon.Stop(shutCtx); err != nil {
		errs = append(errs, fmt.Errorf("daemon stop: %w", err))
	}
	if accRT.store != nil {
		if err := accRT.store.Close(); err != nil {
			errs = append(errs, fmt.Errorf("timeaccess store close: %w", err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		logger.WarnContext(shutCtx, "sekid stopped with errors", "err", err)
		return err
	}
	logger.InfoContext(shutCtx, "sekid stopped cleanly")
	return nil
}

func cleanupTimeAccess(ctx context.Context, bridge *timeaccess.Bridge, store *timeaccess.BufferedStore) {
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), seki.DefaultShutdownTimeout)
	defer cancel()
	if bridge != nil {
		_ = bridge.Stop(shutCtx)
	}
	if store != nil {
		_ = store.Close()
	}
}

type timeaccessDBProvider struct {
	cfg    timeaccess.Config
	store  *timeaccess.BufferedStore
	bridge *timeaccess.Bridge
}

func (p *timeaccessDBProvider) DBConfig() control.DBConfigResponse {
	dsn := timeaccess.SanitizeDSN(p.cfg.SQLDSN)
	st := p.store.Stats()
	return control.DBConfigResponse{
		Configured:    true,
		Mode:          string(p.cfg.Mode),
		Driver:        dsn.Driver,
		Server:        dsn.Server,
		Port:          dsn.Port,
		Database:      dsn.Database,
		Username:      dsn.Username,
		Encrypt:       dsn.Encrypt,
		RedactedDSN:   dsn.RedactedDSN,
		Timezone:      p.cfg.Timezone,
		SyncTimes:     append([]string(nil), p.cfg.SyncTimes...),
		StagingDir:    p.cfg.StagingDir,
		AuditDir:      p.cfg.AuditDir,
		BufferFile:    st.BufferFile,
		WriteAuditLog: p.cfg.WriteAuditLog,
		SendDateTime:  p.cfg.SendDateTime,
		SendDST:       p.cfg.SendDST,
	}
}

func (p *timeaccessDBProvider) DBHealth(ctx context.Context) control.DBHealthResponse {
	pingCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		pingCtx, cancel = context.WithTimeout(ctx, defaultDBPingTimeout)
		defer cancel()
	}
	start := time.Now()
	pingErr := p.store.Ping(pingCtx)
	latMS := float64(time.Since(start).Microseconds()) / float64(time.Millisecond/time.Microsecond)
	st := p.store.Stats()
	var recv, stored, syncOK, syncErr uint64
	if p.bridge != nil {
		recv, stored, syncOK, syncErr = p.bridge.Metrics()
	}

	resp := control.DBHealthResponse{
		Configured:       true,
		Reachable:        pingErr == nil,
		LatencyMS:        latMS,
		CheckedAt:        time.Now().UTC(),
		BufferedPending:  st.PendingCount,
		ReplayedTotal:    st.ReplayedTotal,
		BufferFile:       st.BufferFile,
		BufferLastError:  st.LastError,
		LastReplayAt:     st.LastReplayAt,
		BookingsReceived: recv,
		BookingsStored:   stored,
		SyncsCompleted:   syncOK,
		SyncsFailed:      syncErr,
	}
	if pingErr != nil {
		resp.Error = pingErr.Error()
	}
	return resp
}

func (p *timeaccessDBProvider) TriggerSync(ctx context.Context) error {
	if p.bridge == nil {
		return errors.New("direct SQL bridge sync is disabled while app_push forwarding to LegacyBridge is active")
	}
	if err := p.bridge.SyncNow(ctx, nil); err != nil {
		return fmt.Errorf("trigger timeaccess sync: %w", err)
	}
	return nil
}

func (p *timeaccessDBProvider) ListBadges(ctx context.Context) ([]timeaccess.BadgeDirectoryEntry, error) {
	out, err := p.store.LoadBadgeDirectory(ctx)
	if err != nil {
		return nil, fmt.Errorf("load badge directory: %w", err)
	}
	return out, nil
}

func (p *timeaccessDBProvider) ListSQLTerminals(ctx context.Context) ([]timeaccess.Terminal, error) {
	out, err := p.store.LoadActiveTerminals(ctx)
	if err != nil {
		return nil, fmt.Errorf("load active terminals: %w", err)
	}
	return out, nil
}

func (p *timeaccessDBProvider) ListAccessGroups(ctx context.Context) ([]timeaccess.AccessGroup, error) {
	out, err := p.store.LoadAccessGroups(ctx)
	if err != nil {
		return nil, fmt.Errorf("load access groups: %w", err)
	}
	return out, nil
}

func (p *timeaccessDBProvider) ListAccessRules(ctx context.Context) ([]timeaccess.AccessRule, error) {
	out, err := p.store.LoadAccessRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("load access rules: %w", err)
	}
	return out, nil
}
