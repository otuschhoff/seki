package seki

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/termproto"
)

// PendingStatus describes the lifecycle state of a staged terminal change.
type PendingStatus string

const (
	// PendingStatusPending means the change is staged and awaiting operator review.
	PendingStatusPending PendingStatus = "pending"
	// PendingStatusApplying means an operator approved the change and delivery is in flight.
	PendingStatusApplying PendingStatus = "applying"
	// PendingStatusApplied means the approved change was transmitted to terminals successfully.
	PendingStatusApplied PendingStatus = "applied"
	// PendingStatusRejected means an operator discarded the staged change without transmitting it.
	PendingStatusRejected PendingStatus = "rejected"
	// PendingStatusBaselined means an operator accepted the staged state as the
	// terminal baseline without transmitting anything (e.g. hardware already synced).
	PendingStatusBaselined PendingStatus = "baselined"
	// PendingStatusFailed means an approved change encountered an error during delivery.
	PendingStatusFailed PendingStatus = "failed"

	maxPendingItems = 256
	maxSkippedCache = 64
	auditStatusErr  = "ERR"
	sourceHelperXML = "helperxml"

	kindMasterRecordDownload    = "masterrecorddownload"
	kindParameterDownload       = "parameterdownload"
	kindTransparentDataDownload = "transparentdatadownload"
	kindDaylightSavingTime      = "daylightsavingtime"
	kindDateTimeWrite           = "datetimewrite"
)

var (
	// ErrPendingNotFound is returned when a pending change ID does not exist.
	ErrPendingNotFound = errors.New("seki: pending change not found")
	// ErrPendingNotActionable is returned when approving/rejecting a change that is no longer pending.
	ErrPendingNotActionable = errors.New("seki: pending change is not in pending state")
	// ErrPendingQueueFull is returned when too many unreviewed pending changes are queued.
	ErrPendingQueueFull = errors.New("seki: pending change queue is full")
	// ErrReadOnlyMode is returned when an operation requires terminal transmission while in read-only mode.
	ErrReadOnlyMode = errors.New("seki: terminal_mode is read-only; switch to manual-confirm or active before applying changes")
)

// PendingBatch groups the exact raw TermProto records staged for one 2-byte address.
type PendingBatch struct {
	Address      string   `json:"address"`
	TerminalID   string   `json:"terminal_id,omitempty"`
	TerminalName string   `json:"terminal_name,omitempty"`
	Records      []string `json:"records"`
}

// PendingChange captures a staged outbound terminal mutation queued in
// manual-confirm mode for operator inspection and approval.
type PendingChange struct {
	ID           string         `json:"id"`
	CreatedAt    time.Time      `json:"created_at"`
	Source       string         `json:"source"`
	Kind         string         `json:"kind"`
	Summary      string         `json:"summary"`
	RecordCount  int            `json:"record_count"`
	WaveCount    int            `json:"wave_count,omitempty"`
	Diff         *PendingDiff   `json:"diff,omitempty"`
	Batches      []PendingBatch `json:"batches,omitempty"`
	Status       PendingStatus  `json:"status"`
	DecidedAt    *time.Time     `json:"decided_at,omitempty"`
	DecidedBy    string         `json:"decided_by,omitempty"`
	DecisionNote string         `json:"decision_note,omitempty"`
	Error        string         `json:"error,omitempty"`
}

type pendingEntry struct {
	change     PendingChange
	dedupKey   string
	apply      func(context.Context) error
	onBaseline func()
}

type pendingQueue struct {
	mu           sync.Mutex
	nextSeq      uint64
	nextSkipSeq  uint64
	order        []string
	byID         map[string]*pendingEntry
	skippedOrder []string
	skippedByID  map[string]orders.Order
}

func newPendingQueue() *pendingQueue {
	return &pendingQueue{
		byID:        make(map[string]*pendingEntry),
		skippedByID: make(map[string]orders.Order),
	}
}

func clonePendingChange(c PendingChange) PendingChange {
	out := c
	if c.DecidedAt != nil {
		t := *c.DecidedAt
		out.DecidedAt = &t
	}
	if c.Diff != nil {
		d := *c.Diff
		out.Diff = &d
	}
	if len(c.Batches) > 0 {
		out.Batches = make([]PendingBatch, len(c.Batches))
		for i, b := range c.Batches {
			out.Batches[i] = PendingBatch{
				Address:      b.Address,
				TerminalID:   b.TerminalID,
				TerminalName: b.TerminalName,
				Records:      append([]string(nil), b.Records...),
			}
		}
	}
	return out
}

type stageRequest struct {
	dedupKey   string
	source     string
	kind       string
	summary    string
	diff       *PendingDiff
	batches    []PendingBatch
	apply      func(context.Context) error
	onBaseline func()
}

func copyPendingBatches(batches []PendingBatch) ([]PendingBatch, int) {
	copied := make([]PendingBatch, 0, len(batches))
	total := 0
	for _, b := range batches {
		recs := append([]string(nil), b.Records...)
		total += len(recs)
		copied = append(copied, PendingBatch{
			Address:      b.Address,
			TerminalID:   b.TerminalID,
			TerminalName: b.TerminalName,
			Records:      recs,
		})
	}
	return copied, total
}

