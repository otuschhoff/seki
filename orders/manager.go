package orders

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/termproto"
)

const (
	orderQueueCapacity   = 128
	defaultOrderTimeout  = 5 * time.Minute
	maxBatchSampleErrors = 5
	hoursPerDay          = 24
	nanosPerMilli        = 1_000_000

	// Normalized Seki order types (compared case-insensitively).
	orderTypeMasterRecord                 = "masterrecorddownload"
	orderTypeDateTimeWrite                = "datetimewrite"
	orderTypeDaylightSavingTime           = "daylightsavingtime"
	orderTypeShutdownStream               = "shutdownstream"
	orderTypeTransparentData              = "transparentdatadownload"
	orderTypeOperatingModeWrite           = "operatingmodewrite"
	orderTypeOperatingModeOnlineWrite     = "operatingmodeonlinewrite"
	orderTypeOperatingModeOfflineWrite    = "operatingmodeofflinewrite"
	orderTypeOperatingModeAutonomousWrite = "operatingmodeautonomouswrite"

	auditSuffixMasterRecord = "masterRecordDown"
	auditSuffixParameter    = "parameterDown"
	masterRecordFileName    = "SEND.REC"
)

type coalesceKey struct {
	orderType  string
	subcommand string
	gid        int
	did        int
}

// ErrManagerStopped is returned when SubmitOrder is called after Manager.Stop.
var ErrManagerStopped = errors.New("orders: manager stopped")

// RecordSender abstracts termproto.Engine for clean dependency injection and testing.
//
//nolint:interfacebloat // 6-method cohesive abstraction of termproto.Engine capabilities required by Manager
type RecordSender interface {
	SendRecord(ctx context.Context, termprotoAddr string, record string) (uint16, string, error)
	SendToGIDDID(ctx context.Context, gid, did int, record string) (uint16, string, error)
	Addresses() []string
	ControllerKey(termprotoAddr string) string
	IsDSTExtended(termprotoAddr string) bool
	Health() []termproto.TerminalHealth
}

// OrderRequest is submitted by helperxml.Server (in-process order submission)
// or directly in-process by an embedding adapter.
// When Data is non-empty, the order executes directly from memory without reading File from disk
// (File may still be set as a descriptive label such as "SEND.REC" or "ZUTRITT.0").
type OrderRequest struct {
	Client     string
	Stream     string
	OrderType  string
	Subcommand string
	File       string
	Data       []byte // optional in-memory staging payload (takes precedence over File)
	GID        int    // -1 means all terminals in file
	DID        int    // -1 means all terminals in file
}

// Manager executes queued orders sequentially against RecordSender and serves
// stream/order control operations via an in-process Go interface.
type Manager struct {
	cfg            config.Config
	stagingRootAbs string
	loc            *time.Location
	store          *Store
	sender         RecordSender
	logger         *slog.Logger

	queue          chan string
	lastOrderMS    atomic.Int64
	orderTimeoutNS atomic.Int64
	pendingMu      sync.Mutex
	pendingSync    map[coalesceKey]string
	lifecycleMu    sync.Mutex
	started        bool
	wg             sync.WaitGroup
	cancel         context.CancelFunc
	stopped        atomic.Bool

	ordersTotal  atomic.Uint64
	ordersFailed atomic.Uint64
}

// NewManager creates an orders.Manager backed by store and sender.
func NewManager(cfg config.Config, store *Store, sender RecordSender, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	var stagingRootAbs string
	if strings.TrimSpace(cfg.StagingDir) != "" {
		if abs, err := filepath.Abs(cfg.StagingDir); err == nil {
			stagingRootAbs = abs
		}
	}
	m := &Manager{
		cfg:            cfg,
		stagingRootAbs: stagingRootAbs,
		loc:            cfg.Location(),
		store:          store,
		sender:         sender,
		logger:         logger.With("component", "orders"),
		queue:          make(chan string, orderQueueCapacity),
		pendingSync:    make(map[coalesceKey]string),
	}
	m.orderTimeoutNS.Store(int64(defaultOrderTimeout))
	return m
}

// SetOrderTimeout overrides the per-order execution timeout (default 5m).
// Non-positive durations are ignored.
func (m *Manager) SetOrderTimeout(d time.Duration) {
	if d > 0 {
		m.orderTimeoutNS.Store(int64(d))
	}
}

