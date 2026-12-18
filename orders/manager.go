package orders

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/config"
)

const (
	orderQueueCapacity = 128

	// TermProto-compatible wire commands.
	TermProtoResetRecordCmd = " -00"
	TermProtoDSTCmd         = " T8"
	TermProtoDateTimePrefix = " U1"
	TermProtoDateTimeLayout = "060102150405" // YYMMDDHHMMSS

	// Normalized Seki order types (compared case-insensitively).
	orderTypeDateTimeWrite      = "datetimewrite"
	orderTypeDaylightSavingTime = "daylightsavingtime"
	orderTypeShutdownStream     = "shutdownstream"
	orderTypeTransparentData    = "transparentdatadownload"

	auditSuffixMasterRecord = "masterRecordDown"
	auditSuffixParameter    = "parameterDown"
	masterRecordFileName    = "SEND.REC"
)

// ErrManagerStopped is returned when SubmitOrder is called after Manager.Stop.
var ErrManagerStopped = errors.New("orders: manager stopped")

// RecordSender abstracts TermProto.Engine for clean dependency injection and testing.
type RecordSender interface {
	SendRecord(ctx context.Context, TermProtoAddr string, record string) (uint16, string, error)
	SendToGIDDID(ctx context.Context, gid, did int, record string) (uint16, string, error)
	Addresses() []string
	ControllerKey(TermProtoAddr string) string
	Health() []TermProto.TerminalHealth
}

// OrderRequest is submitted by helperxml.Server (in-process order submission).
type OrderRequest struct {
	Client    string
	Stream    string
	OrderType string
	File      string
	GID       int // -1 means all terminals in file
	DID       int // -1 means all terminals in file
}

// Manager executes queued orders sequentially against RecordSender and serves
// stream/order control operations in-process via an in-process Go interface.
type Manager struct {
	cfg    config.Config
	store  *Store
	sender RecordSender
	logger *slog.Logger

	queue       chan string
	lastOrderMS atomic.Int64
	wg          sync.WaitGroup
	cancel      context.CancelFunc
	stopped     atomic.Bool

	ordersTotal  atomic.Uint64
	ordersFailed atomic.Uint64
}

// NewManager creates an orders.Manager backed by store and sender.
func NewManager(cfg config.Config, store *Store, sender RecordSender, logger *slog.Logger) *Manager {
	if logger == nil {
		logger = slog.Default()
	}
	return &Manager{
		cfg:    cfg,
		store:  store,
		sender: sender,
		logger: logger.With("component", "orders"),
		queue:  make(chan string, orderQueueCapacity),
	}
}

// Start launches the order execution worker and optional nightly backup scheduler.
func (m *Manager) Start(ctx context.Context) {
	runCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.worker(runCtx)
	}()

	if m.cfg.BackupTime != "" {
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			m.backupLoop(runCtx)
		}()
	}
}

// Stop waits for in-flight order processing to finish.
// Calling Stop multiple times is safe and idempotent.
func (m *Manager) Stop() {
	if !m.stopped.CompareAndSwap(false, true) {
		return
	}
	if m.cancel != nil {
		m.cancel()
	}
	m.wg.Wait()
}

// Metrics returns total submitted and failed order counts.
func (m *Manager) Metrics() (total, failed uint64) {
	return m.ordersTotal.Load(), m.ordersFailed.Load()
}

func (m *Manager) Clients() []string {
	return []string{m.cfg.ClientName}
}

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

func (m *Manager) StartStream(_ context.Context, client, stream string) error {
	return m.validStream(client, stream)
}

func (m *Manager) SubmitOrder(ctx context.Context, req OrderRequest) (Order, error) {
	if m.stopped.Load() {
		return Order{}, ErrManagerStopped
	}
	if req.Client == "" {
		req.Client = m.cfg.ClientName
	}
	if req.Stream == "" {
		req.Stream = m.cfg.StreamName
	}
	if err := m.validStream(req.Client, req.Stream); err != nil {
		return Order{}, err
	}
	if req.File != "" {
		if _, err := m.stagingRelPath(req.File); err != nil {
			return Order{}, err
		}
	}
	now := time.Now().UTC()
	id := m.nextOrderID(now)
	o := Order{
		ID:        id,
		Client:    m.cfg.ClientName,
		Stream:    m.cfg.StreamName,
		OrderType: req.OrderType,
		File:      req.File,
		GID:       req.GID,
		DID:       req.DID,
		State:     StatePending,
		CreatedAt: now,
	}
	if err := m.store.Put(o); err != nil {
		return Order{}, fmt.Errorf("persist order: %w", err)
	}
	select {
	case <-ctx.Done():
		if delErr := m.store.Delete(id); delErr != nil {
			m.logger.Error("failed rolling back canceled order", "order_id", id, "err", delErr)
		}
		return Order{}, ctx.Err()
	case m.queue <- id:
		m.ordersTotal.Add(1)
		return o, nil
	default:
		if delErr := m.store.Delete(id); delErr != nil {
			m.logger.Error("failed rolling back unqueued order", "order_id", id, "err", delErr)
		}
		return Order{}, errors.New("order queue full")
	}
}

func (m *Manager) nextOrderID(now time.Time) string {
	// TimeAccess LegacyBridge hard-truncates SectionName to 23 characters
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
			return fmt.Sprintf("ORDER_%s%03d", ts.Format("20060102150405"), ts.Nanosecond()/1e6)
		}
	}
}

func (m *Manager) ReadOrderStatus(client, stream, orderID string) (Order, bool) {
	if orderID != "" {
		return m.store.Get(orderID)
	}
	return m.store.Latest(client, stream)
}

func (m *Manager) ListOrders(client, stream string) []Order {
	return m.store.List(client, stream)
}

func (m *Manager) DeleteOrderFile(client, stream string) error {
	return m.store.Clear(client, stream)
}

func (m *Manager) SendDataRecord(ctx context.Context, client, stream string, gid, did int, record string) error {
	if err := m.validStream(client, stream); err != nil {
		return err
	}
	_, _, err := m.sender.SendToGIDDID(ctx, gid, did, record)
	return err
}

func (m *Manager) StreamHealth() []TermProto.TerminalHealth {
	return m.sender.Health()
}
