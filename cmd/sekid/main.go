package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/logging"
)

// version is the semantic release version (override via -ldflags "-X main.version=...").
var version = "0.5.19"

type daemonFlags struct {
	cfgPath        string
	TimeAccessCfgPath string
	controlSocket  string
	foreground     bool
	readOnly       bool
	logLevel       string
	logFormat      string
	osLog          bool
	syslogAddr     string
	syslogNetwork  string
	syslogFacility string
	syslogTag      string
	showVersion    bool
}

func main() {
	var f daemonFlags
	fs := flag.NewFlagSet("sekid", flag.ExitOnError)
	fs.StringVar(&f.cfgPath, "config", "seki.json", "Path to seki JSON or YAML configuration file")
	fs.StringVar(&f.cfgPath, "c", "seki.json", "Path to seki JSON or YAML configuration file (shorthand)")
	fs.StringVar(&f.TimeAccessCfgPath, "TimeAccess-config", "", "Optional path to TimeAccess JSON/YAML config for integrated TimeAccess SQL bridge & DB health/buffering")
	fs.StringVar(&f.controlSocket, "control-socket", "", "Local management IPC path (Unix socket or Windows named pipe)")
	fs.BoolVar(&f.foreground, "foreground", false, "Run directly in foreground without systemd/Windows Service integration (for interactive testing)")
	fs.BoolVar(&f.foreground, "f", false, "Run directly in foreground (shorthand)")
	fs.BoolVar(&f.readOnly, "read-only-terminals", false, "Suppress all outbound DataEleven/Offline packets to terminals")
	fs.StringVar(&f.logLevel, "log-level", "", "Override log level: debug, info, warn, error")
	fs.StringVar(&f.logFormat, "log-format", "", "Override log format: json, text")
	fs.BoolVar(&f.osLog, "os-log", true, "Enable native OS logging (Windows Event Log / systemd journald)")
	fs.StringVar(&f.syslogAddr, "syslog-addr", "", "Enable separate syslog sink at address (e.g. 127.0.0.1:514 or /dev/log)")
	fs.StringVar(&f.syslogNetwork, "syslog-network", "", "Syslog network: udp, tcp, unix")
	fs.StringVar(&f.syslogFacility, "syslog-facility", "", "Syslog facility: daemon, local0..local7")
	fs.StringVar(&f.syslogTag, "syslog-tag", "", "Syslog app-name tag (default sekid)")
	fs.BoolVar(&f.showVersion, "version", false, "Print sekid version and exit")
	_ = fs.Parse(os.Args[1:])

	if f.showVersion {
		fmt.Printf("sekid %s\n", version)
		return
	}

	if err := runService(f.foreground, func(ctx context.Context, notifyReady func(string)) error {
		return runDaemon(ctx, f, notifyReady)
	}); err != nil {
		fmt.Fprintf(os.Stderr, "sekid fatal: %v\n", err)
		os.Exit(1)
	}
}

