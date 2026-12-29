package timeaccess

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/termproto"
)

const inmemOrderPollInterval = 50 * time.Millisecond

// InMemoryTransport embeds *seki.Daemon in the same Go process with zero
// TCP :3001/:3005 traffic and zero disk staging files.
type InMemoryTransport struct {
	cfg         Config
	logger      *slog.Logger
	daemonOpts  []seki.Option
	daemon      *seki.Daemon
	pollTimeout time.Duration

	mu      sync.Mutex
	started bool
}

// NewInMemoryTransport constructs an in-process Transport backed by seki.Daemon.
func NewInMemoryTransport(cfg Config, logger *slog.Logger, opts ...seki.Option) *InMemoryTransport {
	if logger == nil {
		logger = slog.Default()
	}
	pollTO := cfg.OrderPollTimeout.Std()
	if pollTO <= 0 {
		pollTO = defaultOrderPollTO
	}
	return &InMemoryTransport{
		cfg:         cfg,
		logger:      logger.With("transport", "inmem"),
		daemonOpts:  opts,
		pollTimeout: pollTO,
	}
}

// Daemon returns the underlying embedded *seki.Daemon (nil before Start).
func (t *InMemoryTransport) Daemon() *seki.Daemon {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.daemon
}

// Start creates and starts the embedded seki.Daemon, registering onBooking as a
// pre-ACK BookingSink.
func (t *InMemoryTransport) Start(ctx context.Context, onBooking BookingHandler) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.started {
		return nil
	}
	if t.cfg.Seki == nil {
		return errors.New("inmem transport requires non-nil Seki config")
	}
	opts := make([]seki.Option, 0, len(t.daemonOpts)+3)
	opts = append(opts, seki.WithLogger(t.logger))
	if !t.cfg.Seki.AppPush.Enabled {
		opts = append(opts, seki.WithAppPush(false))
	}
	if onBooking != nil {
		opts = append(opts, seki.WithBookingSink(func(cbCtx context.Context, ev termproto.BookingEvent) error {
			return onBooking(cbCtx, ev.Record)
		}))
	}
	opts = append(opts, t.daemonOpts...)

	d, err := seki.New(*t.cfg.Seki, opts...)
	if err != nil {
		return fmt.Errorf("create embedded seki daemon: %w", err)
	}
	if err := d.Start(ctx); err != nil {
		return fmt.Errorf("start embedded seki daemon: %w", err)
	}
	t.daemon = d
	t.started = true
	return nil
}

// Stop gracefully shuts down the embedded seki.Daemon.
func (t *InMemoryTransport) Stop(ctx context.Context) error {
	t.mu.Lock()
	d := t.daemon
	t.daemon = nil
	t.started = false
	t.mu.Unlock()
	if d == nil {
		return nil
	}
	if err := d.Stop(ctx); err != nil {
		return fmt.Errorf("stop embedded seki daemon: %w", err)
	}
	return nil
}

func appendSubTerminalMasterCommits(byAddr map[string][]string, allAddrs []string) {
	for _, subAddr := range allAddrs {
		if _, explicit := byAddr[subAddr]; explicit {
			continue
		}
		gid, did, ok := termproto.ParseAddress(subAddr)
		if !ok || did == 0 {
			continue
		}
		masterAddr, err := termproto.FormatAddress(gid, 0)
		if err != nil {
			continue
		}
		if len(byAddr[masterAddr]) > 0 {
			byAddr[subAddr] = []string{subAddr + termproto.MasterCommitCmd}
		}
	}
}

// SyncMasterRecords sends employee master records directly to the embedded
// seki.Daemon TermProto engine without LegacyBridge SEND.REC or orders.json serdes.
func (t *InMemoryTransport) SyncMasterRecords(ctx context.Context, employees []Employee, terminals []Terminal, fullSync bool) error {
	d := t.Daemon()
	if d == nil {
		return errors.New("inmem transport not started")
	}
	byAddr, err := BuildMasterRecordBatches(employees, terminals)
	if err != nil {
		return err
	}
	// On full syncs, mirror standard TermProto controller behavior by appending "<subAddr> Y9" commits
	// for configured RS-485 sub-terminals whose master controller (DID=0) received records.
	if fullSync {
		appendSubTerminalMasterCommits(byAddr, d.Addresses())
	}
	if err := d.SendBatches(ctx, byAddr); err != nil {
		return fmt.Errorf("send master record batches: %w", err)
	}
	return nil
}

