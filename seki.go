// Package seki provides a composable, pure-Go library for managing door
// access-control and time-attendance terminals over a TermProto-compatible UDP
// protocol (:30464), with optional Helper XML (:3001), booking push (:3005),
// order staging, and InfluxDB v2 metrics export.
package seki

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"runtime/debug"
	"sync"
	"time"

	"github.com/otuschhoff/seki/apppush"
	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/helperxml"
	"github.com/otuschhoff/seki/influx"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/recorder"
	"github.com/otuschhoff/seki/termproto"
)

const (
	// DefaultShutdownTimeout is the default graceful shutdown deadline used by Daemon.Run.
	DefaultShutdownTimeout = 15 * time.Second
)

var (
	// ErrDaemonStarted is returned if Start is called more than once.
	ErrDaemonStarted = errors.New("seki: daemon already started")
	// ErrDaemonStopped is returned if Start is called after Stop or a failed Start rollback.
	ErrDaemonStopped = errors.New("seki: daemon already stopped")
)

// Option configures a Daemon created with New.
type Option func(*daemonOpts)

type daemonOpts struct {
	logger          *slog.Logger
	readOnlySet     bool
	readOnly        bool
	terminalMode    string
	extraSinks      []termproto.BookingSink
	appPushEnabled  *bool
	helperEnabled   *bool
	influxEnabled   *bool
	shutdownTimeout time.Duration
}

// WithLogger sets the structured logger used by all seki components.
func WithLogger(logger *slog.Logger) Option {
	return func(o *daemonOpts) {
		if logger != nil {
			o.logger = logger
		}
	}
}

// WithReadOnly overrides Config.ReadOnly to suppress (or allow) outbound
// DataEleven and Offline packets to physical terminals.
func WithReadOnly(readOnly bool) Option {
	return func(o *daemonOpts) {
		o.readOnlySet = true
		o.readOnly = readOnly
	}
}

// WithTerminalMode overrides Config.TerminalMode ("active", "manual-confirm",
// or "read-only").
func WithTerminalMode(mode string) Option {
	return func(o *daemonOpts) {
		o.terminalMode = mode
	}
}

// WithBookingSink registers an in-process callback invoked for every live
// terminal booking BEFORE DataEightAck is sent back to the hardware terminal.
// Returning a non-nil error withholds the ACK so the terminal retries.
// Multiple WithBookingSink options may be supplied and run in registration order.
func WithBookingSink(sink termproto.BookingSink) Option {
	return func(o *daemonOpts) {
		if sink != nil {
			o.extraSinks = append(o.extraSinks, sink)
		}
	}
}

// WithAppPush enables or disables the LegacyBridge TCP :3005 booking push client
// and its local stream*.booking spool. Defaults to true so the local booking
// spool stays active unless explicitly disabled via WithAppPush(false).
func WithAppPush(enabled bool) Option {
	return func(o *daemonOpts) {
		o.appPushEnabled = &enabled
	}
}

// WithHelperServer enables or disables the TCP :3001 Helper XML listener.
// Embedding apps that drive orders directly via Go methods can disable it.
func WithHelperServer(enabled bool) Option {
	return func(o *daemonOpts) {
		o.helperEnabled = &enabled
	}
}

// WithInfluxDB enables or disables the optional InfluxDB v2 Line Protocol metrics sender.
func WithInfluxDB(enabled bool) Option {
	return func(o *daemonOpts) {
		o.influxEnabled = &enabled
	}
}

// WithShutdownTimeout sets the maximum duration Run() waits for graceful
// shutdown (including sending Offline commands to terminals) after ctx cancels.
func WithShutdownTimeout(d time.Duration) Option {
	return func(o *daemonOpts) {
		if d > 0 {
			o.shutdownTimeout = d
		}
	}
}

