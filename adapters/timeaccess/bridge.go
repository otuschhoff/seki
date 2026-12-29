package timeaccess

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/internal/fsutil"
)

const (
	// flagRegenerateAndSend (5555) and flagSendOnly (5556) are Legacy Bridge's
	// dbo.FLAGS.FLNR trigger codes for on-demand terminal provisioning.
	flagRegenerateAndSend = 5555
	flagSendOnly          = 5556
	eventLevelInfo        = 3
	schedTickInterval     = 30 * time.Second
	logPrefixRunes        = 4
	auditFileDateLayout   = "20060102"
)

// Bridge synchronizes SQL TimeAccess with TermProto-compatible terminals:
//   - Receives live bookings from Seki (in-memory or via TCP :3005) and inserts
//     them into TimeAccess (BUCHUNGSDATEI / ZUTRITTSDATEN) with optional bookings_*.dat audit log.
//   - Runs the scheduled provisioning push (SEND.REC, PARA.rec, DateTimeWrite, DST, ZUTRITT.*),
//     the 10s FLAGS (5555/5556) on-demand trigger poller, and the 1m AUSWEISWARTESCHLANGE poller.
type Bridge struct {
	cfg       Config
	loc       *time.Location
	store     Store
	transport Transport
	logger    *slog.Logger

	mu        sync.Mutex
	syncMu    sync.Mutex // serializes SyncNow / badge pushes
	auditMu   sync.Mutex
	auditDay  string
	auditFile *os.File
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	started   bool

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
		return nil, errors.New("timeaccess: store is required")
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
		loc:       cfg.Location(),
		store:     store,
		transport: transport,
		logger:    logger.With("component", "timeaccess-bridge", "mode", string(cfg.Mode)),
	}, nil
}

// Transport returns the underlying Transport (useful for inspecting bound test addresses).
//
//nolint:ireturn // Bridge is intentionally parameterized by the Transport interface
func (b *Bridge) Transport() Transport {
	return b.transport
}

// Metrics returns counters for monitoring.
func (b *Bridge) Metrics() (uint64, uint64, uint64, uint64) {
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
		if err := os.MkdirAll(b.cfg.AuditDir, fsutil.DirPerm); err != nil {
			return fmt.Errorf("create audit dir %q: %w", b.cfg.AuditDir, err)
		}
	}
	runCtx, cancel := context.WithCancel(ctx)
	if err := b.transport.Start(runCtx, b.HandleBooking); err != nil {
		cancel()
		return fmt.Errorf("start timeaccess transport: %w", err)
	}
	b.cancel = cancel
	b.started = true

	if b.isReadOnly() {
		b.logger.WarnContext(ctx, "read-only mode active: SQL FLAGS/badge-queue polling and scheduled syncs paused until mode changes")
	}
	b.wg.Go(func() {
		b.pollLoops(runCtx)
	})
	return nil
}

func (b *Bridge) terminalMode() string {
	if im, ok := b.transport.(*InMemoryTransport); ok {
		if d := im.Daemon(); d != nil {
			return d.TerminalMode()
		}
	}
	if b.cfg.Seki != nil {
		return b.cfg.Seki.EffectiveTerminalMode()
	}
	return config.TerminalModeActive
}

func (b *Bridge) isReadOnly() bool {
	return b.terminalMode() == config.TerminalModeReadOnly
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
	stopErr := b.transport.Stop(ctx)
	b.closeAuditFile()
	if stopErr != nil {
		return fmt.Errorf("stop timeaccess transport: %w", stopErr)
	}
	return nil
}

// Run starts the bridge, blocks until ctx is canceled, and shuts down gracefully.
func (b *Bridge) Run(ctx context.Context) error {
	if err := b.Start(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), seki.DefaultShutdownTimeout)
	defer cancel()
	return b.Stop(shutCtx)
}

// HandleBooking parses a raw TermProto record and persists it to TimeAccess
// (plus optional bookings_YYYYMMDD.dat audit log). Never logs raw employee badge PII.
func (b *Bridge) HandleBooking(ctx context.Context, rawRecord string) error {
	b.bookingsReceived.Add(1)
	parsed, err := ParseBooking(rawRecord, b.cfg.Layout, b.loc)
	if err != nil {
		b.logger.WarnContext(ctx, "ignoring unparseable booking record", "prefix", safePrefix(rawRecord, logPrefixRunes), "len", len(rawRecord), "err", err)
		return nil
	}
	if parsed.Kind == BookingKindStatus {
		return nil
	}
	if b.cfg.WriteAuditLog && b.cfg.AuditDir != "" {
		b.appendAuditLine(parsed.Raw)
	}
	if err := b.store.InsertBooking(ctx, parsed); err != nil {
		b.logger.ErrorContext(ctx, "failed inserting booking into SQL", "terminal", parsed.Terminal, "code", parsed.Code, "err", err)
		return fmt.Errorf("insert booking: %w", err)
	}
	b.bookingsStored.Add(1)
	return nil
}