// BroadcastCommit sends "<addr> >9" directly to every configured terminal.
func (t *InMemoryTransport) BroadcastCommit(ctx context.Context) error {
	d := t.Daemon()
	if d == nil {
		return errors.New("inmem transport not started")
	}
	if err := d.BroadcastCommit(ctx); err != nil {
		return fmt.Errorf("broadcast commit: %w", err)
	}
	return nil
}

// SyncDateTime sends "<addr> U1YYMMDDHHMMSS" directly to every configured terminal.
func (t *InMemoryTransport) SyncDateTime(ctx context.Context, now time.Time) error {
	d := t.Daemon()
	if d == nil {
		return errors.New("inmem transport not started")
	}
	if err := d.SyncDateTime(ctx, now); err != nil {
		return fmt.Errorf("sync date/time: %w", err)
	}
	return nil
}

// SyncDST sends the 3-step DST schedule directly to every configured terminal.
func (t *InMemoryTransport) SyncDST(ctx context.Context, now time.Time) error {
	d := t.Daemon()
	if d == nil {
		return errors.New("inmem transport not started")
	}
	if err := d.SyncDST(ctx, now); err != nil {
		return fmt.Errorf("sync DST: %w", err)
	}
	return nil
}

// SyncAccessRules sends per-terminal access rules (>3p + >9) directly to the
// embedded TermProto engine without UTF-16LE ZUTRITT.* file serialization.
func (t *InMemoryTransport) SyncAccessRules(ctx context.Context, rules []AccessRule, terminals []Terminal) (int, error) {
	d := t.Daemon()
	if d == nil {
		return 0, errors.New("inmem transport not started")
	}
	byAddr := BuildAccessRuleBatches(rules, terminals)
	if len(byAddr) == 0 {
		return 0, nil
	}
	if err := d.SendBatches(ctx, byAddr); err != nil {
		return len(byAddr), err
	}
	return len(byAddr), nil
}

// StageSync builds the exact TermProto wire records for a full or partial
// TimeAccess sync and enqueues them as a single inspectable PendingChange on
// the embedded seki.Daemon for manual-confirm approval.
func (t *InMemoryTransport) StageSync(
	employees []Employee,
	terminals []Terminal,
	rules []AccessRule,
	fullSync, sendDateTime, sendDST bool,
	onApplied func(ctx context.Context, ruleTermCount int),
) (seki.PendingChange, error) {
	d := t.Daemon()
	if d == nil {
		return seki.PendingChange{}, errors.New("inmem transport not started")
	}
	masterByAddr, err := BuildMasterRecordBatches(employees, terminals)
	if err != nil {
		return seki.PendingChange{}, err
	}
	if fullSync {
		appendSubTerminalMasterCommits(masterByAddr, d.Addresses())
	}

	preview, rulesByAddr := buildSyncPreview(d, masterByAddr, rules, terminals, fullSync, sendDateTime, sendDST)

	source := "timeaccess-badge-sync"
	kind := "badge_sync"
	summary := fmt.Sprintf("Partial badge sync: %d employee(s) across %d address(es)", len(employees), len(preview))
	if fullSync {
		source = "timeaccess-full-sync"
		kind = "full_sync"
		summary = fmt.Sprintf("Full TimeAccess sync: %d employee(s), %d access rule(s) across %d address(es)", len(employees), len(rules), len(preview))
	}

	applyFn := func(applyCtx context.Context) error {
		return applyStagedSync(applyCtx, d, masterByAddr, rulesByAddr, fullSync, sendDateTime, sendDST, onApplied)
	}
	ch, err := d.StagePendingBatches(source, kind, summary, preview, applyFn)
	if err != nil {
		return seki.PendingChange{}, fmt.Errorf("stage pending sync: %w", err)
	}
	return ch, nil
}