// Daemon composes the TermProto UDP engine, order manager, optional Helper XML
// TCP server, optional LegacyBridge booking push client, and optional InfluxDB v2
// metrics sender into a single lifecycle-managed service.
type Daemon struct {
	cfg             config.Config
	logger          *slog.Logger
	shutdownTimeout time.Duration
	helperEnabled   bool

	pushClient      *apppush.Client
	engine          *termproto.Engine
	manager         *orders.Manager
	rec             *recorder.Recorder
	auditTrail      *audit.Trail
	pending         *pendingQueue
	baseline        *baselineStore
	helperSrv       *helperxml.Server
	influxSender    *influx.Sender
	keepaliveCancel context.CancelFunc
	keepaliveWg     sync.WaitGroup

	reloadMu sync.Mutex
	mu       sync.Mutex
	started  bool
	stopped  bool
}

func resolveDaemonFeatures(cfg config.Config, o daemonOpts) (bool, bool, bool, error) {
	helperEnabled := cfg.HelperListen != ""
	if o.helperEnabled != nil {
		helperEnabled = *o.helperEnabled
	}
	if helperEnabled && cfg.HelperListen == "" {
		return false, false, false, errors.New("seki: WithHelperServer(true) requires non-empty config.HelperListen")
	}
	influxEnabled := cfg.InfluxDB.Enabled
	if o.influxEnabled != nil {
		influxEnabled = *o.influxEnabled
	}
	appPushEnabled := true
	if o.appPushEnabled != nil {
		appPushEnabled = *o.appPushEnabled
	}
	return helperEnabled, influxEnabled, appPushEnabled, nil
}