func safePrefix(s string, maxRunes int) string {
	for n, i := 0, 0; i < len(s); {
		if n == maxRunes {
			return s[:i]
		}
		_, sz := utf8.DecodeRuneInString(s[i:])
		i += sz
		n++
	}
	return s
}

func (b *Bridge) ensureAuditFileLocked(day string) bool {
	if b.auditFile != nil && b.auditDay == day {
		return true
	}
	if b.auditFile != nil {
		if err := b.auditFile.Close(); err != nil {
			b.logger.Warn("failed closing previous booking audit log", "day", b.auditDay, "err", err)
		}
		b.auditFile = nil
	}
	prefix := strings.TrimSpace(b.cfg.AuditFilePrefix)
	if prefix == "" {
		prefix = DefaultAuditFilePrefix
	}
	fname := filepath.Join(b.cfg.AuditDir, fmt.Sprintf("%s_%s.dat", prefix, day))
	//nolint:gosec // G302: fsutil.FilePerm (0640) allows group-readable operational archive access
	f, err := os.OpenFile(fname, os.O_CREATE|os.O_WRONLY|os.O_APPEND, fsutil.FilePerm)
	if err != nil {
		b.logger.Warn("failed opening booking audit log", "path", fname, "err", err)
		return false
	}
	b.auditFile = f
	b.auditDay = day
	return true
}

func (b *Bridge) appendAuditLine(line string) {
	b.auditMu.Lock()
	defer b.auditMu.Unlock()
	day := time.Now().In(b.loc).Format(auditFileDateLayout)
	if !b.ensureAuditFileLocked(day) {
		return
	}
	if _, err := b.auditFile.WriteString(line + "\r\n"); err != nil {
		b.logger.Warn("failed writing booking audit log", "day", day, "err", err)
		_ = b.auditFile.Close()
		b.auditFile = nil
		b.auditDay = ""
	}
}

func (b *Bridge) closeAuditFile() {
	b.auditMu.Lock()
	defer b.auditMu.Unlock()
	if b.auditFile != nil {
		if err := b.auditFile.Close(); err != nil {
			b.logger.Warn("failed closing booking audit log", "day", b.auditDay, "err", err)
		}
		b.auditFile = nil
		b.auditDay = ""
	}
}

// SyncNow executes a full TimeAccess provisioning cycle:
// MasterRecordDownload (SEND.REC) -> TransparentDataDownload (PARA.rec) ->
// DateTimeWrite -> DaylightSavingTime -> ParameterDownload (ZUTRITT.<TEINDEX>).
func (b *Bridge) SyncNow(ctx context.Context, badgeFilter []BadgeQueueItem) error {
	if b.isReadOnly() {
		return errors.New("timeaccess bridge is in read-only mode: sync disabled")
	}
	b.syncMu.Lock()
	defer b.syncMu.Unlock()

	terminals, err := b.store.LoadActiveTerminals(ctx)
	if err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("load terminals: %w", err)
	}
	ApplyWideNameTypes(terminals, b.cfg.WideNameTerminalTypes)
	employees, err := b.store.LoadActiveEmployees(ctx, badgeFilter)
	if err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("load employees: %w", err)
	}

	// Fast native in-memory path: pass Go structs directly to the TermProto UDP engine
	// with zero LegacyBridge staging-file, UTF-16LE, or XML order serialization.
	if dp, ok := b.transport.(DirectProvisioner); ok {
		return b.syncDirect(ctx, dp, employees, terminals, badgeFilter)
	}

	sendRec, err := BuildSendRec(employees, terminals)
	if err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("build SEND.REC: %w", err)
	}

	if _, err = b.transport.ExecuteOrder(ctx, OrderPayload{
		OrderType: "MasterRecordDownload",
		FileName:  "SEND.REC",
		Data:      sendRec,
		GID:       AllTerminals,
		DID:       AllTerminals,
	}); err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("MasterRecordDownload: %w", err)
	}

	// Partial badge-queue pushes only send SEND.REC; full syncs also send PARA.rec, time/DST, and ZUTRITT.*.
	if len(badgeFilter) > 0 {
		b.syncsCompleted.Add(1)
		if err = b.store.WriteEvent(ctx, eventLevelInfo, fmt.Sprintf("timeaccess-seki: partial badge push complete (%d employees)", len(employees))); err != nil {
			b.logger.WarnContext(ctx, "failed writing SQL EREIGNIS event", "err", err)
		}
		return nil
	}

	return b.syncNetworkFullTail(ctx, employees, terminals)
}