func (q *pendingQueue) stage(req stageRequest) (PendingChange, bool, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	copiedBatches, totalRecs := copyPendingBatches(req.batches)
	var diffCopy *PendingDiff
	if req.diff != nil {
		d := *req.diff
		diffCopy = &d
	}

	// Supersede an existing unreviewed pending entry with the same dedupKey in
	// place so repeated full-state waves never bloat or exhaust the queue.
	if req.dedupKey != "" {
		for _, id := range slices.Backward(q.order) {
			ent := q.byID[id]
			if ent == nil || ent.change.Status != PendingStatusPending || ent.dedupKey != req.dedupKey {
				continue
			}
			ent.change.CreatedAt = time.Now().UTC()
			ent.change.Summary = strings.TrimSpace(req.summary)
			ent.change.RecordCount = totalRecs
			ent.change.Batches = copiedBatches
			ent.change.Diff = diffCopy
			if ent.change.WaveCount <= 1 {
				ent.change.WaveCount = 2
			} else {
				ent.change.WaveCount++
			}
			ent.apply = req.apply
			ent.onBaseline = req.onBaseline
			return clonePendingChange(ent.change), true, nil
		}
	}

	if len(q.order) >= maxPendingItems {
		q.pruneOldestDecidedLocked()
	}
	if len(q.order) >= maxPendingItems {
		return PendingChange{}, false, ErrPendingQueueFull
	}

	q.nextSeq++
	id := "chg-" + strconv.FormatUint(q.nextSeq, 10)
	ch := PendingChange{
		ID:          id,
		CreatedAt:   time.Now().UTC(),
		Source:      strings.TrimSpace(req.source),
		Kind:        strings.TrimSpace(req.kind),
		Summary:     strings.TrimSpace(req.summary),
		RecordCount: totalRecs,
		WaveCount:   1,
		Diff:        diffCopy,
		Batches:     copiedBatches,
		Status:      PendingStatusPending,
	}
	q.byID[id] = &pendingEntry{
		change:     ch,
		dedupKey:   req.dedupKey,
		apply:      req.apply,
		onBaseline: req.onBaseline,
	}
	q.order = append(q.order, id)
	return clonePendingChange(ch), false, nil
}

func (q *pendingQueue) recordSkippedOrder(req orders.OrderRequest) orders.Order {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.nextSkipSeq++
	id := "skip-" + strconv.FormatUint(q.nextSkipSeq, 10)
	ord := orders.Order{
		ID:        id,
		Client:    req.Client,
		Stream:    req.Stream,
		OrderType: req.OrderType,
		File:      req.File,
		GID:       req.GID,
		DID:       req.DID,
		State:     orders.StateFinishedOK,
		CreatedAt: time.Now().UTC(),
	}
	if len(q.skippedOrder) >= maxSkippedCache {
		oldest := q.skippedOrder[0]
		q.skippedOrder = q.skippedOrder[1:]
		delete(q.skippedByID, oldest)
	}
	q.skippedOrder = append(q.skippedOrder, id)
	q.skippedByID[id] = ord
	return ord
}

func (q *pendingQueue) getSkippedOrder(id string) (orders.Order, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if id != "" {
		ord, ok := q.skippedByID[id]
		return ord, ok
	}
	if len(q.skippedOrder) == 0 {
		return orders.Order{}, false
	}
	ord, ok := q.skippedByID[q.skippedOrder[len(q.skippedOrder)-1]]
	return ord, ok
}

func (q *pendingQueue) pruneOldestDecidedLocked() {
	for i, id := range q.order {
		ent := q.byID[id]
		if ent == nil || (ent.change.Status != PendingStatusPending && ent.change.Status != PendingStatusApplying) {
			delete(q.byID, id)
			q.order = append(q.order[:i], q.order[i+1:]...)
			return
		}
	}
}

func (q *pendingQueue) list(status string) []PendingChange {
	want := PendingStatus(strings.ToLower(strings.TrimSpace(status)))
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]PendingChange, 0, len(q.order))
	for _, id := range slices.Backward(q.order) {
		ent := q.byID[id]
		if ent == nil {
			continue
		}
		if want != "" && ent.change.Status != want {
			continue
		}
		out = append(out, clonePendingChange(ent.change))
	}
	return out
}

func (q *pendingQueue) get(id string) (PendingChange, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	ent := q.byID[id]
	if ent == nil {
		return PendingChange{}, false
	}
	return clonePendingChange(ent.change), true
}

func (q *pendingQueue) pendingCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := 0
	for _, ent := range q.byID {
		if ent != nil && ent.change.Status == PendingStatusPending {
			n++
		}
	}
	return n
}

func (q *pendingQueue) beginApprove(id string) (func(context.Context) error, func(), PendingChange, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	ent := q.byID[id]
	if ent == nil {
		return nil, nil, PendingChange{}, ErrPendingNotFound
	}
	if ent.change.Status != PendingStatusPending {
		return nil, nil, clonePendingChange(ent.change), ErrPendingNotActionable
	}
	ent.change.Status = PendingStatusApplying
	return ent.apply, ent.onBaseline, clonePendingChange(ent.change), nil
}