func applyDaemonModeOverrides(cfg *config.Config, o daemonOpts) error {
	if o.readOnlySet {
		cfg.ReadOnly = o.readOnly
		if o.readOnly {
			cfg.TerminalMode = config.TerminalModeReadOnly
		} else if cfg.TerminalMode == "" || cfg.TerminalMode == config.TerminalModeReadOnly {
			cfg.TerminalMode = config.TerminalModeActive
		}
	}
	if o.terminalMode != "" {
		norm, err := config.NormalizeTerminalMode(o.terminalMode)
		if err != nil {
			return fmt.Errorf("invalid terminal_mode %q: %w", o.terminalMode, err)
		}
		cfg.TerminalMode = norm
		cfg.ReadOnly = norm == config.TerminalModeReadOnly
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	cfg.TerminalMode = cfg.EffectiveTerminalMode()
	cfg.ReadOnly = cfg.TerminalMode == config.TerminalModeReadOnly
	return nil
}

// New validates cfg and wires all seki components without binding network ports.
// Call Start(ctx) or Run(ctx) to begin serving.
func New(cfg config.Config, opts ...Option) (*Daemon, error) {
	o := daemonOpts{
		logger:          slog.Default(),
		shutdownTimeout: DefaultShutdownTimeout,
	}
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	if err := applyDaemonModeOverrides(&cfg, o); err != nil {
		return nil, err
	}

	helperEnabled, influxEnabled, appPushEnabled, err := resolveDaemonFeatures(cfg, o)
	if err != nil {
		return nil, err
	}

	d := &Daemon{
		cfg:             cfg,
		logger:          o.logger,
		shutdownTimeout: o.shutdownTimeout,
		helperEnabled:   helperEnabled,
		pending:         newPendingQueue(),
	}
	ok := false
	defer func() {
		if !ok {
			_ = d.closeStorage()
		}
	}()

	var baseSink termproto.BookingSink
	if appPushEnabled {
		if cfg.AppPush.ClientName == "" {
			cfg.AppPush.ClientName = cfg.ClientName
		}
		if cfg.AppPush.StreamName == "" {
			cfg.AppPush.StreamName = cfg.StreamName
		}
		d.pushClient, err = apppush.NewClient(cfg.AppPush, cfg.DataDir, o.logger)
		if err != nil {
			return nil, fmt.Errorf("init apppush client: %w", err)
		}
		baseSink = d.pushClient.HandleBooking
	}

	if err := d.initCoreComponents(cfg, o, baseSink); err != nil {
		return nil, err
	}
	if err := d.initOptionalServers(cfg, o.logger, helperEnabled, influxEnabled); err != nil {
		return nil, err
	}

	d.cfg = cfg
	ok = true
	return d, nil
}

func (d *Daemon) initCoreComponents(cfg config.Config, o daemonOpts, baseSink termproto.BookingSink) error {
	var err error
	d.rec, err = recorder.New(cfg.RecordingDir(), cfg.Recording.Enabled, cfg.Recording.MaxBytes, cfg.Recording.SegmentBytes, o.logger)
	if err != nil {
		return fmt.Errorf("init raw recorder: %w", err)
	}
	auditMax := cfg.Audit.MaxBytes
	if auditMax == 0 && !cfg.Audit.ConfigEnabled && !cfg.Audit.TerminalEnabled && !cfg.Audit.SQLEnabled && !cfg.Audit.BridgeEnabled {
		auditMax = audit.DefaultMaxBytes
	}
	d.auditTrail, err = audit.New(cfg.AuditDir(), cfg.Audit.ConfigEnabled, cfg.Audit.TerminalEnabled, auditMax, o.logger)
	if err != nil {
		return fmt.Errorf("init audit trail: %w", err)
	}
	if err = d.auditTrail.SetSQLEnabled(cfg.Audit.SQLEnabled); err != nil {
		return fmt.Errorf("configure sql audit trail: %w", err)
	}
	if err = d.auditTrail.SetBridgeEnabled(cfg.Audit.BridgeEnabled); err != nil {
		return fmt.Errorf("configure bridge audit trail: %w", err)
	}
	if d.pushClient != nil {
		d.pushClient.SetAuditHook(func(dir, peer, command, status string, dur time.Duration, payload string, opErr error) {
			d.auditTrail.RecordBridgeEvent("booking_push", dir, peer, command, status, dur, "", 0, payload, opErr)
		})
	}
	sink := composeBookingSinks(o.logger, baseSink, o.extraSinks, d.auditTrail)
	d.engine, err = termproto.NewEngine(cfg, sink, o.logger)
	if err != nil {
		return fmt.Errorf("init termproto engine: %w", err)
	}
	d.engine.SetRawIOHook(d.rec.Record)
	d.engine.SetConfigAuditHook(d.auditTrail.RecordConfigChange)

	store, err := orders.NewStore(cfg.OrdersPath())
	if err != nil {
		return fmt.Errorf("init order store: %w", err)
	}
	d.baseline, err = newBaselineStore(cfg.BaselinePath(), o.logger)
	if err != nil {
		return fmt.Errorf("init terminal baseline: %w", err)
	}
	d.manager = orders.NewManager(cfg, store, d.engine, o.logger)
	return nil
}

func (d *Daemon) initHelperServer(cfg config.Config, logger *slog.Logger) {
	ha := helperAdapter{d: d}
	d.helperSrv = helperxml.NewServer(cfg.HelperListen, ha, ha, logger)
	if len(cfg.HelperAllowedIPs) > 0 {
		allowed := make([]netip.Addr, 0, len(cfg.HelperAllowedIPs))
		for _, raw := range cfg.HelperAllowedIPs {
			if ip, err := netip.ParseAddr(raw); err == nil {
				allowed = append(allowed, ip)
			}
		}
		d.helperSrv.SetAllowedPeers(allowed)
	}
	if d.auditTrail != nil {
		d.helperSrv.SetAuditHook(func(dir, peer, command, status string, dur time.Duration, file, payload string, opErr error) {
			d.auditTrail.RecordBridgeEvent("helper_xml", dir, peer, command, status, dur, file, 0, payload, opErr)
		})
	}
}

func (d *Daemon) initOptionalServers(cfg config.Config, logger *slog.Logger, helperEnabled, influxEnabled bool) error {
	if helperEnabled {
		d.initHelperServer(cfg, logger)
	}
	if influxEnabled {
		var pushMetrics influx.PushMetrics
		if d.pushClient != nil {
			pushMetrics = d.pushClient
		}
		var err error
		d.influxSender, err = influx.NewSender(cfg.InfluxDB, cfg.ClientName, cfg.StreamName, d.manager, d.manager, pushMetrics, logger)
		if err != nil {
			return fmt.Errorf("init influxdb sender: %w", err)
		}
	}
	return nil
}

func composeBookingSinks(logger *slog.Logger, primary termproto.BookingSink, extras []termproto.BookingSink, auditTrail *audit.Trail) termproto.BookingSink {
	return func(ctx context.Context, ev termproto.BookingEvent) error {
		if auditTrail != nil {
			auditTrail.RecordTerminalEvent(ev.ReceivedAt, ev.TerminalID, ev.TerminalIP, ev.Seq, ev.Record)
		}
		// Run custom embedding sinks first so a failure/panic withholds DataEightAck
		// without duplicating entries in the local spool / LegacyBridge push.
		for _, fn := range extras {
			if err := callBookingSinkSafely(ctx, logger, fn, ev); err != nil {
				return err
			}
		}
		if primary == nil {
			return nil
		}
		return primary(ctx, ev)
	}
}

func callBookingSinkSafely(ctx context.Context, logger *slog.Logger, fn termproto.BookingSink, ev termproto.BookingEvent) error {
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				logger.ErrorContext(ctx, "panic recovered in custom BookingSink", "panic", r, "stack", string(debug.Stack()))
				err = fmt.Errorf("custom booking sink panic: %v", r)
			}
		}()
		err = fn(ctx, ev)
	}()
	return err
}

