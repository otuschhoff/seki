// Package seki provides a composable, pure-Go library for running a unified
// TermProto terminal server and Helper (UDP TermProto :30464, TCP :3001
// Helper XML, TCP :3005 booking push, order staging, and Prometheus/healthz
// observability) inside any Go application.
package seki

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"runtime/debug"
	"sync"
	"time"

	"github.com/otuschhoff/seki/apppush"
	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/helperxml"
	"github.com/otuschhoff/seki/observability"
	"github.com/otuschhoff/seki/orders"
)

const (
	// DefaultShutdownTimeout is the default graceful shutdown deadline used by Daemon.Run.
	DefaultShutdownTimeout = 15 * time.Second
	defaultOrdersFile      = "orders.json"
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
	extraSinks      []TermProto.BookingSink
	helperEnabled   *bool
	obsEnabled      *bool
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

// WithBookingSink registers an in-process callback invoked for every live
// terminal booking BEFORE DataEightAck is sent back to the hardware terminal.
// Returning a non-nil error withholds the ACK so the terminal retries.
// Multiple WithBookingSink options may be supplied and run in registration order.
func WithBookingSink(sink TermProto.BookingSink) Option {
	return func(o *daemonOpts) {
		if sink != nil {
			o.extraSinks = append(o.extraSinks, sink)
		}
	}
}

// WithHelperServer enables or disables the TCP :3001 Helper XML listener.
// Embedding apps that drive orders directly via Go methods can disable it.
func WithHelperServer(enabled bool) Option {
	return func(o *daemonOpts) {
		o.helperEnabled = &enabled
	}
}

// WithObservability enables or disables the standalone HTTP /healthz + /metrics
// listener. Even when disabled, Daemon.HTTPHandler() remains usable for mounting
// onto an existing application HTTP router.
func WithObservability(enabled bool) Option {
	return func(o *daemonOpts) {
		o.obsEnabled = &enabled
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
// TCP server, optional LegacyBridge booking push client, and observability
// endpoints into a single lifecycle-managed service.
type Daemon struct {
	cfg             config.Config
	logger          *slog.Logger
	shutdownTimeout time.Duration
	helperEnabled   bool
	obsEnabled      bool

	pushClient *apppush.Client
	engine     *TermProto.Engine
	manager    *orders.Manager
	helperSrv  *helperxml.Server
	obsSrv     *observability.Server

	mu      sync.Mutex
	started bool
	stopped bool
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
	if o.readOnlySet {
		cfg.ReadOnly = o.readOnly
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}

	helperEnabled := cfg.HelperListen != ""
	if o.helperEnabled != nil {
		helperEnabled = *o.helperEnabled
	}
	if helperEnabled && cfg.HelperListen == "" {
		return nil, errors.New("seki: WithHelperServer(true) requires non-empty config.HelperListen")
	}

	obsEnabled := cfg.MetricsAddr != ""
	if o.obsEnabled != nil {
		obsEnabled = *o.obsEnabled
	}
	if obsEnabled && cfg.MetricsAddr == "" {
		return nil, errors.New("seki: WithObservability(true) requires non-empty config.MetricsAddr")
	}

	if cfg.AppPush.ClientName == "" {
		cfg.AppPush.ClientName = cfg.ClientName
	}
	if cfg.AppPush.StreamName == "" {
		cfg.AppPush.StreamName = cfg.StreamName
	}
	pushClient, err := apppush.NewClient(cfg.AppPush, cfg.DataDir, o.logger)
	if err != nil {
		return nil, err
	}

	sink := composeBookingSinks(o.logger, pushClient.HandleBooking, o.extraSinks)
	engine, err := TermProto.NewEngine(cfg, sink, o.logger)
	if err != nil {
		pushClient.Stop()
		return nil, err
	}

	store, err := orders.NewStore(filepath.Join(cfg.DataDir, defaultOrdersFile))
	if err != nil {
		pushClient.Stop()
		return nil, err
	}

	mgr := orders.NewManager(cfg, store, engine, o.logger)

	var helperSrv *helperxml.Server
	if helperEnabled {
		helperSrv = helperxml.NewServer(cfg.HelperListen, mgr, mgr, o.logger)
	}
	obsSrv := observability.NewServer(cfg.MetricsAddr, mgr, mgr, pushClient, o.logger)

	return &Daemon{
		cfg:             cfg,
		logger:          o.logger,
		shutdownTimeout: o.shutdownTimeout,
		helperEnabled:   helperEnabled,
		obsEnabled:      obsEnabled,
		pushClient:      pushClient,
		engine:          engine,
		manager:         mgr,
		helperSrv:       helperSrv,
		obsSrv:          obsSrv,
	}, nil
}

func composeBookingSinks(logger *slog.Logger, primary TermProto.BookingSink, extras []TermProto.BookingSink) TermProto.BookingSink {
	if len(extras) == 0 {
		return primary
	}
	return func(ctx context.Context, ev TermProto.BookingEvent) error {
		// Run custom embedding sinks first so a failure/panic withholds DataEightAck
		// without duplicating entries in the local spool / LegacyBridge push.
		for _, fn := range extras {
			if err := callBookingSinkSafely(logger, fn, ctx, ev); err != nil {
				return err
			}
		}
		return primary(ctx, ev)
	}
}

func callBookingSinkSafely(logger *slog.Logger, fn TermProto.BookingSink, ctx context.Context, ev TermProto.BookingEvent) (err error) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error("panic recovered in custom BookingSink", "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("custom booking sink panic: %v", r)
		}
	}()
	return fn(ctx, ev)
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

	d.pushClient.Start(ctx)
	if err := d.engine.Start(ctx); err != nil {
		d.pushClient.Stop()
		d.stopped = true
		return err
	}
	d.manager.Start(ctx)

	if d.helperEnabled && d.helperSrv != nil {
		if err := d.helperSrv.Start(ctx); err != nil {
			d.rollbackStartLocked()
			return err
		}
	}
	if d.obsEnabled && d.obsSrv != nil {
		if err := d.obsSrv.Start(ctx); err != nil {
			d.rollbackStartLocked()
			return err
		}
	}
	d.started = true
	return nil
}

func (d *Daemon) rollbackStartLocked() {
	d.stopped = true
	shutCtx, cancel := context.WithTimeout(context.Background(), d.shutdownTimeout)
	defer cancel()
	if d.helperSrv != nil {
		_ = d.helperSrv.Stop()
	}
	d.manager.Stop()
	_ = d.engine.Stop(shutCtx)
	d.pushClient.Stop()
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
		d.pushClient.Stop()
		return nil
	}

	var errs []error
	if d.obsEnabled && d.obsSrv != nil {
		if err := d.obsSrv.Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("observability stop: %w", err))
		}
	}
	if d.helperEnabled && d.helperSrv != nil {
		if err := d.helperSrv.Stop(); err != nil {
			errs = append(errs, fmt.Errorf("helperxml stop: %w", err))
		}
	}
	d.manager.Stop()
	if err := d.engine.Stop(ctx); err != nil {
		errs = append(errs, fmt.Errorf("TermProto stop: %w", err))
	}
	d.pushClient.Stop()
	return errors.Join(errs...)
}

