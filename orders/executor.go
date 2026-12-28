package orders

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/config"
)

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

func (m *Manager) clearPendingCoalesce(o Order) {
	ck, ok := makeCoalesceKey(o.OrderType, o.Subcommand, o.GID, o.DID)
	if !ok {
		return
	}
	m.pendingMu.Lock()
	if m.pendingSync[ck] == o.ID {
		delete(m.pendingSync, ck)
	}
	m.pendingMu.Unlock()
}

// executeOrder runs a single queued order inside a panic-safe boundary and a
// per-order execution timeout so a panicking store/sender or hung controller
// cannot permanently terminate or stall the worker goroutine.
func (m *Manager) executeOrder(ctx context.Context, id string) {
	defer func() {
		if r := recover(); r != nil {
			m.logger.ErrorContext(ctx, "panic recovered in order execution lifecycle",
				"order_id", id, "panic", r, "stack", string(debug.Stack()))
		}
	}()

	o, ok := m.store.Get(id)
	if !ok {
		return
	}
	// Clear pending coalescing slot as soon as execution starts so any new
	// sync request arriving mid-flight gets a fresh run.
	m.clearPendingCoalesce(o)

	o.State = StateRunning
	o.StartedAt = time.Now().UTC()
	m.store.PutMemoryOnly(o)

	orderCtx, cancel := context.WithTimeout(ctx, m.orderTimeout())
	defer cancel()

	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				m.logger.ErrorContext(orderCtx, "panic recovered executing order",
					"order_id", o.ID, "panic", r, "stack", string(debug.Stack()))
				err = fmt.Errorf("internal panic executing order: %v", r)
			}
		}()
		err = m.runOrder(orderCtx, &o)
	}()

	o.Data = nil // release in-memory payload after execution
	o.FinishedAt = time.Now().UTC()
	if err != nil {
		o.State = StateFinishedError
		o.ErrorMessage = err.Error()
		m.ordersFailed.Add(1)
		m.logger.ErrorContext(ctx, "order failed", "order_id", o.ID, "file", o.File, "err", err)
	} else {
		o.State = StateFinishedOK
		m.logger.InfoContext(ctx, "order finished OK", "order_id", o.ID, "file", o.File, "records_sent", o.RecordsSent)
	}
	if putErr := m.store.Put(o); putErr != nil {
		m.logger.ErrorContext(ctx, "failed persisting final order state",
			"order_id", o.ID, "state", o.State, "err", putErr)
	}
}