func (q *pendingQueue) finishApprove(id, actor, note string, applyErr error) PendingChange {
	now := time.Now().UTC()
	q.mu.Lock()
	defer q.mu.Unlock()
	ent := q.byID[id]
	if ent == nil {
		return PendingChange{ID: id}
	}
	ent.change.DecidedAt = &now
	ent.change.DecidedBy = strings.TrimSpace(actor)
	ent.change.DecisionNote = strings.TrimSpace(note)
	if applyErr != nil {
		ent.change.Status = PendingStatusFailed
		ent.change.Error = applyErr.Error()
	} else {
		ent.change.Status = PendingStatusApplied
		ent.change.Error = ""
	}
	ent.apply = nil
	ent.onBaseline = nil
	return clonePendingChange(ent.change)
}

func (q *pendingQueue) acceptBaseline(id, actor, note string) (func(), PendingChange, error) {
	now := time.Now().UTC()
	q.mu.Lock()
	defer q.mu.Unlock()
	ent := q.byID[id]
	if ent == nil {
		return nil, PendingChange{}, ErrPendingNotFound
	}
	if ent.change.Status != PendingStatusPending {
		return nil, clonePendingChange(ent.change), ErrPendingNotActionable
	}
	cb := ent.onBaseline
	ent.change.Status = PendingStatusBaselined
	ent.change.DecidedAt = &now
	ent.change.DecidedBy = strings.TrimSpace(actor)
	ent.change.DecisionNote = strings.TrimSpace(note)
	ent.apply = nil
	ent.onBaseline = nil
	return cb, clonePendingChange(ent.change), nil
}

func (q *pendingQueue) reject(id, actor, note string) (PendingChange, error) {
	now := time.Now().UTC()
	q.mu.Lock()
	defer q.mu.Unlock()
	ent := q.byID[id]
	if ent == nil {
		return PendingChange{}, ErrPendingNotFound
	}
	if ent.change.Status != PendingStatusPending {
		return clonePendingChange(ent.change), ErrPendingNotActionable
	}
	ent.change.Status = PendingStatusRejected
	ent.change.DecidedAt = &now
	ent.change.DecidedBy = strings.TrimSpace(actor)
	ent.change.DecisionNote = strings.TrimSpace(note)
	ent.apply = nil
	ent.onBaseline = nil
	return clonePendingChange(ent.change), nil
}

func (d *Daemon) batchesForMap(byAddr map[string][]string) []PendingBatch {
	meta := d.terminalMetaByAddr()
	addrs := make([]string, 0, len(byAddr))
	for addr, recs := range byAddr {
		if len(recs) > 0 {
			addrs = append(addrs, addr)
		}
	}
	sort.Strings(addrs)
	out := make([]PendingBatch, 0, len(addrs))
	for _, addr := range addrs {
		m := meta[addr]
		out = append(out, PendingBatch{
			Address:      addr,
			TerminalID:   m.tid,
			TerminalName: m.name,
			Records:      append([]string(nil), byAddr[addr]...),
		})
	}
	return out
}

type addrTerminalMeta struct {
	tid  string
	name string
}

func (d *Daemon) terminalMetaByAddr() map[string]addrTerminalMeta {
	cfg := d.Config()
	out := make(map[string]addrTerminalMeta, len(cfg.Terminals))
	for _, t := range cfg.Terminals {
		if t.Disabled {
			continue
		}
		m := addrTerminalMeta{tid: t.TerminalID(), name: t.Name}
		out[t.TerminalAddress()] = m
		if t.DeviceRangeEnd > t.DeviceRangeStart || t.DeviceRangeStart > 0 {
			for did := t.DeviceRangeStart; did <= t.DeviceRangeEnd; did++ {
				if sub, err := termproto.FormatAddress(t.GID, did); err == nil {
					if _, exists := out[sub]; !exists {
						out[sub] = m
					}
				}
			}
		}
	}
	return out
}

// TerminalMode returns the daemon's active outbound operating mode
// ("active", "manual-confirm", or "read-only").
func (d *Daemon) TerminalMode() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg.EffectiveTerminalMode()
}

// SetTerminalMode switches the daemon's outbound terminal operating mode at
// runtime without restarting the UDP socket or dropping terminal sessions.
func (d *Daemon) SetTerminalMode(mode, actor string) (string, error) {
	norm, err := config.NormalizeTerminalMode(mode)
	if err != nil {
		return "", fmt.Errorf("invalid terminal_mode %q: %w", mode, err)
	}
	d.mu.Lock()
	prev := d.cfg.EffectiveTerminalMode()
	d.cfg.TerminalMode = norm
	d.cfg.ReadOnly = norm == config.TerminalModeReadOnly
	d.mu.Unlock()

	d.engine.SetReadOnly(norm == config.TerminalModeReadOnly)
	if d.auditTrail != nil {
		rec := fmt.Sprintf("MODE_CHANGE %s -> %s actor=%s", prev, norm, strings.TrimSpace(actor))
		d.auditTrail.RecordConfigChange("daemon", "sekid", "--", rec, "OK", nil)
	}
	d.logger.Info("terminal mode updated", "previous", prev, "current", norm, "actor", strings.TrimSpace(actor))
	return norm, nil
}