// Start launches all configured listeners and background workers.
// If any component fails to start, already-started components are rolled back cleanly.
func (d *Daemon) Start(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopped {
		return ErrDaemonStopped
	}
	if d.started {
		return ErrDaemonStarted
	}

	if d.pushClient != nil {
		d.pushClient.Start(ctx)
	}
	if err := d.engine.Start(ctx); err != nil {
		_ = d.closeStorage()
		d.stopped = true
		return fmt.Errorf("start termproto engine: %w", err)
	}
	d.manager.Start(ctx)

	if d.helperEnabled && d.helperSrv != nil {
		if err := d.helperSrv.Start(ctx); err != nil {
			d.rollbackStartLocked(ctx)
			return fmt.Errorf("start helperxml server: %w", err)
		}
	}
	if d.influxSender != nil {
		d.influxSender.Start(ctx)
	}
	d.startKeepaliveLocked(ctx)
	d.started = true
	return nil
}

func (d *Daemon) rollbackStartLocked(ctx context.Context) {
	d.stopped = true
	if d.keepaliveCancel != nil {
		d.keepaliveCancel()
		d.keepaliveCancel = nil
	}
	d.keepaliveWg.Wait()
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.shutdownTimeout)
	defer cancel()
	if d.influxSender != nil {
		d.influxSender.Stop()
	}
	if d.helperSrv != nil {
		_ = d.helperSrv.Stop()
	}
	d.manager.Stop()
	_ = d.engine.Stop(shutCtx)
	_ = d.closeStorage()
}