func buildSyncPreview(
	d *seki.Daemon,
	masterByAddr map[string][]string,
	rules []AccessRule,
	terminals []Terminal,
	fullSync, sendDateTime, sendDST bool,
) (map[string][]string, map[string][]string) {
	preview := make(map[string][]string, len(masterByAddr))
	for addr, recs := range masterByAddr {
		preview[addr] = append(preview[addr], recs...)
	}
	if !fullSync {
		return preview, nil
	}
	now := time.Now().In(d.Config().Location())
	for _, addr := range d.Addresses() {
		preview[addr] = append(preview[addr], addr+termproto.ParameterCommitCmd)
		if sendDateTime {
			preview[addr] = append(preview[addr], addr+termproto.DateTimeWritePrefix+now.Format(termproto.DateTimeWriteLayout))
		}
		if sendDST {
			preview[addr] = append(preview[addr], addr+" >3E01 (DST schedule "+now.Format("2006")+") + >9")
		}
	}
	rulesByAddr := BuildAccessRuleBatches(rules, terminals)
	for addr, recs := range rulesByAddr {
		preview[addr] = append(preview[addr], recs...)
	}
	return preview, rulesByAddr
}

func applyStagedSync(
	ctx context.Context,
	d *seki.Daemon,
	masterByAddr, rulesByAddr map[string][]string,
	fullSync, sendDateTime, sendDST bool,
	onApplied func(ctx context.Context, ruleTermCount int),
) error {
	if err := d.SendBatchesDirect(ctx, masterByAddr); err != nil {
		return fmt.Errorf("send staged master records: %w", err)
	}
	if fullSync {
		if err := applyStagedFullTail(ctx, d, rulesByAddr, sendDateTime, sendDST); err != nil {
			return err
		}
	}
	if onApplied != nil {
		onApplied(ctx, len(rulesByAddr))
	}
	return nil
}

func applyStagedFullTail(
	ctx context.Context,
	d *seki.Daemon,
	rulesByAddr map[string][]string,
	sendDateTime, sendDST bool,
) error {
	if err := d.BroadcastCommitDirect(ctx); err != nil {
		return fmt.Errorf("broadcast staged commit: %w", err)
	}
	now := time.Now().In(d.Config().Location())
	if sendDateTime {
		if err := d.SyncDateTimeDirect(ctx, now); err != nil {
			return fmt.Errorf("send staged clock sync: %w", err)
		}
	}
	if sendDST {
		if err := d.SyncDSTDirect(ctx, now); err != nil {
			return fmt.Errorf("send staged DST sync: %w", err)
		}
	}
	if len(rulesByAddr) > 0 {
		if err := d.SendBatchesDirect(ctx, rulesByAddr); err != nil {
			return fmt.Errorf("send staged access rules: %w", err)
		}
	}
	return nil
}

// ExecuteOrder submits p directly to the embedded seki.Daemon and polls until
// the order reaches FinishedOK or FinishedError.
func (t *InMemoryTransport) ExecuteOrder(ctx context.Context, p OrderPayload) (string, error) {
	d := t.Daemon()
	if d == nil {
		return "", errors.New("inmem transport not started")
	}
	ord, err := d.SubmitOrder(ctx, orders.OrderRequest{
		OrderType:  p.OrderType,
		Subcommand: p.Subcommand,
		File:       p.FileName,
		Data:       p.Data,
		GID:        p.GID,
		DID:        p.DID,
	})
	if err != nil {
		return "", fmt.Errorf("submit in-memory order %s: %w", p.OrderType, err)
	}

	deadline := time.NewTimer(t.pollTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(inmemOrderPollInterval)
	defer ticker.Stop()

	for {
		cur, ok := d.ReadOrderStatus(ord.ID)
		if ok {
			switch cur.State {
			case orders.StateFinishedOK:
				return string(cur.State), nil
			case orders.StateFinishedError:
				return string(cur.State), fmt.Errorf("order %s failed: %s", ord.ID, cur.ErrorMessage)
			case orders.StatePending, orders.StateRunning:
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline.C:
			return "", fmt.Errorf("order %s (%s) timed out after %s", ord.ID, p.OrderType, t.pollTimeout)
		case <-ticker.C:
		}
	}
}