// StagePendingBatches queues a precomputed per-address TermProto record batch
// for operator inspection and approval in manual-confirm mode.
func (d *Daemon) StagePendingBatches(source, kind, summary string, byAddr map[string][]string, apply func(context.Context) error) (PendingChange, error) {
	batches := d.batchesForMap(byAddr)
	cloned := make(map[string][]string, len(byAddr))
	for addr, recs := range byAddr {
		cloned[addr] = append([]string(nil), recs...)
	}
	if apply == nil {
		apply = func(ctx context.Context) error {
			return d.engine.SendBatches(ctx, cloned)
		}
	}
	ch, _, err := d.pending.stage(stageRequest{
		source:     source,
		kind:       kind,
		summary:    summary,
		batches:    batches,
		apply:      apply,
		onBaseline: func() { d.baseline.RecordMixedBatches(cloned) },
	})
	if err != nil {
		return PendingChange{}, err
	}
	d.logger.Info("staged pending terminal change",
		"id", ch.ID, "source", ch.Source, "kind", ch.Kind,
		"records", ch.RecordCount, "terminals", len(ch.Batches), "summary", ch.Summary)
	return ch, nil
}

// StagePendingAction queues a non-batch terminal action (such as BlockReset or
// DST sync) with descriptive raw command previews for operator review.
func (d *Daemon) StagePendingAction(source, kind, summary string, batches []PendingBatch, apply func(context.Context) error) (PendingChange, error) {
	ch, _, err := d.pending.stage(stageRequest{
		source:  source,
		kind:    kind,
		summary: summary,
		batches: batches,
		apply:   apply,
	})
	if err != nil {
		return PendingChange{}, err
	}
	d.logger.Info("staged pending terminal action",
		"id", ch.ID, "source", ch.Source, "kind", ch.Kind,
		"records", ch.RecordCount, "summary", ch.Summary)
	return ch, nil
}

// ListPendingChanges returns staged changes newest-first, optionally filtered by status.
func (d *Daemon) ListPendingChanges(status string) []PendingChange {
	return d.pending.list(status)
}

// GetPendingChange looks up one staged change by ID.
func (d *Daemon) GetPendingChange(id string) (PendingChange, bool) {
	return d.pending.get(id)
}

// PendingChangesCount returns the number of currently unreviewed pending changes.
func (d *Daemon) PendingChangesCount() int {
	return d.pending.pendingCount()
}

// ApprovePendingChange transmits a staged change to physical terminals, updates
// the persistent per-terminal baseline on success, and records the outcome in
// the config audit trail.
func (d *Daemon) ApprovePendingChange(ctx context.Context, id, actor, note string) (PendingChange, error) {
	if d.TerminalMode() == config.TerminalModeReadOnly {
		return PendingChange{}, ErrReadOnlyMode
	}
	applyFn, onBaseline, _, err := d.pending.beginApprove(id)
	if err != nil {
		return PendingChange{}, err
	}
	var applyErr error
	if applyFn != nil {
		applyErr = applyFn(ctx)
	}
	if applyErr == nil && onBaseline != nil {
		onBaseline()
	}
	res := d.pending.finishApprove(id, actor, note, applyErr)
	if d.auditTrail != nil {
		rec := fmt.Sprintf("PENDING_APPROVE %s kind=%s records=%d actor=%s", id, res.Kind, res.RecordCount, strings.TrimSpace(actor))
		ack := "OK"
		if applyErr != nil {
			ack = auditStatusErr
		}
		d.auditTrail.RecordConfigChange("daemon", "sekid", "--", rec, ack, applyErr)
	}
	if applyErr != nil {
		return res, fmt.Errorf("apply pending change %s: %w", id, applyErr)
	}
	return res, nil
}

// AcceptPendingBaseline marks a staged change as baselined and persists its
// logical terminal state into terminal_baseline.json WITHOUT transmitting any
// UDP packets to hardware. Useful during hybrid cutovers when hardware already
// holds the staged state.
func (d *Daemon) AcceptPendingBaseline(id, actor, note string) (PendingChange, error) {
	onBaseline, res, err := d.pending.acceptBaseline(id, actor, note)
	if err != nil {
		return PendingChange{}, err
	}
	if onBaseline != nil {
		onBaseline()
	}
	if d.auditTrail != nil {
		rec := fmt.Sprintf("PENDING_BASELINE %s kind=%s records=%d actor=%s", id, res.Kind, res.RecordCount, strings.TrimSpace(actor))
		d.auditTrail.RecordConfigChange("daemon", "sekid", "--", rec, "BASELINED", nil)
	}
	d.logger.Info("accepted pending change as terminal baseline (no send)",
		"id", res.ID, "kind", res.Kind, "records", res.RecordCount, "actor", strings.TrimSpace(actor))
	return res, nil
}

