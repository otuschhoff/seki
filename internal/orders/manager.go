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

	"github.com/otuschhoff/seki/internal/TermProto"
	"github.com/otuschhoff/seki/internal/config"
)

const orderQueueCapacity = 128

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

// Manager executes queued orders sequentially against RecordSender and serves
// stream/order control operations in-process via an in-process Go interface.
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

func (m *Manager) validStream(client, stream string) error {
	if !strings.EqualFold(client, m.cfg.ClientName) || !strings.EqualFold(stream, m.cfg.StreamName) {
		return fmt.Errorf("unknown client/stream %s/%s", client, stream)
	}
	return nil
}

func (m *Manager) StartStream(_ context.Context, client, stream string) error {
	return m.validStream(client, stream)
}

func (m *Manager) SubmitOrder(_ context.Context, req OrderRequest) (Order, error) {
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
		if _, err := m.resolveStagingFile(req.File); err != nil {
			return Order{}, err
		}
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
	select {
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

func (m *Manager) worker(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			m.logger.Error("panic recovered in order worker", "panic", r, "stack", string(debug.Stack()))
		}
	}()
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
	if err := m.store.Put(o); err != nil {
		m.logger.Error("failed persisting Running order state", "order_id", o.ID, "err", err)
	}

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
	if err := m.store.Put(o); err != nil {
		m.logger.Error("failed persisting final order state", "order_id", o.ID, "state", o.State, "err", err)
	}
}

// resolveStagingFile validates that filePath resides within cfg.StagingDir when configured,
// preventing arbitrary host file reads via TCP :3001 WriteOrderDirect.
func (m *Manager) resolveStagingFile(filePath string) (string, error) {
	if strings.TrimSpace(filePath) == "" {
		return "", errors.New("order has no file path")
	}
	cleanTarget := filepath.Clean(filePath)
	if m.cfg.StagingDir == "" {
		return cleanTarget, nil
	}
	rootAbs, err := filepath.Abs(m.cfg.StagingDir)
	if err != nil {
		return "", fmt.Errorf("resolve staging_dir %q: %w", m.cfg.StagingDir, err)
	}
	if resolved, err := filepath.EvalSymlinks(rootAbs); err == nil {
		rootAbs = resolved
	}
	targetAbs := cleanTarget
	if !filepath.IsAbs(targetAbs) {
		targetAbs = filepath.Join(rootAbs, targetAbs)
	}
	if resolved, err := filepath.EvalSymlinks(targetAbs); err == nil {
		targetAbs = resolved
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("order file %q escapes configured staging_dir %q", filePath, m.cfg.StagingDir)
	}
	return targetAbs, nil
}

func (m *Manager) runOrderFile(ctx context.Context, o *Order) error {
	resolvedPath, err := m.resolveStagingFile(o.File)
	if err != nil {
		return err
	}
	split, err := SplitFile(resolvedPath)
	if err != nil {
		return err
	}

	// Write audit copies in UTF-16 BE with BOM audit layout.
	suffix := "parameterDown"
	if strings.Contains(strings.ToLower(o.OrderType), "master") || strings.EqualFold(filepath.Base(resolvedPath), "SEND.REC") {
		suffix = "masterRecordDown"
	}
	auditDir := filepath.Join(m.cfg.DataDir, o.Client, suffix)
	if err := WriteAuditFiles(auditDir, suffix, split.ByAddress); err != nil {
		m.logger.Warn("failed writing audit split files", "err", err)
	}

	// Filter to specific GID/DID if requested.
	targetAddr := ""
	if o.GID >= 0 && o.DID >= 0 {
		addr, err := TermProto.FormatAddress(o.GID, o.DID)
		if err != nil {
			return err
		}
		targetAddr = addr
	}

	type termBatch struct {
		addr  string
		lines []string
	}
	batches := make([]termBatch, 0, len(split.ByAddress))
	for addr, lines := range split.ByAddress {
		if targetAddr != "" && addr != targetAddr {
			continue
		}
		o.RecordsTotal += len(lines)
		batches = append(batches, termBatch{addr: addr, lines: lines})
	}

	// Fan out per-terminal pushes concurrently; each terminal has an independent actor.
	var (
		wg    sync.WaitGroup
		sent  atomic.Int64
		errMu sync.Mutex
		errs  []error
	)
	for _, b := range batches {
		batch := b
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, rec := range batch.lines {
				status, _, err := m.sender.SendRecord(ctx, batch.addr, rec)
				if err != nil {
					if errors.Is(err, TermProto.ErrUnknownTerminal) {
						m.logger.Debug("skipping record for unconfigured terminal", "addr", batch.addr)
						return
					}
					errMu.Lock()
					errs = append(errs, fmt.Errorf("addr %q: %w", batch.addr, err))
					errMu.Unlock()
					return
				}
				if status != 0 {
					errMu.Lock()
					errs = append(errs, fmt.Errorf("addr %q returned non-zero AckStatus=%d", batch.addr, status))
					errMu.Unlock()
					return
				}
				sent.Add(1)
			}
		}()
	}
	wg.Wait()
	o.RecordsSent = int(sent.Load())
	return errors.Join(errs...)
}

func (m *Manager) backupLoop(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			m.logger.Error("panic recovered in backupLoop", "panic", r, "stack", string(debug.Stack()))
		}
	}()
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
			// TODO: trigger TermProto parameter upload once wire command is verified in live pcap.
			m.logger.Info("nightly parameter backup hook triggered", "scheduled", m.cfg.BackupTime)
			for _, h := range m.sender.Health() {
				if h.Online {
					m.logger.Info("nightly backup check", "terminal", h.Name, "tid", h.TerminalID, "online", h.Online)
				}
			}
		}
	}
}