// stagingRelPath validates that filePath stays within cfg.StagingDir (when configured)
// and returns the relative path suitable for [os.Root.Open].
func (m *Manager) stagingRelPath(filePath string) (string, error) {
	if strings.TrimSpace(filePath) == "" {
		return "", errors.New("order has no file path")
	}
	cleanTarget := filepath.Clean(filePath)
	if m.cfg.StagingDir == "" {
		return cleanTarget, nil
	}
	rootAbs := m.stagingRootAbs
	if rootAbs == "" {
		var err error
		rootAbs, err = filepath.Abs(m.cfg.StagingDir)
		if err != nil {
			return "", fmt.Errorf("resolve staging_dir %q: %w", m.cfg.StagingDir, err)
		}
	}
	targetAbs := cleanTarget
	if !filepath.IsAbs(targetAbs) {
		// On Windows, root-relative paths such as "/etc/passwd" or `\Windows\win.ini`
		// report filepath.IsAbs == false; reject them instead of joining into staging_dir.
		if strings.HasPrefix(filePath, "/") || strings.HasPrefix(filePath, `\`) {
			return "", fmt.Errorf("order file %q escapes configured staging_dir %q", filePath, m.cfg.StagingDir)
		}
		targetAbs = filepath.Join(rootAbs, targetAbs)
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("order file %q escapes configured staging_dir %q", filePath, m.cfg.StagingDir)
	}
	return rel, nil
}

// splitStagingFile opens filePath using kernel-enforced [os.OpenRoot] containment
// when StagingDir is configured, eliminating symlink traversal and TOCTOU races.
func (m *Manager) splitStagingFile(filePath string) (SplitResult, string, error) {
	rel, err := m.stagingRelPath(filePath)
	if err != nil {
		return SplitResult{}, "", err
	}
	if m.cfg.StagingDir == "" {
		res, splitErr := SplitFile(rel)
		return res, filepath.Base(rel), splitErr
	}
	root, err := os.OpenRoot(m.cfg.StagingDir)
	if err != nil {
		return SplitResult{}, "", fmt.Errorf("open staging root %q: %w", m.cfg.StagingDir, err)
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(rel)
	if err != nil {
		return SplitResult{}, "", fmt.Errorf("open staging file %q: %w", filePath, err)
	}
	defer func() { _ = f.Close() }()

	res, err := SplitReader(f)
	return res, filepath.Base(rel), err
}

type termBatch struct {
	addr    string
	lines   []string
	dstTime time.Time // non-zero for DaylightSavingTime orders (T8 -> [>8E01] -> >3E01... -> >9)
}

// targetScope describes which configured TermProto addresses an order targets.
type targetScope struct {
	addrs    []string            // matched configured addresses
	allowed  map[string]struct{} // non-nil when targeted is true
	targeted bool                // true when GID >= 0 or DID >= 0 constrained the target set
}

// targetAddresses resolves an Order's (GID, DID) filter against configured
// terminal addresses, supporting all four combinations:
//   - (GID >= 0, DID >= 0): exact single terminal address.
//   - (GID >= 0, DID <  0): all configured addresses on controller group GID.
//   - (GID <  0, DID >= 0): all configured addresses with device ID DID.
//   - (GID <  0, DID <  0): stream-wide broadcast across all configured addresses.
func (m *Manager) targetAddresses(o *Order) (targetScope, error) {
	allAddrs := m.sender.Addresses()
	if o.GID < 0 && o.DID < 0 {
		return targetScope{addrs: allAddrs}, nil
	}
	if o.GID > config.MaxTermProtoID || o.DID > config.MaxTermProtoID {
		return targetScope{}, fmt.Errorf("%w: gid=%d did=%d", TermProto.ErrInvalidAddress, o.GID, o.DID)
	}
	matched := make([]string, 0, len(allAddrs))
	allowed := make(map[string]struct{}, len(allAddrs))
	for _, addr := range allAddrs {
		gid, did, ok := TermProto.ParseAddress(addr)
		if !ok || (o.GID >= 0 && gid != o.GID) || (o.DID >= 0 && did != o.DID) {
			continue
		}
		matched = append(matched, addr)
		allowed[addr] = struct{}{}
	}
	return targetScope{addrs: matched, allowed: allowed, targeted: true}, nil
}

// runOrder dispatches an Order according to its normalized OrderType, matching
// standard TermProto order-execution semantics.
func (m *Manager) runOrder(ctx context.Context, o *Order) error {
	switch strings.ToLower(strings.TrimSpace(o.OrderType)) {
	case orderTypeDateTimeWrite:
		now := time.Now().In(m.loc)
		return m.runBroadcastCommand(ctx, o, func(addr string) string {
			return addr + TermProto.DateTimeWritePrefix + now.Format(TermProto.DateTimeWriteLayout)
		})
	case orderTypeDaylightSavingTime:
		return m.runDaylightSavingTime(ctx, o)
	case orderTypeOperatingModeWrite, orderTypeOperatingModeOnlineWrite,
		orderTypeOperatingModeOfflineWrite, orderTypeOperatingModeAutonomousWrite:
		mode := resolveOperatingMode(o.OrderType, o.Subcommand)
		cmdSuffix, ok := TermProto.OperatingModeCommand(mode)
		if !ok {
			return fmt.Errorf("unsupported operating mode %q", mode)
		}
		return m.runBroadcastCommand(ctx, o, func(addr string) string {
			return addr + cmdSuffix
		})
	case orderTypeShutdownStream:
		m.logger.InfoContext(ctx, "acknowledged ShutdownStream order", "order_id", o.ID)
		return nil
	default:
		return m.runOrderFile(ctx, o)
	}
}

func resolveOperatingMode(orderType, subcommand string) string {
	switch strings.ToLower(strings.TrimSpace(orderType)) {
	case orderTypeOperatingModeOnlineWrite:
		return config.ShutdownModeOnline
	case orderTypeOperatingModeOfflineWrite:
		return config.ShutdownModeOffline
	case orderTypeOperatingModeAutonomousWrite:
		return config.ShutdownModeAutonomous
	default:
		if strings.TrimSpace(subcommand) != "" {
			return subcommand
		}
		return config.ShutdownModeOnline
	}
}

// runDaylightSavingTime executes DST synchronization per targeted terminal
// using TermProto.BuildDSTFollowupRecords (3 steps on [666]/[751], 4 steps with
// >8E01 readback on legacy [660] controllers).
func (m *Manager) runDaylightSavingTime(ctx context.Context, o *Order) error {
	scope, err := m.targetAddresses(o)
	if err != nil {
		return err
	}
	now := time.Now().In(m.loc)
	batches := make([]termBatch, 0, len(scope.addrs))
	for _, addr := range scope.addrs {
		batches = append(batches, termBatch{addr: addr, dstTime: now})
	}
	return m.dispatchBatches(ctx, o, batches)
}

func (m *Manager) runBroadcastCommand(ctx context.Context, o *Order, build func(addr string) string) error {
	scope, err := m.targetAddresses(o)
	if err != nil {
		return err
	}
	batches := make([]termBatch, 0, len(scope.addrs))
	for _, addr := range scope.addrs {
		batches = append(batches, termBatch{addr: addr, lines: []string{build(addr)}})
		o.RecordsTotal++
	}
	return m.dispatchBatches(ctx, o, batches)
}

func (m *Manager) runOrderFile(ctx context.Context, o *Order) error {
	// If the order targets a specific GID/DID scope with no configured terminals
	// in this stream (e.g. legacy LegacyBridge ParameterDownload for GID 4/5/6),
	// complete FinishedOK without failing on missing staging files.
	scope, err := m.targetAddresses(o)
	if err != nil {
		return err
	}
	if scope.targeted && len(scope.addrs) == 0 {
		m.logger.InfoContext(ctx, "skipping order for unconfigured terminal scope",
			"order_id", o.ID, "gid", o.GID, "did", o.DID)
		return nil
	}

	var (
		split    SplitResult
		baseName string
	)
	if len(o.Data) > 0 {
		split, err = SplitBytes(o.Data)
		baseName = filepath.Base(o.File)
	} else {
		split, baseName, err = m.splitStagingFile(o.File)
	}
	if err != nil {
		return err
	}

	orderType := strings.ToLower(strings.TrimSpace(o.OrderType))
	isMaster := orderType == orderTypeMasterRecord ||
		(orderType == "" && strings.EqualFold(baseName, masterRecordFileName))
	isTransparent := orderType == orderTypeTransparentData

	// Persist UTF-16 BE audit split copies strictly inside cfg.DataDir via os.OpenRoot.
	suffix := auditSuffixParameter
	if isMaster {
		suffix = auditSuffixMasterRecord
	}
	if auditErr := writeAuditFilesContained(m.cfg.DataDir, o.Client, suffix, split.ByAddress); auditErr != nil {
		m.logger.WarnContext(ctx, "failed writing audit split files", "order_id", o.ID, "err", auditErr)
	}

	batches := buildFileOrderBatches(o, scope, split, isMaster, isTransparent)
	return m.dispatchBatches(ctx, o, batches)
}

func buildFileOrderBatches(
	o *Order,
	scope targetScope,
	split SplitResult,
	isMaster, isTransparent bool,
) []termBatch {
	if isTransparent && !scope.targeted && len(split.ByAddress) == 1 {
		return buildTransparentBroadcastBatches(o, scope.addrs, split)
	}

	batches := make([]termBatch, 0, len(split.ByAddress))
	for addr, lines := range split.ByAddress {
		if scope.targeted {
			if _, ok := scope.allowed[addr]; !ok {
				continue
			}
		}
		recs := lines
		if isTransparent && split.HasResetHeader {
			recs = make([]string, 0, len(lines)+1)
			recs = append(recs, addr+TermProto.BufferResetCmd)
			recs = append(recs, lines...)
		}
		o.RecordsTotal += len(recs)
		batches = append(batches, termBatch{addr: addr, lines: recs})
	}
	if isMaster && !scope.targeted {
		batches = appendSubterminalMasterCommits(o, batches, scope.addrs, split.ByAddress)
	}
	return batches
}

// buildTransparentBroadcastBatches broadcasts single-address template records
// (e.g. PARA.rec "000-00\r\n@@ >9") across all configured addresses.
func buildTransparentBroadcastBatches(o *Order, addrs []string, split SplitResult) []termBatch {
	var templateLines []string
	for _, lines := range split.ByAddress {
		templateLines = lines
	}
	batches := make([]termBatch, 0, len(addrs))
	for _, addr := range addrs {
		recs := make([]string, 0, len(templateLines)+1)
		if split.HasResetHeader {
			recs = append(recs, addr+TermProto.BufferResetCmd)
		}
		for _, l := range templateLines {
			if len(l) >= TermProto.AddrLen {
				recs = append(recs, addr+l[TermProto.AddrLen:])
			}
		}
		o.RecordsTotal += len(recs)
		batches = append(batches, termBatch{addr: addr, lines: recs})
	}
	return batches
}

// appendSubterminalMasterCommits appends "<subAddr> Y9" commits for RS-485
// sub-terminals whose master controller (DID=0) received master records during
// a stream-wide MasterRecordDownload (observed in live production captures).
func appendSubterminalMasterCommits(
	o *Order,
	batches []termBatch,
	addrs []string,
	byAddr map[string][]string,
) []termBatch {
	for _, subAddr := range addrs {
		if _, explicit := byAddr[subAddr]; explicit {
			continue
		}
		gid, did, ok := TermProto.ParseAddress(subAddr)
		if !ok || did == 0 {
			continue
		}
		masterAddr, fmtErr := TermProto.FormatAddress(gid, 0)
		if fmtErr != nil || len(byAddr[masterAddr]) == 0 {
			continue
		}
		o.RecordsTotal++
		batches = append(batches, termBatch{
			addr:  subAddr,
			lines: []string{subAddr + TermProto.MasterCommitCmd},
		})
	}
	return batches
}

// cappedErrorCollector bounds retained per-record errors (e.g. during a NACK
// storm on a large SEND.REC) so orders.json and heap usage stay bounded.
type cappedErrorCollector struct {
	mu      sync.Mutex
	samples []error
	total   int
}

func (c *cappedErrorCollector) add(err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	c.total++
	if len(c.samples) < maxBatchSampleErrors {
		c.samples = append(c.samples, err)
	}
	c.mu.Unlock()
}

func (c *cappedErrorCollector) err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.total == 0 {
		return nil
	}
	if c.total > len(c.samples) {
		suppressed := c.total - len(c.samples)
		all := make([]error, 0, len(c.samples)+1)
		all = append(all, c.samples...)
		all = append(all, fmt.Errorf("... and %d additional record error(s) suppressed", suppressed))
		return errors.Join(all...)
	}
	return errors.Join(c.samples...)
}

func (m *Manager) dispatchBatches(ctx context.Context, o *Order, batches []termBatch) error {
	// Group batches by physical controller IP so sub-terminals (@A..@H, AA..AP)
	// serialize naturally on a single goroutine per controller without sendCh contention.
	byController := make(map[string][]termBatch, len(batches))
	for _, b := range batches {
		key := m.sender.ControllerKey(b.addr)
		byController[key] = append(byController[key], b)
	}
	for _, group := range byController {
		slices.SortFunc(group, func(a, b termBatch) int {
			return strings.Compare(a.addr, b.addr)
		})
	}

	var (
		wg       sync.WaitGroup
		sent     atomic.Int64
		dstTotal atomic.Int64
		errColl  cappedErrorCollector
	)

	for ctrlKey, ctrlBatches := range byController {
		wg.Add(1)
		go func(key string, group []termBatch) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					m.logger.ErrorContext(ctx, "panic recovered in order controller worker",
						"controller", key, "panic", r, "stack", string(debug.Stack()))
					errColl.add(fmt.Errorf("controller %q panic: %v", key, r))
				}
			}()
			m.runControllerBatches(ctx, group, &sent, &dstTotal, &errColl)
		}(ctrlKey, ctrlBatches)
	}
	wg.Wait()
	o.RecordsSent = int(sent.Load())
	if dt := int(dstTotal.Load()); dt > 0 {
		o.RecordsTotal += dt
	}
	return errColl.err()
}

func (m *Manager) runControllerBatches(
	ctx context.Context,
	group []termBatch,
	sent, dstTotal *atomic.Int64,
	errColl *cappedErrorCollector,
) {
	sendLine := func(addr, rec string) bool {
		status, _, err := m.sender.SendRecord(ctx, addr, rec)
		if err != nil {
			if errors.Is(err, TermProto.ErrUnknownTerminal) {
				m.logger.DebugContext(ctx, "skipping record for unconfigured terminal", "addr", addr)
				return true
			}
			errColl.add(fmt.Errorf("addr %q: %w", addr, err))
			return true
		}
		if !TermProto.IsAckOK(status) {
			// Record the terminal NACK (e.g. 0x0004 on unsupported >3lk parameter)
			// so the order finishes FinishedError, while continuing remaining records
			// in the batch so trailing ">9" / "Y9" commit records are still delivered.
			errColl.add(fmt.Errorf("addr %q returned non-OK AckStatus=0x%04x", addr, status))
			return false
		}
		sent.Add(1)
		return false
	}

	for _, batch := range group {
		if ctx.Err() != nil {
			errColl.add(ctx.Err())
			return
		}
		if !batch.dstTime.IsZero() {
			m.runDSTBatch(ctx, batch, dstTotal, sendLine, errColl)
			continue
		}
		for _, rec := range batch.lines {
			if ctx.Err() != nil {
				errColl.add(ctx.Err())
				return
			}
			if sendLine(batch.addr, rec) {
				break
			}
		}
	}
}

func (m *Manager) runDSTBatch(
	ctx context.Context,
	batch termBatch,
	dstTotal *atomic.Int64,
	sendLine func(addr, rec string) bool,
	errColl *cappedErrorCollector,
) {
	// Step 1: T8 program-number read; IsDSTExtended is queried after T8 so a
	// newly observed SV1 reply can refine legacy [660] vs extended [666]/[751].
	dstTotal.Add(1)
	if sendLine(batch.addr, batch.addr+TermProto.ProgramNumberReadCmd) {
		return
	}
	followups := TermProto.BuildDSTFollowupRecords(batch.addr, batch.dstTime, m.loc, m.sender.IsDSTExtended(batch.addr))
	dstTotal.Add(int64(len(followups)))
	for _, rec := range followups {
		if ctx.Err() != nil {
			errColl.add(ctx.Err())
			return
		}
		if sendLine(batch.addr, rec) {
			return
		}
	}
}

func (m *Manager) backupLoop(ctx context.Context) {
	t, err := time.Parse(config.BackupTimeLayout, m.cfg.BackupTime)
	if err != nil {
		m.logger.ErrorContext(ctx, "invalid backup_time format; nightly backup scheduler disabled",
			"backup_time", m.cfg.BackupTime, "err", err)
		return
	}
	for {
		now := time.Now().In(m.loc)
		next := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, m.loc)
		if !next.After(now) {
			next = next.Add(hoursPerDay * time.Hour)
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			m.runBackupTick(ctx)
		}
	}
}

// runBackupTick executes the scheduled nightly health/telemetry check hook.
// Parameter uploads remain intentionally passive until hardware upload framing
// is explicitly configured.
func (m *Manager) runBackupTick(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			m.logger.ErrorContext(ctx, "panic recovered in nightly backup tick",
				"panic", r, "stack", string(debug.Stack()))
		}
	}()
	m.logger.InfoContext(ctx, "nightly parameter backup hook triggered", "scheduled", m.cfg.BackupTime)
	for _, h := range m.sender.Health() {
		if h.Online {
			m.logger.InfoContext(ctx, "nightly backup check",
				"terminal", h.Name, "tid", h.TerminalID, "online", h.Online)
		}
	}
}