func (d *Daemon) closeStorage() error {
	var errs []error
	if d.pushClient != nil {
		d.pushClient.Stop()
	}
	if d.rec != nil {
		if err := d.rec.Close(); err != nil {
			errs = append(errs, fmt.Errorf("recorder close: %w", err))
		}
	}
	if d.auditTrail != nil {
		if err := d.auditTrail.Close(); err != nil {
			errs = append(errs, fmt.Errorf("audit trail close: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Stop gracefully shuts down all listeners and workers in reverse startup order.
// Calling Stop multiple times is safe and idempotent.
func (d *Daemon) Stop(ctx context.Context) error {
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return nil
	}
	d.stopped = true
	started := d.started
	d.mu.Unlock()

	if !started {
		return d.closeStorage()
	}

	var errs []error
	d.stopKeepalive()
	if d.influxSender != nil {
		d.influxSender.Stop()
	}
	if d.helperEnabled && d.helperSrv != nil {
		if err := d.helperSrv.Stop(); err != nil {
			errs = append(errs, fmt.Errorf("helperxml stop: %w", err))
		}
	}
	d.manager.Stop()
	// Prevent unexpected ShutdownMode (T1 Offline) packets when stopping in
	// manual-confirm or read-only mode.
	if d.TerminalMode() != config.TerminalModeActive {
		d.engine.SetReadOnly(true)
	}
	if err := d.engine.Stop(ctx); err != nil {
		errs = append(errs, fmt.Errorf("termproto stop: %w", err))
	}
	if err := d.closeStorage(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Run starts the daemon, blocks until ctx is canceled, and performs a graceful
// shutdown bounded by the configured shutdown timeout.
func (d *Daemon) Run(ctx context.Context) error {
	if err := d.Start(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), d.shutdownTimeout)
	defer cancel()
	return d.Stop(shutCtx)
}

// SubmitOrder queues a Seki order (MasterRecordDownload, ParameterDownload,
// TransparentDataDownload, DateTimeWrite, DaylightSavingTime, etc.) in-process.
func (d *Daemon) SubmitOrder(ctx context.Context, req orders.OrderRequest) (orders.Order, error) {
	ord, err := d.manager.SubmitOrder(ctx, req)
	if err != nil {
		return orders.Order{}, fmt.Errorf("submit order: %w", err)
	}
	return ord, nil
}

// ReadOrderStatus returns the status of orderID (or the latest order if orderID == "").
func (d *Daemon) ReadOrderStatus(orderID string) (orders.Order, bool) {
	return d.manager.ReadOrderStatus(d.cfg.ClientName, d.cfg.StreamName, orderID)
}

// SendRecord synchronously delivers a TermProto record to the terminal at (gid, did).
// In manual-confirm mode, the record is staged into the pending-change queue
// instead of being transmitted immediately.
func (d *Daemon) SendRecord(ctx context.Context, gid, did int, record string) error {
	if d.TerminalMode() == config.TerminalModeManualConfirm {
		addr, err := termproto.FormatAddress(gid, did)
		if err != nil {
			return fmt.Errorf("format terminal address (%d,%d): %w", gid, did, err)
		}
		meta := d.terminalMetaByAddr()[addr]
		batches := []PendingBatch{{
			Address:      addr,
			TerminalID:   meta.tid,
			TerminalName: meta.name,
			Records:      []string{record},
		}}
		_, err = d.StagePendingAction(
			"api-send-record",
			"record",
			fmt.Sprintf("Send record to %s (%02d/%02d)", addr, gid, did),
			batches,
			func(applyCtx context.Context) error {
				return d.manager.SendDataRecord(applyCtx, d.cfg.ClientName, d.cfg.StreamName, gid, did, record)
			},
		)
		return err
	}
	if err := d.manager.SendDataRecord(ctx, d.cfg.ClientName, d.cfg.StreamName, gid, did, record); err != nil {
		return fmt.Errorf("send record: %w", err)
	}
	return nil
}

// ProbeTerminal sends a non-destructive TermProto T8 (program-number read) probe
// to the terminal at addr and returns its DataAck status code.
func (d *Daemon) ProbeTerminal(ctx context.Context, addr string) (uint16, error) {
	ack, _, err := d.engine.SendRecord(ctx, addr, addr+termproto.ProgramNumberReadCmd)
	if err != nil {
		return 0, fmt.Errorf("probe terminal %q: %w", addr, err)
	}
	return ack, nil
}

// ResetTerminal sends a 4-byte TermProto BlockReset (0x0003, Seq=0) to the
// controller at addr to force a fresh ConfigRequest -> ConfigData re-handshake.
// In manual-confirm mode, the reset is staged for operator confirmation.
func (d *Daemon) ResetTerminal(ctx context.Context, addr string) error {
	if d.TerminalMode() == config.TerminalModeManualConfirm {
		meta := d.terminalMetaByAddr()[addr]
		batches := []PendingBatch{{
			Address:      addr,
			TerminalID:   meta.tid,
			TerminalName: meta.name,
			Records:      []string{fmt.Sprintf("BLOCK_RESET %s (0x0003 seq=0)", addr)},
		}}
		_, err := d.StagePendingAction(
			"api-reset",
			"reset",
			fmt.Sprintf("Reset terminal %s (%s)", addr, meta.name),
			batches,
			func(applyCtx context.Context) error {
				if rerr := d.engine.ResetTerminal(applyCtx, addr); rerr != nil {
					return fmt.Errorf("reset terminal %q: %w", addr, rerr)
				}
				d.baseline.InvalidateAddress(addr)
				return nil
			},
		)
		return err
	}
	if err := d.engine.ResetTerminal(ctx, addr); err != nil {
		return fmt.Errorf("reset terminal %q: %w", addr, err)
	}
	d.baseline.InvalidateAddress(addr)
	return nil
}

// SendBatches delivers per-address TermProto records directly to terminals via the
// TermProto UDP engine (parallelized per physical controller, zero LegacyBridge serdes).
// In manual-confirm mode, batches are staged into the pending-change queue.
func (d *Daemon) SendBatches(ctx context.Context, byAddr map[string][]string) error {
	if d.TerminalMode() == config.TerminalModeManualConfirm {
		_, err := d.StagePendingBatches(
			"api-batches",
			"batches",
			fmt.Sprintf("Send record batch across %d address(es)", len(byAddr)),
			byAddr,
			nil,
		)
		return err
	}
	if err := d.engine.SendBatches(ctx, byAddr); err != nil {
		return fmt.Errorf("send batches: %w", err)
	}
	d.baseline.RecordMixedBatches(byAddr)
	return nil
}

// BroadcastCommit sends "<addr> >9" directly to all configured terminals.
// In manual-confirm mode, the commit is staged for operator confirmation.
func (d *Daemon) BroadcastCommit(ctx context.Context) error {
	if d.TerminalMode() == config.TerminalModeManualConfirm {
		addrs := d.engine.Addresses()
		byAddr := make(map[string][]string, len(addrs))
		for _, a := range addrs {
			byAddr[a] = []string{a + termproto.ParameterCommitCmd}
		}
		_, err := d.StagePendingBatches(
			"api-commit",
			"commit",
			fmt.Sprintf("Broadcast commit (>9) to %d address(es)", len(addrs)),
			byAddr,
			func(applyCtx context.Context) error {
				return d.engine.BroadcastCommit(applyCtx)
			},
		)
		return err
	}
	if err := d.engine.BroadcastCommit(ctx); err != nil {
		return fmt.Errorf("broadcast commit: %w", err)
	}
	return nil
}

// SyncDateTime sends "<addr> U1YYMMDDHHMMSS" clock updates directly to all configured terminals.
// In manual-confirm mode, the clock sync is staged for operator confirmation.
func (d *Daemon) SyncDateTime(ctx context.Context, now time.Time) error {
	if d.TerminalMode() == config.TerminalModeManualConfirm {
		addrs := d.engine.Addresses()
		loc := d.Config().Location()
		stamp := now.In(loc).Format(termproto.DateTimeWriteLayout)
		byAddr := make(map[string][]string, len(addrs))
		for _, a := range addrs {
			byAddr[a] = []string{a + termproto.DateTimeWritePrefix + stamp}
		}
		_, err := d.StagePendingBatches(
			"clock-sync",
			"clock_sync",
			fmt.Sprintf("Clock sync (%s) to %d address(es)", stamp, len(addrs)),
			byAddr,
			func(applyCtx context.Context) error {
				return d.engine.SyncDateTime(applyCtx, time.Now())
			},
		)
		return err
	}
	if err := d.engine.SyncDateTime(ctx, now); err != nil {
		return fmt.Errorf("sync date/time: %w", err)
	}
	return nil
}

// SyncDST sends the DST schedule (T8 -> [>8E01] -> >3E01... -> >9) directly to all configured terminals.
// In manual-confirm mode, the DST schedule is staged for operator confirmation.
func (d *Daemon) SyncDST(ctx context.Context, now time.Time) error {
	if d.TerminalMode() == config.TerminalModeManualConfirm {
		addrs := d.engine.Addresses()
		byAddr := make(map[string][]string, len(addrs))
		for _, a := range addrs {
			byAddr[a] = []string{a + " >3E01 (DST schedule for " + now.Format("2006") + ") + >9"}
		}
		_, err := d.StagePendingBatches(
			"dst-sync",
			"dst_sync",
			fmt.Sprintf("DST schedule sync (%s) to %d address(es)", now.Format("2006"), len(addrs)),
			byAddr,
			func(applyCtx context.Context) error {
				return d.engine.SyncDST(applyCtx, now)
			},
		)
		return err
	}
	if err := d.engine.SyncDST(ctx, now); err != nil {
		return fmt.Errorf("sync DST: %w", err)
	}
	d.baseline.RecordDSTYear(d.engine.Addresses(), now.In(d.Config().Location()).Year())
	return nil
}

// Addresses returns all routable 2-byte TermProto addresses configured on this daemon.
func (d *Daemon) Addresses() []string {
	return d.engine.Addresses()
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// Config returns a deep copy of the daemon's active configuration.
func (d *Daemon) Config() config.Config {
	d.mu.Lock()
	cfg := d.cfg
	cfg.HelperAllowedIPs = append([]string(nil), d.cfg.HelperAllowedIPs...)
	cfg.Keepalive.OnlyWhenOffline = cloneBoolPtr(d.cfg.Keepalive.OnlyWhenOffline)
	cfg.Keepalive.ICMP = cloneBoolPtr(d.cfg.Keepalive.ICMP)
	cfg.Keepalive.T8Probe = cloneBoolPtr(d.cfg.Keepalive.T8Probe)
	cfg.Terminals = append([]config.TerminalConfig(nil), d.cfg.Terminals...)
	cfg.Doors = append([]config.DoorConfig(nil), d.cfg.Doors...)
	for i := range cfg.Doors {
		cfg.Doors[i].AccessEnabled = cloneBoolPtr(cfg.Doors[i].AccessEnabled)
	}
	cfg.AccessGroups = append([]config.AccessGroupConfig(nil), d.cfg.AccessGroups...)
	for i := range cfg.AccessGroups {
		cfg.AccessGroups[i].Disabled = cloneBoolPtr(cfg.AccessGroups[i].Disabled)
	}
	cfg.AccessRules = append([]config.AccessRuleConfig(nil), d.cfg.AccessRules...)
	d.mu.Unlock()
	return cfg
}

// ReloadTerminals hot-reloads the daemon's configured TermProto terminals without
// restarting the UDP socket or interrupting unchanged terminals.
func (d *Daemon) ReloadTerminals(terminals []config.TerminalConfig) (int, int, int, error) {
	d.reloadMu.Lock()
	defer d.reloadMu.Unlock()

	added, updated, removed, err := d.engine.ReloadTerminals(terminals)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("reload terminals: %w", err)
	}
	d.mu.Lock()
	d.cfg.Terminals = append([]config.TerminalConfig(nil), terminals...)
	d.cfg.ApplyDefaults()
	d.mu.Unlock()
	return added, updated, removed, nil
}

func diffConfigSlice[K comparable, V any](oldSlice, newSlice []V, keyFn func(V) K, eqFn func(V, V) bool) (int, int, int) {
	oldByKey := make(map[K]V, len(oldSlice))
	for _, v := range oldSlice {
		oldByKey[keyFn(v)] = v
	}
	newByKey := make(map[K]struct{}, len(newSlice))
	var added, updated, removed int
	for _, v := range newSlice {
		k := keyFn(v)
		newByKey[k] = struct{}{}
		prev, existed := oldByKey[k]
		if !existed {
			added++
		} else if !eqFn(prev, v) {
			updated++
		}
	}
	for k := range oldByKey {
		if _, exists := newByKey[k]; !exists {
			removed++
		}
	}
	return added, updated, removed
}

// ReloadDoors updates the daemon's configured door definitions/overrides in memory.
func (d *Daemon) ReloadDoors(doors []config.DoorConfig) (int, int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	added, updated, removed := diffConfigSlice(d.cfg.Doors, doors, config.DoorConfig.TerminalAddress, doorConfigEqual)
	d.cfg.Doors = append([]config.DoorConfig(nil), doors...)
	return added, updated, removed
}

func doorConfigEqual(a, b config.DoorConfig) bool {
	accEq := (a.AccessEnabled == nil && b.AccessEnabled == nil) ||
		(a.AccessEnabled != nil && b.AccessEnabled != nil && *a.AccessEnabled == *b.AccessEnabled)
	return a.Name == b.Name &&
		a.GID == b.GID &&
		a.DID == b.DID &&
		a.Controller == b.Controller &&
		a.Type == b.Type &&
		accEq &&
		a.Disabled == b.Disabled
}

// ReloadAccessGroups updates the daemon's config-managed access groups in memory.
func (d *Daemon) ReloadAccessGroups(groups []config.AccessGroupConfig) (int, int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	added, updated, removed := diffConfigSlice(d.cfg.AccessGroups, groups, func(g config.AccessGroupConfig) int { return g.ID }, accessGroupConfigEqual)
	d.cfg.AccessGroups = append([]config.AccessGroupConfig(nil), groups...)
	return added, updated, removed
}

func accessGroupConfigEqual(a, b config.AccessGroupConfig) bool {
	disEq := (a.Disabled == nil && b.Disabled == nil) ||
		(a.Disabled != nil && b.Disabled != nil && *a.Disabled == *b.Disabled)
	return a.ID == b.ID && a.Code == b.Code && a.Name == b.Name && disEq
}

// ReloadAccessRules updates the daemon's config-managed access rules in memory.
func (d *Daemon) ReloadAccessRules(rules []config.AccessRuleConfig) (int, int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	added, updated, removed := diffConfigSlice(d.cfg.AccessRules, rules, config.AccessRuleConfig.EffectiveID, func(a, b config.AccessRuleConfig) bool { return a == b })
	d.cfg.AccessRules = append([]config.AccessRuleConfig(nil), rules...)
	return added, updated, removed
}

// ListOrders returns all retained orders for this daemon's client/stream.
func (d *Daemon) ListOrders() []orders.Order {
	return d.manager.ListOrders(d.cfg.ClientName, d.cfg.StreamName)
}

// Recorder returns the daemon's runtime-toggleable raw UDP I/O recorder.
func (d *Daemon) Recorder() *recorder.Recorder {
	return d.rec
}

// AuditTrail returns the daemon's runtime-toggleable config/terminal audit trail.
func (d *Daemon) AuditTrail() *audit.Trail {
	return d.auditTrail
}

// SetBufferMetrics attaches an optional TimeAccess catch-up buffer metrics source
// to the daemon's InfluxDB v2 sender (no-op if InfluxDB export is disabled).
func (d *Daemon) SetBufferMetrics(src influx.BufferMetricsSource) {
	if d.influxSender != nil {
		d.influxSender.SetBufferMetrics(src)
	}
}

// Health returns a point-in-time snapshot of all configured TermProto terminals.
func (d *Daemon) Health() []termproto.TerminalHealth {
	return d.engine.Health()
}

// DroppedPackets returns the total inbound UDP packets dropped due to full queues.
func (d *Daemon) DroppedPackets() uint64 {
	return d.engine.DroppedPackets()
}

// UDPAddr returns the bound TermProto UDP socket address (nil before Start).
func (d *Daemon) UDPAddr() net.Addr {
	return d.engine.LocalAddr()
}

// HelperAddr returns the bound TCP Helper XML address (nil if disabled or before Start).
func (d *Daemon) HelperAddr() net.Addr {
	if d.helperSrv == nil {
		return nil
	}
	return d.helperSrv.Addr()
}
