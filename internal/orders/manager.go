package orders

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/internal/TermProto"
	"github.com/otuschhoff/seki/internal/config"
)

// RecordSender abstracts TermProto.Engine for clean dependency injection and testing.
type RecordSender interface {
	SendRecord(ctx context.Context, TermProtoAddr string, record string) (uint16, string, error)
	SendToGIDDID(ctx context.Context, gid, did int, record string) (uint16, string, error)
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

// ControlPlane is the Go-native in-process interface between Helper (TCP :3001)
// and Server (order queue + TermProto engine) via an in-process Go interface.
type ControlPlane interface {
	Clients() []string
	Streams(client string) []string
	StartStream(ctx context.Context, client, stream string) error
	SubmitOrder(ctx context.Context, req OrderRequest) (Order, error)
	ReadOrderStatus(client, stream, orderID string) (Order, bool)
	ListOrders(client, stream string) []Order
	DeleteOrderFile(client, stream string) error
	SendDataRecord(ctx context.Context, client, stream string, gid, did int, record string) error
	StreamHealth() []TermProto.TerminalHealth
}

// Manager implements ControlPlane, executing queued orders sequentially against RecordSender.
type Manager struct {
	cfg    config.Config
	store  *Store
	sender RecordSender
	logger *slog.Logger

	queue  chan string
	seq    atomic.Uint64
	wg     sync.WaitGroup
	cancel context.CancelFunc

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
		queue:  make(chan string, 128),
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
func (m *Manager) Stop() {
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

func (m *Manager) StartStream(_ context.Context, client, stream string) error {
	if !strings.EqualFold(client, m.cfg.ClientName) || !strings.EqualFold(stream, m.cfg.StreamName) {
		return fmt.Errorf("unknown client/stream %s/%s", client, stream)
	}
	// Stream is always active while the daemon runs.
	return nil
}

func (m *Manager) SubmitOrder(_ context.Context, req OrderRequest) (Order, error) {
	if req.Client == "" {
		req.Client = m.cfg.ClientName
	}
	if req.Stream == "" {
		req.Stream = m.cfg.StreamName
	}
	if !strings.EqualFold(req.Client, m.cfg.ClientName) || !strings.EqualFold(req.Stream, m.cfg.StreamName) {
		return Order{}, fmt.Errorf("unknown client/stream %s/%s", req.Client, req.Stream)
	}
	now := time.Now().UTC()
	n := m.seq.Add(1)
	id := fmt.Sprintf("ORDER_%s%03d_%d", now.Format("20060102150405"), now.Nanosecond()/1e6, n)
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
	m.ordersTotal.Add(1)
	select {
	case m.queue <- id:
	default:
		return Order{}, errors.New("order queue full")
	}
	return o, nil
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
	if !strings.EqualFold(client, m.cfg.ClientName) || !strings.EqualFold(stream, m.cfg.StreamName) {
		return fmt.Errorf("unknown client/stream %s/%s", client, stream)
	}
	_, _, err := m.sender.SendToGIDDID(ctx, gid, did, record)
	return err
}

func (m *Manager) StreamHealth() []TermProto.TerminalHealth {
	return m.sender.Health()
}

func (m *Manager) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case id := <-m.queue:
			m.executeOrder(ctx, id)
		}
	}
}

func (m *Manager) executeOrder(ctx context.Context, id string) {
	o, ok := m.store.Get(id)
	if !ok {
		return
	}
	o.State = StateRunning
	o.StartedAt = time.Now().UTC()
	_ = m.store.Put(o)

	err := m.runOrderFile(ctx, &o)
	o.FinishedAt = time.Now().UTC()
	if err != nil {
		o.State = StateFinishedError
		o.ErrorMessage = err.Error()
		m.ordersFailed.Add(1)
		m.logger.Error("order failed", "order_id", o.ID, "file", o.File, "err", err)
	} else {
		o.State = StateFinishedOK
		m.logger.Info("order finished OK", "order_id", o.ID, "file", o.File, "records_sent", o.RecordsSent)
	}
	_ = m.store.Put(o)
}

func (m *Manager) runOrderFile(ctx context.Context, o *Order) error {
	if o.File == "" {
		return errors.New("order has no file path")
	}
	split, err := SplitFile(o.File)
	if err != nil {
		return err
	}

	// Write audit copies in UTF-16 BE with BOM audit layout.
	suffix := "parameterDown"
	if strings.Contains(strings.ToLower(o.OrderType), "master") || strings.EqualFold(filepath.Base(o.File), "SEND.REC") {
		suffix = "masterRecordDown"
	}
	auditDir := filepath.Join(m.cfg.DataDir, o.Client, suffix)
	if err := WriteAuditFiles(auditDir, suffix, split.ByAddress); err != nil {
		m.logger.Warn("failed writing audit split files", "err", err)
	}

	// Filter to specific GID/DID if requested.
	targetAddr := ""
	if o.GID >= 0 && o.DID >= 0 {
		targetAddr = string([]byte{byte(64 + o.GID), byte(64 + o.DID)})
	}

	for addr, lines := range split.ByAddress {
		if targetAddr != "" && addr != targetAddr {
			continue
		}
		o.RecordsTotal += len(lines)
	}

	var errs []error
	for addr, lines := range split.ByAddress {
		if targetAddr != "" && addr != targetAddr {
			continue
		}
		for _, rec := range lines {
			status, _, err := m.sender.SendRecord(ctx, addr, rec)
			if err != nil {
				if errors.Is(err, TermProto.ErrUnknownTerminal) {
					// Ignore records targeting disabled/retired terminals in SEND.REC.
					m.logger.Debug("skipping record for unconfigured terminal", "addr", addr)
					break
				}
				errs = append(errs, fmt.Errorf("addr %q: %w", addr, err))
				break
			}
			if status != 0 {
				errs = append(errs, fmt.Errorf("addr %q returned non-zero AckStatus=%d", addr, status))
				break
			}
			o.RecordsSent++
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) backupLoop(ctx context.Context) {
	t, err := time.Parse("15:04", m.cfg.BackupTime)
	if err != nil {
		return
	}
	for {
		now := time.Now()
		next := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
		if !next.After(now) {
			next = next.Add(24 * time.Hour)
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			m.logger.Info("nightly parameter backup triggered", "scheduled", m.cfg.BackupTime)
			for _, h := range m.sender.Health() {
				if h.Online {
					m.logger.Info("nightly backup check", "terminal", h.Name, "tid", h.TerminalID, "online", h.Online)
				}
			}
		}
	}
}