// SendBatchesDirect bypasses manual-confirm interception and transmits byAddr
// directly to the TermProto engine (intended for approved pending-change
// callbacks). Read-only suppression in the engine still applies.
func (d *Daemon) SendBatchesDirect(ctx context.Context, byAddr map[string][]string) error {
	if err := d.engine.SendBatches(ctx, byAddr); err != nil {
		return fmt.Errorf("send batches direct: %w", err)
	}
	d.baseline.RecordMixedBatches(byAddr)
	return nil
}

// BroadcastCommitDirect transmits "<addr> >9" directly to all configured terminals.
func (d *Daemon) BroadcastCommitDirect(ctx context.Context) error {
	if err := d.engine.BroadcastCommit(ctx); err != nil {
		return fmt.Errorf("broadcast commit direct: %w", err)
	}
	return nil
}

// SyncDateTimeDirect transmits clock updates directly to all configured terminals.
func (d *Daemon) SyncDateTimeDirect(ctx context.Context, now time.Time) error {
	if err := d.engine.SyncDateTime(ctx, now); err != nil {
		return fmt.Errorf("sync date/time direct: %w", err)
	}
	return nil
}

// SyncDSTDirect transmits the DST schedule directly to all configured terminals.
func (d *Daemon) SyncDSTDirect(ctx context.Context, now time.Time) error {
	if err := d.engine.SyncDST(ctx, now); err != nil {
		return fmt.Errorf("sync DST direct: %w", err)
	}
	d.baseline.RecordDSTYear(d.engine.Addresses(), now.In(d.Config().Location()).Year())
	return nil
}

// RejectPendingChange discards a staged change without sending anything to terminals.
func (d *Daemon) RejectPendingChange(id, actor, note string) (PendingChange, error) {
	res, err := d.pending.reject(id, actor, note)
	if err != nil {
		return PendingChange{}, err
	}
	if d.auditTrail != nil {
		rec := fmt.Sprintf("PENDING_REJECT %s kind=%s records=%d actor=%s", id, res.Kind, res.RecordCount, strings.TrimSpace(actor))
		d.auditTrail.RecordConfigChange("daemon", "sekid", "--", rec, "REJECTED", nil)
	}
	return res, nil
}

// helperAdapter wraps orders.Manager for helperxml.Server so ReadClients,
// ReadStreams, and StartStream work normally while WriteOrder* and
// SendDataRecord stage into PendingStore when terminal_mode is manual-confirm.
type helperAdapter struct {
	d *Daemon
}

func (h helperAdapter) Clients() []string { return h.d.manager.Clients() }

func (h helperAdapter) Streams(client string) []string { return h.d.manager.Streams(client) }

func (h helperAdapter) StartStream(ctx context.Context, client, stream string) error {
	if err := h.d.manager.StartStream(ctx, client, stream); err != nil {
		return fmt.Errorf("helper start stream: %w", err)
	}
	return nil
}

func (h helperAdapter) SendDataRecord(ctx context.Context, client, stream string, gid, did int, record string) error {
	if h.d.TerminalMode() == config.TerminalModeManualConfirm {
		return h.d.SendRecord(ctx, gid, did, record)
	}
	if err := h.d.manager.SendDataRecord(ctx, client, stream, gid, did, record); err != nil {
		return fmt.Errorf("helper send data record: %w", err)
	}
	return nil
}

func (h helperAdapter) inspectOrderFile(req orders.OrderRequest) (map[string][]string, int) {
	started := time.Now()
	var (
		raw []byte
		err error
	)
	if len(req.Data) > 0 {
		raw = req.Data
	} else if name := strings.TrimSpace(req.File); name != "" {
		cfg := h.d.Config()
		fullPath := name
		if !filepath.IsAbs(fullPath) && strings.TrimSpace(cfg.StagingDir) != "" {
			fullPath = filepath.Join(cfg.StagingDir, filepath.Base(name))
		}
		//nolint:gosec // G304: path is resolved within configured StagingDir or explicit LegacyBridge staging path
		raw, err = os.ReadFile(fullPath)
	}
	if err != nil || len(raw) == 0 {
		if h.d.auditTrail != nil && strings.TrimSpace(req.File) != "" {
			status := "OK"
			if err != nil {
				status = auditStatusErr
			}
			h.d.auditTrail.RecordBridgeEvent("file_parse", "local", "", req.OrderType, status, time.Since(started), req.File, 0, "", err)
		}
		return nil, 0
	}
	split, parseErr := orders.SplitBytes(raw)
	total := 0
	for _, recs := range split.ByAddress {
		total += len(recs)
	}
	if h.d.auditTrail != nil {
		status := "OK"
		if parseErr != nil {
			status = auditStatusErr
		}
		summary := fmt.Sprintf("bytes=%d targets=%d records=%d", len(raw), len(split.ByAddress), total)
		h.d.auditTrail.RecordBridgeEvent("file_parse", "local", "", req.OrderType, status, time.Since(started), req.File, total, summary, parseErr)
	}
	if parseErr != nil || total == 0 {
		return nil, 0
	}
	return split.ByAddress, total
}