func (b *Bridge) syncNetworkFullTail(ctx context.Context, employees []Employee, terminals []Terminal) error {
	if _, err := b.transport.ExecuteOrder(ctx, OrderPayload{
		OrderType: "TransparentDataDownload",
		FileName:  "PARA.rec",
		Data:      BuildParaRec(),
		GID:       AllTerminals,
		DID:       AllTerminals,
	}); err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("TransparentDataDownload PARA.rec: %w", err)
	}

	if b.cfg.SendDateTime {
		if _, err := b.transport.ExecuteOrder(ctx, OrderPayload{
			OrderType:  "DateTimeWrite",
			Subcommand: "SystemSeconds",
			GID:        AllTerminals,
			DID:        AllTerminals,
		}); err != nil {
			b.syncsFailed.Add(1)
			return fmt.Errorf("DateTimeWrite: %w", err)
		}
	}

	if b.cfg.SendDST {
		if _, err := b.transport.ExecuteOrder(ctx, OrderPayload{
			OrderType: "DaylightSavingTime",
			GID:       AllTerminals,
			DID:       AllTerminals,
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
		_, gid, did, ok := term.TerminalAddress()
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
	if err := b.store.WriteEvent(ctx, eventLevelInfo, fmt.Sprintf("timeaccess-seki: full terminal sync complete (%d employees, %d ZUTRITT files)", len(employees), len(indices))); err != nil {
		b.logger.WarnContext(ctx, "failed writing SQL EREIGNIS event", "err", err)
	}
	return nil
}

func (b *Bridge) syncDirect(ctx context.Context, dp DirectProvisioner, employees []Employee, terminals []Terminal, badgeFilter []BadgeQueueItem) error {
	fullSync := len(badgeFilter) == 0
	if b.terminalMode() == config.TerminalModeManualConfirm {
		if im, ok := b.transport.(*InMemoryTransport); ok {
			return b.stageDirectSync(ctx, im, employees, terminals, fullSync)
		}
	}
	if err := dp.SyncMasterRecords(ctx, employees, terminals, fullSync); err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("direct SyncMasterRecords: %w", err)
	}
	if !fullSync {
		b.syncsCompleted.Add(1)
		if err := b.store.WriteEvent(ctx, eventLevelInfo, fmt.Sprintf("sekid: partial badge push complete (%d employees)", len(employees))); err != nil {
			b.logger.WarnContext(ctx, "failed writing SQL EREIGNIS event", "err", err)
		}
		return nil
	}

	if err := dp.BroadcastCommit(ctx); err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("direct BroadcastCommit: %w", err)
	}
	now := time.Now().In(b.loc)
	if b.cfg.SendDateTime {
		if err := dp.SyncDateTime(ctx, now); err != nil {
			b.syncsFailed.Add(1)
			return fmt.Errorf("direct SyncDateTime: %w", err)
		}
	}
	if b.cfg.SendDST {
		if err := dp.SyncDST(ctx, now); err != nil {
			b.syncsFailed.Add(1)
			return fmt.Errorf("direct SyncDST: %w", err)
		}
	}

	rules, err := b.store.LoadAccessRules(ctx)
	if err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("load access rules: %w", err)
	}
	termCount, err := dp.SyncAccessRules(ctx, rules, terminals)
	if err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("direct SyncAccessRules: %w", err)
	}

	b.syncsCompleted.Add(1)
	if err := b.store.WriteEvent(ctx, eventLevelInfo, fmt.Sprintf("sekid: full terminal sync complete (%d employees, %d access-rule terminals)", len(employees), termCount)); err != nil {
		b.logger.WarnContext(ctx, "failed writing SQL EREIGNIS event", "err", err)
	}
	return nil
}

func (b *Bridge) stageDirectSync(ctx context.Context, im *InMemoryTransport, employees []Employee, terminals []Terminal, fullSync bool) error {
	var rules []AccessRule
	if fullSync {
		var err error
		rules, err = b.store.LoadAccessRules(ctx)
		if err != nil {
			b.syncsFailed.Add(1)
			return fmt.Errorf("load access rules for staging: %w", err)
		}
	}
	ch, err := im.StageSync(employees, terminals, rules, fullSync, b.cfg.SendDateTime, b.cfg.SendDST, func(applyCtx context.Context, ruleTermCount int) {
		b.syncsCompleted.Add(1)
		msg := fmt.Sprintf("sekid: partial badge push complete (%d employees, manual-confirm)", len(employees))
		if fullSync {
			msg = fmt.Sprintf("sekid: full terminal sync complete (%d employees, %d access-rule terminals, manual-confirm)", len(employees), ruleTermCount)
		}
		if wErr := b.store.WriteEvent(applyCtx, eventLevelInfo, msg); wErr != nil {
			b.logger.WarnContext(applyCtx, "failed writing SQL EREIGNIS event", "err", wErr)
		}
	})
	if err != nil {
		b.syncsFailed.Add(1)
		return fmt.Errorf("stage manual-confirm sync: %w", err)
	}
	b.logger.InfoContext(ctx, "manual-confirm: staged provisioning sync for operator approval",
		"change_id", ch.ID, "full_sync", fullSync, "records", ch.RecordCount, "terminals", len(ch.Batches))
	return nil
}