func (m *Manager) orderTimeout() time.Duration {
	if ns := m.orderTimeoutNS.Load(); ns > 0 {
		return time.Duration(ns)
	}
	return defaultOrderTimeout
}

func makeCoalesceKey(orderType, subcommand string, gid, did int) (coalesceKey, bool) {
	norm := strings.ToLower(strings.TrimSpace(orderType))
	if norm != orderTypeDateTimeWrite && norm != orderTypeDaylightSavingTime {
		return coalesceKey{}, false
	}
	return coalesceKey{
		orderType:  norm,
		subcommand: strings.ToLower(strings.TrimSpace(subcommand)),
		gid:        gid,
		did:        did,
	}, true
}

// Start launches the order execution worker and optional nightly backup scheduler.
// Calling Start multiple times or after Stop is a safe no-op.
func (m *Manager) Start(ctx context.Context) {
	m.lifecycleMu.Lock()
	if m.started || m.stopped.Load() {
		m.lifecycleMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	m.started = true

	m.wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				m.logger.ErrorContext(runCtx, "panic recovered in order worker", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		m.worker(runCtx)
	})

	if m.cfg.BackupTime != "" {
		m.wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					m.logger.ErrorContext(runCtx, "panic recovered in backup scheduler", "panic", r, "stack", string(debug.Stack()))
				}
			}()
			m.backupLoop(runCtx)
		})
	}
	m.lifecycleMu.Unlock()
}

// Stop waits for in-flight order processing to finish.
// Calling Stop multiple times is safe and idempotent.
func (m *Manager) Stop() {
	m.lifecycleMu.Lock()
	if !m.stopped.CompareAndSwap(false, true) {
		m.lifecycleMu.Unlock()
		return
	}
	cancel := m.cancel
	m.cancel = nil
	m.lifecycleMu.Unlock()

	if cancel != nil {
		cancel()
	}
	m.wg.Wait()
}

// Metrics returns total submitted and failed order counts.
func (m *Manager) Metrics() (uint64, uint64) {
	return m.ordersTotal.Load(), m.ordersFailed.Load()
}

// Clients returns the configured Seki client name (implementing ReadClients).
func (m *Manager) Clients() []string {
	return []string{m.cfg.ClientName}
}

// Streams returns the configured stream name when client matches (implementing ReadStreams).
func (m *Manager) Streams(client string) []string {
	if client != "" && !strings.EqualFold(client, m.cfg.ClientName) {
		return nil
	}
	return []string{m.cfg.StreamName}
}

func (m *Manager) validStream(client, stream string) error {
	if !strings.EqualFold(client, m.cfg.ClientName) || !strings.EqualFold(stream, m.cfg.StreamName) {
		return fmt.Errorf("unknown client/stream %s/%s", client, stream)
	}
	return nil
}

// StartStream validates that (client, stream) matches the active stream (implementing StartStream).
func (m *Manager) StartStream(_ context.Context, client, stream string) error {
	return m.validStream(client, stream)
}

func (m *Manager) validateOrderRequest(req *OrderRequest) error {
	if m.stopped.Load() {
		return ErrManagerStopped
	}
	if req.Client == "" {
		req.Client = m.cfg.ClientName
	}
	if req.Stream == "" {
		req.Stream = m.cfg.StreamName
	}
	if err := m.validStream(req.Client, req.Stream); err != nil {
		return err
	}
	if len(req.Data) > maxStagingFileSz {
		return fmt.Errorf("order data exceeds %d byte limit", maxStagingFileSz)
	}
	if len(req.Data) == 0 && req.File != "" {
		if _, err := m.stagingRelPath(req.File); err != nil {
			return err
		}
	}
	return nil
}

