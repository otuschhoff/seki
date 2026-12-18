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

func (m *Manager) executeOrder(ctx context.Context, id string) {
	o, ok := m.store.Get(id)
	if !ok {
		return
	}
	o.State = StateRunning
	o.StartedAt = time.Now().UTC()
	m.store.PutMemoryOnly(o)

	err := m.safeRunOrder(ctx, &o)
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

func (m *Manager) safeRunOrder(ctx context.Context, o *Order) (err error) {
	defer func() {
		if r := recover(); r != nil {
			m.logger.Error("panic recovered executing order", "order_id", o.ID, "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("internal panic executing order: %v", r)
		}
	}()
	return m.runOrder(ctx, o)
}

// stagingRelPath validates that filePath stays within cfg.StagingDir (when configured)
// and returns the relative path suitable for os.Root.Open.
func (m *Manager) stagingRelPath(filePath string) (string, error) {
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
	targetAbs := cleanTarget
	if !filepath.IsAbs(targetAbs) {
		targetAbs = filepath.Join(rootAbs, targetAbs)
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("order file %q escapes configured staging_dir %q", filePath, m.cfg.StagingDir)
	}
	return rel, nil
}

// splitStagingFile opens filePath using kernel-enforced os.OpenRoot containment
// when StagingDir is configured, eliminating symlink traversal and TOCTOU races.
func (m *Manager) splitStagingFile(filePath string) (SplitResult, string, error) {
	rel, err := m.stagingRelPath(filePath)
	if err != nil {
		return SplitResult{}, "", err
	}
	if m.cfg.StagingDir == "" {
		res, err := SplitFile(rel)
		return res, filepath.Base(rel), err
	}
	root, err := os.OpenRoot(m.cfg.StagingDir)
	if err != nil {
		return SplitResult{}, "", fmt.Errorf("open staging root %q: %w", m.cfg.StagingDir, err)
	}
	defer root.Close()

	f, err := root.Open(rel)
	if err != nil {
		return SplitResult{}, "", fmt.Errorf("open staging file %q: %w", filePath, err)
	}
	defer f.Close()

	res, err := SplitReader(f)
	return res, filepath.Base(rel), err
}

type termBatch struct {
	addr  string
	lines []string
}

func (m *Manager) targetAddresses(o *Order) ([]string, string, error) {
	allAddrs := m.sender.Addresses()
	if o.GID >= 0 && o.DID >= 0 {
		addr, err := TermProto.FormatAddress(o.GID, o.DID)
		if err != nil {
			return nil, "", err
		}
		for _, a := range allAddrs {
			if a == addr {
				return []string{addr}, addr, nil
			}
		}
		return nil, addr, nil
	}
	return allAddrs, "", nil
}

func (m *Manager) runOrder(ctx context.Context, o *Order) error {
	switch strings.ToLower(strings.TrimSpace(o.OrderType)) {
	case orderTypeDateTimeWrite:
		return m.runBroadcastCommand(ctx, o, func(addr string) string {
			return addr + TermProtoDateTimePrefix + time.Now().Format(TermProtoDateTimeLayout)
		})
	case orderTypeDaylightSavingTime:
		return m.runBroadcastCommand(ctx, o, func(addr string) string {
			return addr + TermProtoDSTCmd
		})
	case orderTypeShutdownStream:
		m.logger.Info("acknowledged ShutdownStream order", "order_id", o.ID)
		return nil
	default:
		return m.runOrderFile(ctx, o)
	}
}

func (m *Manager) runBroadcastCommand(ctx context.Context, o *Order, build func(addr string) string) error {
	addrs, _, err := m.targetAddresses(o)
	if err != nil {
		return err
	}
	batches := make([]termBatch, 0, len(addrs))
	for _, addr := range addrs {
		batches = append(batches, termBatch{addr: addr, lines: []string{build(addr)}})
		o.RecordsTotal++
	}
	return m.dispatchBatches(ctx, o, batches)
}

func (m *Manager) runOrderFile(ctx context.Context, o *Order) error {
	// If the order targets a specific GID/DID not configured in this stream
	// (e.g. legacy LegacyBridge ParameterDownload for GID 4/5/6), complete FinishedOK
	// without erroring on missing staging files, matching the TermProto wire specification.
	addrs, targetAddr, err := m.targetAddresses(o)
	if err != nil {
		return err
	}
	if targetAddr != "" && len(addrs) == 0 {
		m.logger.Info("skipping order for unconfigured terminal", "order_id", o.ID, "gid", o.GID, "did", o.DID, "addr", targetAddr)
		return nil
	}

	split, baseName, err := m.splitStagingFile(o.File)
	if err != nil {
		return err
	}

	// Write audit copies in UTF-16 BE with BOM audit layout.
	suffix := auditSuffixParameter
	if strings.Contains(strings.ToLower(o.OrderType), "master") || strings.EqualFold(baseName, masterRecordFileName) {
		suffix = auditSuffixMasterRecord
	}
	auditDir := filepath.Join(m.cfg.DataDir, o.Client, suffix)
	if err := WriteAuditFiles(auditDir, suffix, split.ByAddress); err != nil {
		m.logger.Warn("failed writing audit split files", "err", err)
	}

	isTransparent := strings.EqualFold(strings.TrimSpace(o.OrderType), orderTypeTransparentData)
	var batches []termBatch

	if isTransparent && targetAddr == "" && len(split.ByAddress) == 1 {
		// Broadcast template records (e.g. PARA.rec "000-00\r\n@@ >9") across all
		// configured terminals and sub-terminals, matching observed controller wire traffic.
		var templateLines []string
		for _, lines := range split.ByAddress {
			templateLines = lines
		}
		batches = make([]termBatch, 0, len(addrs))
		for _, addr := range addrs {
			recs := make([]string, 0, len(templateLines)+1)
			if split.HasResetHeader {
				recs = append(recs, addr+TermProtoResetRecordCmd)
			}
			for _, l := range templateLines {
				if len(l) >= 2 {
					recs = append(recs, addr+l[2:])
				}
			}
			o.RecordsTotal += len(recs)
			batches = append(batches, termBatch{addr: addr, lines: recs})
		}
	} else {
		batches = make([]termBatch, 0, len(split.ByAddress))
		for addr, lines := range split.ByAddress {
			if targetAddr != "" && addr != targetAddr {
				continue
			}
			recs := lines
			if isTransparent && split.HasResetHeader {
				recs = make([]string, 0, len(lines)+1)
				recs = append(recs, addr+TermProtoResetRecordCmd)
				recs = append(recs, lines...)
			}
			o.RecordsTotal += len(recs)
			batches = append(batches, termBatch{addr: addr, lines: recs})
		}
	}

	return m.dispatchBatches(ctx, o, batches)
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
		wg    sync.WaitGroup
		sent  atomic.Int64
		errMu sync.Mutex
		errs  []error
	)
	for ctrlKey, ctrlBatches := range byController {
		key := ctrlKey
		group := ctrlBatches
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					m.logger.Error("panic recovered in order controller worker", "controller", key, "panic", r, "stack", string(debug.Stack()))
					errMu.Lock()
					errs = append(errs, fmt.Errorf("controller %q panic: %v", key, r))
					errMu.Unlock()
				}
			}()
			for _, batch := range group {
				for _, rec := range batch.lines {
					status, _, err := m.sender.SendRecord(ctx, batch.addr, rec)
					if err != nil {
						if errors.Is(err, TermProto.ErrUnknownTerminal) {
							m.logger.Debug("skipping record for unconfigured terminal", "addr", batch.addr)
							break
						}
						errMu.Lock()
						errs = append(errs, fmt.Errorf("addr %q: %w", batch.addr, err))
						errMu.Unlock()
						break
					}
					if !TermProto.IsAckOK(status) {
						errMu.Lock()
						errs = append(errs, fmt.Errorf("addr %q returned non-OK AckStatus=0x%04x", batch.addr, status))
						errMu.Unlock()
						break
					}
					sent.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	o.RecordsSent = int(sent.Load())
	return errors.Join(errs...)
}

func (m *Manager) backupLoop(ctx context.Context) {
	t, err := time.Parse(config.BackupTimeLayout, m.cfg.BackupTime)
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
			m.runBackupTick()
		}
	}
}

func (m *Manager) runBackupTick() {
	defer func() {
		if r := recover(); r != nil {
			m.logger.Error("panic recovered in nightly backup tick", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	// TODO: trigger TermProto parameter upload once wire command is verified in live pcap.
	m.logger.Info("nightly parameter backup hook triggered", "scheduled", m.cfg.BackupTime)
	for _, h := range m.sender.Health() {
		if h.Online {
			m.logger.Info("nightly backup check", "terminal", h.Name, "tid", h.TerminalID, "online", h.Online)
		}
	}
}