func (h helperAdapter) skipHelperOrder(req orders.OrderRequest, reason, detail string) orders.Order {
	ord := h.d.pending.recordSkippedOrder(req)
	if h.d.auditTrail != nil {
		h.d.auditTrail.RecordBridgeEvent("delta_filter", "local", "", req.OrderType, reason, 0, req.File, 0, detail, nil)
	}
	h.d.logger.Debug("auto-skipped unchanged or non-applicable helper order",
		"order_type", req.OrderType, "file", req.File, "reason", reason, "detail", detail)
	return ord
}

func (h helperAdapter) filterScopeAddresses(req orders.OrderRequest) []string {
	allAddrs := h.d.engine.Addresses()
	if req.GID < 0 && req.DID < 0 {
		return allAddrs
	}
	out := make([]string, 0, len(allAddrs))
	for _, addr := range allAddrs {
		gid, did, ok := termproto.ParseAddress(addr)
		if !ok || (req.GID >= 0 && gid != req.GID) || (req.DID >= 0 && did != req.DID) {
			continue
		}
		out = append(out, addr)
	}
	return out
}

func (h helperAdapter) SubmitOrder(ctx context.Context, req orders.OrderRequest) (orders.Order, error) {
	byAddr, parsedCount := h.inspectOrderFile(req)
	kind := strings.ToLower(strings.TrimSpace(req.OrderType))
	if h.d.TerminalMode() != config.TerminalModeManualConfirm {
		ord, err := h.d.manager.SubmitOrder(ctx, req)
		if err != nil {
			return orders.Order{}, fmt.Errorf("helper submit order: %w", err)
		}
		h.recordActiveBaseline(kind, byAddr, req)
		return ord, nil
	}
	return h.submitManualConfirmOrder(req, kind, byAddr, parsedCount)
}

func (h helperAdapter) recordActiveBaseline(kind string, byAddr map[string][]string, req orders.OrderRequest) {
	switch kind {
	case kindMasterRecordDownload:
		h.d.baseline.RecordMasterBatches(byAddr)
	case kindParameterDownload:
		h.d.baseline.RecordParameterBatches(byAddr)
	case kindDaylightSavingTime:
		h.d.baseline.RecordDSTYear(h.filterScopeAddresses(req), time.Now().In(h.d.Config().Location()).Year())
	}
}

func (h helperAdapter) submitManualConfirmOrder(
	req orders.OrderRequest,
	kind string,
	byAddr map[string][]string,
	parsedCount int,
) (orders.Order, error) {
	switch kind {
	case kindMasterRecordDownload:
		return h.stageMasterDownload(req, byAddr)
	case kindParameterDownload:
		return h.stageParameterDownload(req, byAddr)
	case kindTransparentDataDownload:
		return h.stageTransparentDownload(req, byAddr)
	case kindDaylightSavingTime:
		return h.stageDSTOrder(req)
	case kindDateTimeWrite:
		return h.stageDateTimeOrder(req)
	default:
		return h.stageGenericHelperOrder(req, kind, byAddr, parsedCount)
	}
}

func (h helperAdapter) stageMasterDownload(req orders.OrderRequest, byAddr map[string][]string) (orders.Order, error) {
	configured := h.d.terminalMetaByAddr()
	delta, diff := h.d.baseline.AssessMasterRecords(byAddr, configured, h.d.engine.Addresses())
	if len(delta) == 0 {
		reason := "SKIPPED_UNCHANGED"
		if diff.Unchanged == 0 && diff.DroppedUnconfigured > 0 {
			reason = "SKIPPED_UNCONFIGURED"
		}
		return h.skipHelperOrder(req, reason, diff.Details), nil
	}
	if diff.Category == pendingCategoryBalanceOnly && h.d.Config().PendingFilter.IgnoreBalanceOnly {
		return h.skipHelperOrder(req, "SKIPPED_BALANCE_ONLY", diff.Details), nil
	}
	batches := h.d.batchesForMap(delta)
	summary := fmt.Sprintf("MasterRecord delta (%s): %s [%s]", diff.Category, diff.Details, filepath.Base(req.File))
	return h.stageAndWrapHelperOrder(req, stageRequest{
		dedupKey:   sourceHelperXML + ":" + kindMasterRecordDownload,
		source:     sourceHelperXML,
		kind:       kindMasterRecordDownload,
		summary:    summary,
		diff:       &diff,
		batches:    batches,
		apply:      func(applyCtx context.Context) error { return h.d.SendBatchesDirect(applyCtx, delta) },
		onBaseline: func() { h.d.baseline.RecordMasterBatches(delta) },
	})
}

func (h helperAdapter) stageParameterDownload(req orders.OrderRequest, byAddr map[string][]string) (orders.Order, error) {
	configured := h.d.terminalMetaByAddr()
	changed, diff := h.d.baseline.AssessParameterRecords(byAddr, configured)
	if len(changed) == 0 {
		reason := "SKIPPED_UNCHANGED"
		if diff.Unchanged == 0 && diff.DroppedUnconfigured > 0 {
			reason = "SKIPPED_UNCONFIGURED"
		}
		return h.skipHelperOrder(req, reason, diff.Details), nil
	}
	batches := h.d.batchesForMap(changed)
	addrKeys := make([]string, 0, len(batches))
	for _, b := range batches {
		addrKeys = append(addrKeys, b.Address)
	}
	summary := fmt.Sprintf("ParameterDownload (%s): %s", filepath.Base(req.File), diff.Details)
	return h.stageAndWrapHelperOrder(req, stageRequest{
		dedupKey:   sourceHelperXML + ":" + kindParameterDownload + ":" + strings.Join(addrKeys, ","),
		source:     sourceHelperXML,
		kind:       kindParameterDownload,
		summary:    summary,
		diff:       &diff,
		batches:    batches,
		apply:      func(applyCtx context.Context) error { return h.d.SendBatchesDirect(applyCtx, changed) },
		onBaseline: func() { h.d.baseline.RecordParameterBatches(changed) },
	})
}