// SubmitOrder validates, persists, and enqueues req for sequential execution, returning
// an Order with a strictly 23-character "ORDER_YYYYMMDDHHMMSSmmm" section identifier.
// Redundant pending fileless sync orders (DateTimeWrite / DaylightSavingTime with the
// same GID/DID/Subcommand) are coalesced onto the already-queued pending Order so
// bursty callers share one terminal push while still observing its completion status.
func (m *Manager) SubmitOrder(ctx context.Context, req OrderRequest) (Order, error) {
	if err := m.validateOrderRequest(&req); err != nil {
		return Order{}, err
	}

	ck, coalesceable := makeCoalesceKey(req.OrderType, req.Subcommand, req.GID, req.DID)
	if coalesceable {
		m.pendingMu.Lock()
		if existingID, ok := m.pendingSync[ck]; ok {
			if existing, found := m.store.Get(existingID); found && existing.State == StatePending {
				m.pendingMu.Unlock()
				return existing, nil
			}
		}
		defer m.pendingMu.Unlock()
	}

	var dataCopy []byte
	if len(req.Data) > 0 {
		dataCopy = make([]byte, len(req.Data))
		copy(dataCopy, req.Data)
	}
	now := time.Now().UTC()
	id := m.nextOrderID(now)
	o := Order{
		ID:         id,
		Client:     m.cfg.ClientName,
		Stream:     m.cfg.StreamName,
		OrderType:  req.OrderType,
		Subcommand: req.Subcommand,
		File:       req.File,
		Data:       dataCopy,
		GID:        req.GID,
		DID:        req.DID,
		State:      StatePending,
		CreatedAt:  now,
	}
	if err := m.store.Put(o); err != nil {
		return Order{}, fmt.Errorf("persist order: %w", err)
	}
	select {
	case <-ctx.Done():
		m.rollbackUnqueuedOrder(ctx, id)
		return Order{}, fmt.Errorf("submit order canceled: %w", ctx.Err())
	case m.queue <- id:
		if coalesceable {
			m.pendingSync[ck] = id
		}
		m.ordersTotal.Add(1)
		return o, nil
	default:
		m.rollbackUnqueuedOrder(ctx, id)
		return Order{}, errors.New("order queue full")
	}
}

func (m *Manager) rollbackUnqueuedOrder(ctx context.Context, id string) {
	if err := m.store.Delete(id); err != nil {
		m.logger.ErrorContext(ctx, "failed rolling back unqueued order", "order_id", id, "err", err)
	}
}

func (m *Manager) nextOrderID(now time.Time) string {
	// Legacy Bridge hard-truncates SectionName to 23 characters
	// ("ORDER_" + YYYYMMDDHHMMSSmmm = 23 chars) before calling ReadOrderStatus.
	ms := now.UnixMilli()
	for {
		prev := m.lastOrderMS.Load()
		next := ms
		if next <= prev {
			next = prev + 1
		}
		if m.lastOrderMS.CompareAndSwap(prev, next) {
			ts := time.UnixMilli(next).UTC()
			return fmt.Sprintf("ORDER_%s%03d", ts.Format("20060102150405"), ts.Nanosecond()/nanosPerMilli)
		}
	}
}

// ReadOrderStatus returns the Order matching orderID, or the most recent Order
// for (client, stream) when orderID is empty.
func (m *Manager) ReadOrderStatus(client, stream, orderID string) (Order, bool) {
	if orderID != "" {
		return m.store.Get(orderID)
	}
	return m.store.Latest(client, stream)
}

// ListOrders returns all retained Orders for (client, stream), newest first.
func (m *Manager) ListOrders(client, stream string) []Order {
	return m.store.List(client, stream)
}

// DeleteOrderFile clears all retained Orders for (client, stream).
func (m *Manager) DeleteOrderFile(client, stream string) error {
	return m.store.Clear(client, stream)
}

// SendDataRecord synchronously transmits record to the terminal at (gid, did).
func (m *Manager) SendDataRecord(ctx context.Context, client, stream string, gid, did int, record string) error {
	if err := m.validStream(client, stream); err != nil {
		return err
	}
	if _, _, err := m.sender.SendToGIDDID(ctx, gid, did, record); err != nil {
		return fmt.Errorf("send data record to %02d%02d: %w", gid, did, err)
	}
	return nil
}

// StreamHealth returns runtime health snapshots for all configured terminals.
func (m *Manager) StreamHealth() []termproto.TerminalHealth {
	return m.sender.Health()
}

// DroppedPackets returns the total inbound UDP datagrams dropped by the
// underlying TermProto engine when actor queues are full (0 if unsupported).
func (m *Manager) DroppedPackets() uint64 {
	if ds, ok := m.sender.(interface{ DroppedPackets() uint64 }); ok {
		return ds.DroppedPackets()
	}
	return 0
}