func (b *Bridge) pollLoops(ctx context.Context) {
	flagTick := time.NewTicker(b.cfg.PollFlagsInterval.Std())
	defer flagTick.Stop()
	badgeTick := time.NewTicker(b.cfg.BadgeQueueInterval.Std())
	defer badgeTick.Stop()
	schedTick := time.NewTicker(schedTickInterval)
	defer schedTick.Stop()

	lastSchedKey := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-flagTick.C:
			if !b.isReadOnly() {
				b.safeRun("checkFlags", func() { b.checkFlags(ctx) })
			}
		case <-badgeTick.C:
			if !b.isReadOnly() {
				b.safeRun("checkBadgeQueue", func() { b.checkBadgeQueue(ctx) })
			}
		case now := <-schedTick.C:
			if !b.isReadOnly() {
				b.maybeRunScheduledSync(ctx, now, &lastSchedKey)
			}
		}
	}
}

func (b *Bridge) maybeRunScheduledSync(ctx context.Context, now time.Time, lastSchedKey *string) {
	localNow := now.In(b.loc)
	hhmm := localNow.Format(config.BackupTimeLayout)
	key := localNow.Format("2006-01-02 ") + hhmm
	if key == *lastSchedKey {
		return
	}
	for _, want := range b.cfg.SyncTimes {
		if strings.TrimSpace(want) == hhmm {
			*lastSchedKey = key
			b.logger.InfoContext(ctx, "starting scheduled provisioning sync", "time", hhmm, "timezone", b.loc.String())
			b.safeRun("scheduledSync", func() {
				if err := b.SyncNow(ctx, nil); err != nil {
					b.logger.ErrorContext(ctx, "scheduled provisioning sync failed", "err", err)
				}
			})
			return
		}
	}
}

func (b *Bridge) safeRun(op string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			b.logger.Error("panic recovered in bridge background loop", "op", op, "panic", r, "stack", string(debug.Stack()))
		}
	}()
	fn()
}

func (b *Bridge) checkFlags(ctx context.Context) {
	var firedFlags []int
	for _, flnr := range []int{flagRegenerateAndSend, flagSendOnly} {
		fired, err := b.store.PollAndClearFlag(ctx, flnr)
		if err != nil {
			b.logger.WarnContext(ctx, "poll FLAGS failed", "flnr", flnr, "err", err)
			continue
		}
		if fired {
			firedFlags = append(firedFlags, flnr)
		}
	}
	// Coalesce simultaneous 5555 + 5556 triggers into a single full sync.
	if len(firedFlags) > 0 {
		b.logger.InfoContext(ctx, "on-demand sync triggered via SQL FLAGS", "flags", firedFlags)
		if err := b.SyncNow(ctx, nil); err != nil {
			b.logger.ErrorContext(ctx, "on-demand sync failed", "flags", firedFlags, "err", err)
		}
	}
}

func (b *Bridge) checkBadgeQueue(ctx context.Context) {
	items, err := b.store.PopBadgeQueue(ctx)
	if err != nil {
		b.logger.WarnContext(ctx, "poll AUSWEISWARTESCHLANGE failed", "err", err)
		return
	}
	items = dedupBadgeQueue(items)
	if len(items) == 0 {
		return
	}
	b.logger.InfoContext(ctx, "pushing immediate badge updates", "count", len(items))
	if err := b.SyncNow(ctx, items); err != nil {
		b.logger.ErrorContext(ctx, "immediate badge push failed", "err", err)
	}
}

func dedupBadgeQueue(items []BadgeQueueItem) []BadgeQueueItem {
	if len(items) <= 1 {
		return items
	}
	seen := make(map[BadgeQueueItem]struct{}, len(items))
	out := make([]BadgeQueueItem, 0, len(items))
	for _, it := range items {
		if _, ok := seen[it]; ok {
			continue
		}
		seen[it] = struct{}{}
		out = append(out, it)
	}
	return out
}