func (h helperAdapter) stageTransparentDownload(req orders.OrderRequest, byAddr map[string][]string) (orders.Order, error) {
	configured := h.d.terminalMetaByAddr()
	kept := make(map[string][]string, len(byAddr))
	dropped := 0
	for addr, recs := range byAddr {
		if _, ok := configured[addr]; !ok {
			dropped += len(recs)
			continue
		}
		kept[addr] = recs
	}
	if len(kept) == 0 {
		return h.skipHelperOrder(req, "SKIPPED_UNCONFIGURED", fmt.Sprintf("%d unconfigured dropped", dropped)), nil
	}
	if isCommitOnlyBatches(kept) {
		return h.skipHelperOrder(req, "SKIPPED_NOOP", "standalone commit-only (>9/Y9) transparent download"), nil
	}
	batches := h.d.batchesForMap(kept)
	diff := PendingDiff{
		Category:            pendingCategoryOther,
		Modified:            len(kept),
		DroppedUnconfigured: dropped,
		Details:             fmt.Sprintf("transparent payload across %d target(s)", len(batches)),
	}
	return h.stageAndWrapHelperOrder(req, stageRequest{
		dedupKey: sourceHelperXML + ":" + kindTransparentDataDownload + ":" + filepath.Base(req.File),
		source:   sourceHelperXML,
		kind:     kindTransparentDataDownload,
		summary:  fmt.Sprintf("HelperXML TransparentDataDownload: %s (%d target(s))", filepath.Base(req.File), len(batches)),
		diff:     &diff,
		batches:  batches,
		apply:    func(applyCtx context.Context) error { return h.d.SendBatchesDirect(applyCtx, kept) },
	})
}

func (h helperAdapter) stageDSTOrder(req orders.OrderRequest) (orders.Order, error) {
	now := time.Now().In(h.d.Config().Location())
	year := now.Year()
	targets := h.filterScopeAddresses(req)
	need, diff := h.d.baseline.AssessDST(targets, year)
	if len(need) == 0 {
		return h.skipHelperOrder(req, "SKIPPED_UNCHANGED", fmt.Sprintf("DST %d already baselined on %d terminal(s)", year, len(targets))), nil
	}
	preview := make(map[string][]string, len(need))
	for _, addr := range need {
		preview[addr] = []string{addr + " >3E01 (DST schedule " + strconv.Itoa(year) + ") + >9"}
	}
	reqCopy := req
	return h.stageAndWrapHelperOrder(req, stageRequest{
		dedupKey: sourceHelperXML + ":" + kindDaylightSavingTime,
		source:   sourceHelperXML,
		kind:     kindDaylightSavingTime,
		summary:  fmt.Sprintf("HelperXML DaylightSavingTime (%d): %s", year, diff.Details),
		diff:     &diff,
		batches:  h.d.batchesForMap(preview),
		apply: func(applyCtx context.Context) error {
			if _, submitErr := h.d.manager.SubmitOrder(applyCtx, reqCopy); submitErr != nil {
				return fmt.Errorf("apply staged DST order: %w", submitErr)
			}
			return nil
		},
		onBaseline: func() { h.d.baseline.RecordDSTYear(need, year) },
	})
}

func (h helperAdapter) stageDateTimeOrder(req orders.OrderRequest) (orders.Order, error) {
	if h.d.Config().PendingFilter.IgnoreClockSync {
		return h.skipHelperOrder(req, "SKIPPED_POLICY", "clock sync ignored by pending_filter.ignore_clock_sync"), nil
	}
	targets := h.filterScopeAddresses(req)
	if len(targets) == 0 {
		return h.skipHelperOrder(req, "SKIPPED_UNCONFIGURED", "no configured target terminals"), nil
	}
	stamp := time.Now().In(h.d.Config().Location()).Format(termproto.DateTimeWriteLayout)
	preview := make(map[string][]string, len(targets))
	for _, addr := range targets {
		preview[addr] = []string{addr + termproto.DateTimeWritePrefix + stamp}
	}
	diff := PendingDiff{
		Category: pendingCategoryClock,
		Modified: len(targets),
		Details:  fmt.Sprintf("clock sync (%s) across %d terminal(s)", stamp, len(targets)),
	}
	reqCopy := req
	return h.stageAndWrapHelperOrder(req, stageRequest{
		dedupKey: sourceHelperXML + ":" + kindDateTimeWrite,
		source:   sourceHelperXML,
		kind:     kindDateTimeWrite,
		summary:  fmt.Sprintf("HelperXML DateTimeWrite (%s) across %d terminal(s)", stamp, len(targets)),
		diff:     &diff,
		batches:  h.d.batchesForMap(preview),
		apply: func(applyCtx context.Context) error {
			if _, submitErr := h.d.manager.SubmitOrder(applyCtx, reqCopy); submitErr != nil {
				return fmt.Errorf("apply staged clock order: %w", submitErr)
			}
			return nil
		},
	})
}

