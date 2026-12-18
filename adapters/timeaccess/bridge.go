package TimeAccess

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	flagRegenerateAndSend = 5555
	flagSendOnly          = 5556
)

// Bridge synchronizes TimeAccess TimeAccess with TermProto-compatible terminals:
//   - Receives live bookings from Seki (in-memory or via TCP :3005) and inserts
//     them into TimeAccess (BUCHUNGSDATEI / ZUTRITTSDATEN) with optional bookings_*.dat audit log.
//   - Runs the scheduled provisioning push (SEND.REC, PARA.rec, DateTimeWrite, DST, ZUTRITT.*),
//     the 10s FLAGS (5555/5556) on-demand trigger poller, and the 1m AUSWEISWARTESCHLANGE poller.
type Bridge struct {
	cfg       Config
	store     Store
	transport Transport
	logger    *slog.Logger

	mu      sync.Mutex
	syncMu  sync.Mutex // serializes SyncNow / badge pushes
	auditMu sync.Mutex
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	started bool

	bookingsReceived atomic.Uint64
	bookingsStored   atomic.Uint64
	syncsCompleted   atomic.Uint64
	syncsFailed      atomic.Uint64
}

// NewBridge constructs a Bridge wiring cfg, store, and transport.
// If transport is nil, it automatically creates InMemoryTransport (ModeInMemory)
// or NetworkTransport (ModeNetwork) according to cfg.Mode.
func NewBridge(cfg Config, store Store, transport Transport, logger *slog.Logger) (*Bridge, error) {
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if store == nil {
		return nil, errors.New("TimeAccess: store is required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if transport == nil {
		switch cfg.Mode {
		case ModeInMemory:
			transport = NewInMemoryTransport(cfg, logger)
		case ModeNetwork:
			transport = NewNetworkTransport(cfg, logger)
		}
	}
	return &Bridge{
		cfg:       cfg,
		store:     store,
		transport: transport,
		logger:    logger.With("component", "TimeAccess-bridge", "mode", string(cfg.Mode)),
	}, nil
}

// Transport returns the underlying Transport (useful for inspecting bound test addresses).
func (b *Bridge) Transport() Transport {
	return b.transport
}

// Metrics returns counters for monitoring.
func (b *Bridge) Metrics() (received, stored, syncsOK, syncsErr uint64) {
	return b.bookingsReceived.Load(), b.bookingsStored.Load(), b.syncsCompleted.Load(), b.syncsFailed.Load()
}

// Start starts the transport and background polling/scheduling loops.
func (b *Bridge) Start(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.started {
		return nil
	}
	if b.cfg.WriteAuditLog && b.cfg.AuditDir != "" {
		if err := os.MkdirAll(b.cfg.AuditDir, 0o750); err != nil {
			return fmt.Errorf("create audit dir %q: %w", b.cfg.AuditDir, err)
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	if err := b.transport.Start(runCtx, b.HandleBooking); err != nil {
		cancel()
		return err
	}
	b.cancel = cancel
	b.started = true

	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		b.pollLoops(runCtx)
	}()
	return nil
}

// Stop stops background loops and the underlying Transport cleanly.
func (b *Bridge) Stop(ctx context.Context) error {
	b.mu.Lock()
	if !b.started {
		b.mu.Unlock()
		return nil
	}
	b.started = false
	cancel := b.cancel
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	b.wg.Wait()
	return b.transport.Stop(ctx)
}

// Run starts the bridge, blocks until ctx is canceled, and shuts down gracefully.
func (b *Bridge) Run(ctx context.Context) error {
	if err := b.Start(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return b.Stop(shutCtx)
}

// HandleBooking parses a raw TermProto record and persists it to TimeAccess
// (plus optional bookings_YYYYMMDD.dat audit log).
func (b *Bridge) HandleBooking(ctx context.Context, rawRecord string) error {
	b.bookingsReceived.Add(1)
	parsed, err := ParseBooking(rawRecord, b.cfg.Layout, time.Local)
	if err != nil {
		b.logger.Warn("ignoring unparseable booking record", "raw", rawRecord, "err", err)
		return nil
	}
	if parsed.Kind == BookingKindStatus {
		return nil
	}
	if b.cfg.WriteAuditLog && b.cfg.AuditDir != "" {
		b.appendAuditLine(parsed.Raw)
	}
	if err := b.store.InsertBooking(ctx, parsed); err != nil {
		b.logger.Error("failed inserting booking into SQL", "badge", parsed.BadgeID, "code", parsed.Code, "err", err)
		return err
	}
	b.bookingsStored.Add(1)
	return nil
}

func (b *Bridge) appendAuditLine(line string) {
	b.auditMu.Lock()
	defer b.auditMu.Unlock()
	fname := filepath.Join(b.cfg.AuditDir, fmt.Sprintf("bookings_%s.dat", time.Now().Format("20060102")))
	f, err := os.OpenFile(fname, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		b.logger.Warn("failed opening booking audit log", "path", fname, "err", err)
		return
	}
	_, _ = f.WriteString(line + "\r\n")
	_ = f.Close()
}

// SyncNow executes a full LegacyBridge provisioning provisioning cycle:
// MasterRecordDownload (SEND.REC) -> TransparentDataDownload (PARA.rec) ->
// DateTimeWrite -> DaylightSavingTime -> ParameterDownload (ZUTRITT.<TEINDEX>).
func (b *Bridge) SyncNow(ctx context.Context, badgeFilter []BadgeQueueItem) error {
	b.syncMu.Lock()
	defer b.syncMu.Unlock()

	terminals, err := b.store.LoadActiveTerminals(ctx)
	if err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("load terminals: %w", err)
	}
	employees, err := b.store.LoadActiveEmployees(ctx, badgeFilter)
	if err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("load employees: %w", err)
	}
	sendRec, err := BuildSendRec(employees, terminals)
	if err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("build SEND.REC: %w", err)
	}

	if _, err := b.transport.ExecuteOrder(ctx, OrderPayload{
		OrderType: "MasterRecordDownload",
		FileName:  "SEND.REC",
		Data:      sendRec,
		GID:       -1,
		DID:       -1,
	}); err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("MasterRecordDownload: %w", err)
	}

	// Partial badge-queue pushes only send SEND.REC; full syncs also send PARA.rec, time/DST, and ZUTRITT.*.
	if len(badgeFilter) > 0 {
		b.syncsCompleted.Add(1)
		_ = b.store.WriteEvent(ctx, 3, fmt.Sprintf("TimeAccess-seki: partial badge push complete (%d employees)", len(employees)))
		return nil
	}

	if _, err := b.transport.ExecuteOrder(ctx, OrderPayload{
		OrderType: "TransparentDataDownload",
		FileName:  "PARA.rec",
		Data:      BuildParaRec(),
		GID:       -1,
		DID:       -1,
	}); err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("TransparentDataDownload PARA.rec: %w", err)
	}

	if b.cfg.SendDateTime {
		if _, err := b.transport.ExecuteOrder(ctx, OrderPayload{
			OrderType:  "DateTimeWrite",
			Subcommand: "SystemSeconds",
			GID:        -1,
			DID:        -1,
		}); err != nil {
			b.syncsFailed.Add(1)
			return fmt.Errorf("DateTimeWrite: %w", err)
		}
	}

	if b.cfg.SendDST {
		if _, err := b.transport.ExecuteOrder(ctx, OrderPayload{
			OrderType: "DaylightSavingTime",
			GID:       -1,
			DID:       -1,
		}); err != nil {
			b.syncsFailed.Add(1)
			return fmt.Errorf("DaylightSavingTime: %w", err)
		}
	}

	rules, err := b.store.LoadAccessRules(ctx)
	if err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("load access rules: %w", err)
	}
	zutrittFiles := BuildZutrittFiles(rules, terminals)

	termByIdx := make(map[int]Terminal, len(terminals))
	for _, t := range terminals {
		termByIdx[t.Index] = t
	}
	indices := make([]int, 0, len(zutrittFiles))
	for idx := range zutrittFiles {
		indices = append(indices, idx)
	}
	sort.Ints(indices)

	for _, idx := range indices {
		term := termByIdx[idx]
		_, gid, did, ok := term.TermProtoAddress()
		if !ok {
			continue
		}
		if _, err := b.transport.ExecuteOrder(ctx, OrderPayload{
			OrderType: "ParameterDownload",
			Extension: "IgnoreProgramNumber,RemoveHostSection",
			FileName:  fmt.Sprintf("ZUTRITT.%d", idx),
			Data:      zutrittFiles[idx],
			GID:       gid,
			DID:       did,
		}); err != nil {
			b.syncsFailed.Add(1)
			return fmt.Errorf("ParameterDownload ZUTRITT.%d: %w", idx, err)
		}
	}

	b.syncsCompleted.Add(1)
	_ = b.store.WriteEvent(ctx, 3, fmt.Sprintf("TimeAccess-seki: full terminal sync complete (%d employees, %d ZUTRITT files)", len(employees), len(indices)))
	return nil
}