// Run starts the daemon, blocks until ctx is canceled, and performs a graceful
// shutdown bounded by the configured shutdown timeout.
func (d *Daemon) Run(ctx context.Context) error {
	if err := d.Start(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.Background(), d.shutdownTimeout)
	defer cancel()
	return d.Stop(shutCtx)
}

// SubmitOrder queues a Seki order (MasterRecordDownload, ParameterDownload,
// TransparentDataDownload, DateTimeWrite, DaylightSavingTime, etc.) in-process.
func (d *Daemon) SubmitOrder(ctx context.Context, req orders.OrderRequest) (orders.Order, error) {
	return d.manager.SubmitOrder(ctx, req)
}

// ReadOrderStatus returns the status of orderID (or the latest order if orderID == "").
func (d *Daemon) ReadOrderStatus(orderID string) (orders.Order, bool) {
	return d.manager.ReadOrderStatus(d.cfg.ClientName, d.cfg.StreamName, orderID)
}

// SendRecord synchronously delivers a TermProto record to the terminal at (gid, did).
func (d *Daemon) SendRecord(ctx context.Context, gid, did int, record string) error {
	return d.manager.SendDataRecord(ctx, d.cfg.ClientName, d.cfg.StreamName, gid, did, record)
}

// Config returns a copy of the daemon's active configuration.
func (d *Daemon) Config() config.Config {
	return d.cfg
}

// ListOrders returns all retained orders for this daemon's client/stream.
func (d *Daemon) ListOrders() []orders.Order {
	return d.manager.ListOrders(d.cfg.ClientName, d.cfg.StreamName)
}

// Health returns a point-in-time snapshot of all configured TermProto terminals.
func (d *Daemon) Health() []TermProto.TerminalHealth {
	return d.engine.Health()
}

// DroppedPackets returns the total inbound UDP packets dropped due to full queues.
func (d *Daemon) DroppedPackets() uint64 {
	return d.engine.DroppedPackets()
}

// HTTPHandler returns an http.Handler serving GET /healthz and GET /metrics for
// mounting onto an embedding application's HTTP server.
func (d *Daemon) HTTPHandler() http.Handler {
	return d.obsSrv.Handler()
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