func (h helperAdapter) stageGenericHelperOrder(
	req orders.OrderRequest,
	kind string,
	byAddr map[string][]string,
	parsedCount int,
) (orders.Order, error) {
	batches := h.d.batchesForMap(byAddr)
	if len(batches) == 0 {
		preview := []string{fmt.Sprintf("ORDER %s sub=%s file=%s gid=%d did=%d", req.OrderType, req.Subcommand, req.File, req.GID, req.DID)}
		if len(req.Data) > 0 {
			preview = append(preview, fmt.Sprintf("(%d bytes inline payload)", len(req.Data)))
		}
		batches = []PendingBatch{{
			Address:      "--",
			TerminalName: sourceHelperXML,
			Records:      preview,
		}}
	}
	reqCopy := req
	reqCopy.Data = append([]byte(nil), req.Data...)
	summary := fmt.Sprintf("HelperXML %s (file=%s, GID=%d, DID=%d)", req.OrderType, req.File, req.GID, req.DID)
	if parsedCount > 0 {
		summary = fmt.Sprintf("HelperXML %s: %d record(s) across %d target(s) from %s", req.OrderType, parsedCount, len(batches), req.File)
	}
	return h.stageAndWrapHelperOrder(req, stageRequest{
		source:  sourceHelperXML,
		kind:    kind,
		summary: summary,
		batches: batches,
		apply: func(applyCtx context.Context) error {
			if _, submitErr := h.d.manager.SubmitOrder(applyCtx, reqCopy); submitErr != nil {
				return fmt.Errorf("apply staged helper order: %w", submitErr)
			}
			return nil
		},
	})
}

func (h helperAdapter) stageAndWrapHelperOrder(req orders.OrderRequest, sreq stageRequest) (orders.Order, error) {
	ch, superseded, err := h.d.pending.stage(sreq)
	if err != nil {
		return orders.Order{}, err
	}
	h.d.logger.Info("staged helperxml pending terminal change",
		"id", ch.ID, "kind", ch.Kind, "records", ch.RecordCount,
		"terminals", len(ch.Batches), "superseded", superseded, "wave_count", ch.WaveCount, "summary", ch.Summary)
	return orders.Order{
		ID:        ch.ID,
		Client:    req.Client,
		Stream:    req.Stream,
		OrderType: req.OrderType,
		File:      req.File,
		GID:       req.GID,
		DID:       req.DID,
		State:     orders.StateFinishedOK,
		CreatedAt: ch.CreatedAt,
	}, nil
}

func pendingToHelperOrder(client, stream string, ch PendingChange) orders.Order {
	state := orders.StateFinishedOK
	if ch.Status == PendingStatusFailed {
		state = orders.StateFinishedError
	}
	return orders.Order{
		ID:           ch.ID,
		Client:       client,
		Stream:       stream,
		OrderType:    ch.Kind,
		State:        state,
		ErrorMessage: ch.Error,
		CreatedAt:    ch.CreatedAt,
	}
}

func (h helperAdapter) ReadOrderStatus(client, stream, orderID string) (orders.Order, bool) {
	if ord, ok := h.d.manager.ReadOrderStatus(client, stream, orderID); ok {
		return ord, true
	}
	if orderID != "" {
		if ch, ok := h.d.GetPendingChange(orderID); ok && ch.Source == sourceHelperXML {
			return pendingToHelperOrder(client, stream, ch), true
		}
		if ord, ok := h.d.pending.getSkippedOrder(orderID); ok {
			return ord, true
		}
		return orders.Order{}, false
	}
	for _, ch := range h.d.ListPendingChanges("") {
		if ch.Source == sourceHelperXML {
			return pendingToHelperOrder(client, stream, ch), true
		}
	}
	if ord, ok := h.d.pending.getSkippedOrder(""); ok {
		return ord, true
	}
	return orders.Order{}, false
}

func (h helperAdapter) ListOrders(client, stream string) []orders.Order {
	base := h.d.manager.ListOrders(client, stream)
	staged := h.d.ListPendingChanges("")
	if len(staged) == 0 {
		return base
	}
	seen := make(map[string]bool, len(base))
	for _, o := range base {
		seen[o.ID] = true
	}
	out := append([]orders.Order(nil), base...)
	for _, ch := range staged {
		if ch.Source == sourceHelperXML && !seen[ch.ID] {
			out = append(out, pendingToHelperOrder(client, stream, ch))
		}
	}
	return out
}

func (h helperAdapter) DeleteOrderFile(client, stream string) error {
	if err := h.d.manager.DeleteOrderFile(client, stream); err != nil {
		return fmt.Errorf("helper delete order file: %w", err)
	}
	return nil
}