func (b *Bridge) pollLoops(ctx context.Context) {
	flagTick := time.NewTicker(b.cfg.PollFlagsInterval.Std())
	defer flagTick.Stop()
	badgeTick := time.NewTicker(b.cfg.BadgeQueueInterval.Std())
	defer badgeTick.Stop()
	schedTick := time.NewTicker(30 * time.Second)
	defer schedTick.Stop()

	lastSchedKey := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-flagTick.C:
			b.checkFlags(ctx)
		case <-badgeTick.C:
			b.checkBadgeQueue(ctx)
		case now := <-schedTick.C:
			hhmm := now.Format("15:04")
			key := now.Format("2006-01-02 ") + hhmm
			if key == lastSchedKey {
				continue
			}
			for _, want := range b.cfg.SyncTimes {
				if want == hhmm {
					lastSchedKey = key
					b.logger.Info("starting scheduled provisioning sync", "time", hhmm)
					if err := b.SyncNow(ctx, nil); err != nil {
						b.logger.Error("scheduled provisioning sync failed", "err", err)
					}
					break
				}
			}
		}
	}
}

func (b *Bridge) checkFlags(ctx context.Context) {
	for _, flnr := range []int{flagRegenerateAndSend, flagSendOnly} {
		fired, err := b.store.PollAndClearFlag(ctx, flnr)
		if err != nil {
			b.logger.Warn("poll FLAGS failed", "flnr", flnr, "err", err)
			continue
		}
		if fired {
			b.logger.Info("on-demand sync triggered via SQL FLAGS", "flnr", flnr)
			if err := b.SyncNow(ctx, nil); err != nil {
				b.logger.Error("on-demand sync failed", "flnr", flnr, "err", err)
			}
		}
	}
}

func (b *Bridge) checkBadgeQueue(ctx context.Context) {
	items, err := b.store.PopBadgeQueue(ctx)
	if err != nil {
		b.logger.Warn("poll AUSWEISWARTESCHLANGE failed", "err", err)
		return
	}
	if len(items) == 0 {
		return
	}
	b.logger.Info("pushing immediate badge updates", "count", len(items))
	if err := b.SyncNow(ctx, items); err != nil {
		b.logger.Error("immediate badge push failed", "err", err)
	}
}