func runDaemon(ctx context.Context, f daemonFlags, notifyReady func(string)) error {
	cfg, err := config.Load(f.cfgPath)
	if err != nil {
		return err
	}
	if f.readOnly {
		cfg.ReadOnly = true
	}

	logCfg := cfg.Logging
	if f.foreground {
		if f.logFormat == "" && logCfg.Format == "" {
			logCfg.Format = "text"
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

	eventHub := control.NewEventHub(0)
	logger, closeLog, err := logging.Setup(logCfg, os.Stderr, eventHub.LogHandler(slog.LevelDebug))
	if err != nil {
		return err
	}
	defer func() { _ = closeLog() }()
	slog.SetDefault(logger)

	endpoint := strings.TrimSpace(f.controlSocket)
	if endpoint == "" {
		endpoint = strings.TrimSpace(cfg.ControlSocket)
	}
	if endpoint == "" {
		endpoint = control.DefaultEndpoint()
	}

	var (
		daemon     *seki.Daemon
		dbProvider control.DBProvider
		accBridge  *TimeAccess.Bridge
		accStore   *TimeAccess.BufferedStore
	)

	if strings.TrimSpace(f.TimeAccessCfgPath) != "" {
		accCfg, err := TimeAccess.LoadConfig(f.TimeAccessCfgPath)
		if err != nil {
			return fmt.Errorf("load TimeAccess config: %w", err)
		}
		if accCfg.Mode == TimeAccess.ModeInMemory && accCfg.Seki == nil {
			cfgCopy := cfg
			accCfg.Seki = &cfgCopy
		}
		var transport TimeAccess.Transport
		if accCfg.Mode == TimeAccess.ModeInMemory {
			// Use direct native in-memory Go structs without LegacyBridge TCP :3001/:3005 protocols.
			tOpts := []seki.Option{
				seki.WithAppPush(false),
				seki.WithHelperServer(false),
			}
			if f.readOnly || cfg.ReadOnly {
				tOpts = append(tOpts, seki.WithReadOnly(true))
			}
			logger.Info("TimeAccess bridge running in direct native in-memory mode (LegacyBridge TCP :3001/:3005 disabled)",
				"read_only", f.readOnly || cfg.ReadOnly || accCfg.Seki.ReadOnly)
			transport = TimeAccess.NewInMemoryTransport(accCfg, logger, tOpts...)
		}
		rawStore, err := TimeAccess.OpenMSSQLStoreLazy(accCfg.SQLDSN)
		if err != nil {
			return fmt.Errorf("init TimeAccess sql store: %w", err)
		}
		bufPath := strings.TrimSpace(accCfg.BufferFile)
		if bufPath == "" {
			dir := accCfg.AuditDir
			if dir == "" {
				dir = cfg.DataDir
			}
			bufPath = filepath.Join(dir, TimeAccess.DefaultBufferFileName)
		}
		accStore, err = TimeAccess.NewBufferedStore(rawStore, bufPath, accCfg.BufferReplayInterval.Std(), logger)
		if err != nil {
			_ = rawStore.Close()
			return fmt.Errorf("init TimeAccess booking buffer: %w", err)
		}
		accBridge, err = TimeAccess.NewBridge(accCfg, accStore, transport, logger)
		if err != nil {
			_ = accStore.Close()
			return fmt.Errorf("init TimeAccess bridge: %w", err)
		}
		accStore.StartReplay(ctx)
		if err := accBridge.Start(ctx); err != nil {
			_ = accStore.Close()
			return fmt.Errorf("start TimeAccess bridge: %w", err)
		}
		if inmem, ok := accBridge.Transport().(*TimeAccess.InMemoryTransport); ok {
			daemon = inmem.Daemon()
		}
		dbProvider = &TimeAccessDBProvider{
			cfg:    accCfg,
			store:  accStore,
			bridge: accBridge,
		}
	}

	if daemon == nil {
		dOpts := []seki.Option{seki.WithLogger(logger)}
		if f.readOnly {
			dOpts = append(dOpts, seki.WithReadOnly(true))
		}
		daemon, err = seki.New(cfg, dOpts...)
		if err != nil {
			cleanupTimeAccess(accBridge, accStore)
			return err
		}
		if err := daemon.Start(ctx); err != nil {
			cleanupTimeAccess(accBridge, accStore)
			return err
		}
	}

	ctrlSrv := control.NewServer(endpoint, version, daemon, dbProvider, logger)
	ctrlSrv.SetEventHub(eventHub)
	reloadAll := func() (
		cfg config.Config,
		tAdd, tUpd, tRem int,
		dAdd, dUpd, dRem int,
		gAdd, gUpd, gRem int,
		err error,
	) {
		newCfg, loadErr := config.Load(f.cfgPath)
		if loadErr != nil {
			return config.Config{}, 0, 0, 0, 0, 0, 0, 0, 0, 0, fmt.Errorf("load %s: %w", f.cfgPath, loadErr)
		}
		tAdd, tUpd, tRem, reloadErr := daemon.ReloadTerminals(newCfg.Terminals)
		if reloadErr != nil {
			return config.Config{}, 0, 0, 0, 0, 0, 0, 0, 0, 0, reloadErr
		}
		dAdd, dUpd, dRem = daemon.ReloadDoors(newCfg.Doors)
		agAdd, agUpd, agRem := daemon.ReloadAccessGroups(newCfg.AccessGroups)
		arAdd, arUpd, arRem := daemon.ReloadAccessRules(newCfg.AccessRules)
		return newCfg, tAdd, tUpd, tRem, dAdd, dUpd, dRem, agAdd + arAdd, agUpd + arUpd, agRem + arRem, nil
	}
	ctrlSrv.SetTerminalReloader(func(_ context.Context) (control.TerminalReloadResponse, error) {
		newCfg, add, upd, rem, _, _, _, _, _, _, reloadErr := reloadAll()
		if reloadErr != nil {
			return control.TerminalReloadResponse{}, reloadErr
		}
		return control.TerminalReloadResponse{Added: add, Updated: upd, Removed: rem, Total: len(newCfg.Terminals)}, nil
	})
	ctrlSrv.SetDoorReloader(func(_ context.Context) (control.DoorReloadResponse, error) {
		newCfg, _, _, _, add, upd, rem, _, _, _, reloadErr := reloadAll()
		if reloadErr != nil {
			return control.DoorReloadResponse{}, reloadErr
		}
		return control.DoorReloadResponse{Added: add, Updated: upd, Removed: rem, Total: len(newCfg.Doors)}, nil
	})
	ctrlSrv.SetGroupReloader(func(_ context.Context) (control.GroupReloadResponse, error) {
		newCfg, _, _, _, _, _, _, add, upd, rem, reloadErr := reloadAll()
		if reloadErr != nil {
			return control.GroupReloadResponse{}, reloadErr
		}
		return control.GroupReloadResponse{Added: add, Updated: upd, Removed: rem, Total: len(newCfg.AccessGroups) + len(newCfg.AccessRules)}, nil
	})
	if err := ctrlSrv.Start(ctx); err != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), seki.DefaultShutdownTimeout)
		_ = daemon.Stop(shutCtx)
		cancel()
		cleanupTimeAccess(accBridge, accStore)
		return fmt.Errorf("start control IPC: %w", err)
	}

	logger.Info("sekid started",
		"version", version,
		"client", cfg.ClientName,
		"stream", cfg.StreamName,
		"control_socket", endpoint,
		"TimeAccess_db", dbProvider != nil,
		"read_only", cfg.ReadOnly,
	)
	if notifyReady != nil {
		notifyReady(fmt.Sprintf("serving %s/%s (ipc=%s)", cfg.ClientName, cfg.StreamName, endpoint))
	}

	<-ctx.Done()
	logger.Info("sekid shutting down")

	shutCtx, cancel := context.WithTimeout(context.Background(), seki.DefaultShutdownTimeout)
	defer cancel()

	var errs []error
	if err := ctrlSrv.Stop(shutCtx); err != nil {
		errs = append(errs, fmt.Errorf("control IPC stop: %w", err))
	}
	if accBridge != nil {
		if err := accBridge.Stop(shutCtx); err != nil {
			errs = append(errs, fmt.Errorf("TimeAccess bridge stop: %w", err))
		}
	}
	// If daemon was embedded in InMemoryTransport, Stop() is idempotent.
	if err := daemon.Stop(shutCtx); err != nil {
		errs = append(errs, fmt.Errorf("daemon stop: %w", err))
	}
	if accStore != nil {
		if err := accStore.Close(); err != nil {
			errs = append(errs, fmt.Errorf("TimeAccess store close: %w", err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		logger.Warn("sekid stopped with errors", "err", err)
		return err
	}
	logger.Info("sekid stopped cleanly")
	return nil
}

func cleanupTimeAccess(bridge *TimeAccess.Bridge, store *TimeAccess.BufferedStore) {
	shutCtx, cancel := context.WithTimeout(context.Background(), seki.DefaultShutdownTimeout)
	defer cancel()
	if bridge != nil {
		_ = bridge.Stop(shutCtx)
	}
	if store != nil {
		_ = store.Close()
	}
}

type TimeAccessDBProvider struct {
	cfg    TimeAccess.Config
	store  *TimeAccess.BufferedStore
	bridge *TimeAccess.Bridge
}

func (p *TimeAccessDBProvider) DBConfig() control.DBConfigResponse {
	dsn := TimeAccess.SanitizeDSN(p.cfg.SQLDSN)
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

// defaultDBPingTimeout caps SQL health probes when the caller context has no deadline.
const defaultDBPingTimeout = 10 * time.Second

func (p *TimeAccessDBProvider) DBHealth(ctx context.Context) control.DBHealthResponse {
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
	recv, stored, syncOK, syncErr := p.bridge.Metrics()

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

func (p *TimeAccessDBProvider) TriggerSync(ctx context.Context) error {
	return p.bridge.SyncNow(ctx, nil)
}

func (p *TimeAccessDBProvider) ListBadges(ctx context.Context) ([]TimeAccess.BadgeDirectoryEntry, error) {
	return p.store.LoadBadgeDirectory(ctx)
}

func (p *TimeAccessDBProvider) ListSQLTerminals(ctx context.Context) ([]TimeAccess.Terminal, error) {
	return p.store.LoadActiveTerminals(ctx)
}

func (p *TimeAccessDBProvider) ListAccessGroups(ctx context.Context) ([]TimeAccess.AccessGroup, error) {
	return p.store.LoadAccessGroups(ctx)
}

func (p *TimeAccessDBProvider) ListAccessRules(ctx context.Context) ([]TimeAccess.AccessRule, error) {
	return p.store.LoadAccessRules(ctx)
}
