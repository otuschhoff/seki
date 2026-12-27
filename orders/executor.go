package orders

import (
	"bytes"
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
	o.Data = nil // release in-memory payload after execution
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
	addr    string
	lines   []string
	dstTime time.Time // non-zero for DaylightSavingTime orders (T8 -> >3E01... -> >9)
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

// runOrder dispatches an Order according to its Seki Command/OrderType, matching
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
	case orderTypeOperatingModeWrite:
		modeArg := o.Subcommand
		if modeArg == "" {
			modeArg = config.ShutdownModeOnline
		}
		return m.runOperatingMode(ctx, o, modeArg)
	case orderTypeOperatingModeOnlineWrite:
		return m.runOperatingMode(ctx, o, config.ShutdownModeOnline)
	case orderTypeOperatingModeOfflineWrite:
		return m.runOperatingMode(ctx, o, config.ShutdownModeOffline)
	case orderTypeOperatingModeAutonomousWrite:
		return m.runOperatingMode(ctx, o, config.ShutdownModeAutonomous)
	case orderTypeShutdownStream:
		m.logger.Info("acknowledged ShutdownStream order", "order_id", o.ID)
		return nil
	default:
		return m.runOrderFile(ctx, o)
	}
}

func (m *Manager) runOperatingMode(ctx context.Context, o *Order, mode string) error {
	cmdSuffix, ok := TermProto.OperatingModeCommand(mode)
	if !ok {
		return fmt.Errorf("unsupported operating mode %q", mode)
	}
	return m.runBroadcastCommand(ctx, o, func(addr string) string {
		return addr + cmdSuffix
	})
}

// runDaylightSavingTime executes DST synchronization per terminal
// (verified against live UDP packet captures):
//  1. "<addr> T8" — read terminal program number ("<addr>0SV1...")
//  2. "<addr> >8E01" — (legacy 14-char [660] controllers only) read current DST record
//  3. "<addr> >3E01..." — write 14-char legacy ([660]) or 23-char extended ([666]/[751]) next-DST record
//  4. "<addr> >9" — commit parameter update
func (m *Manager) runDaylightSavingTime(ctx context.Context, o *Order) error {
	addrs, _, err := m.targetAddresses(o)
	if err != nil {
		return err
	}
	now := time.Now().In(m.loc)
	batches := make([]termBatch, 0, len(addrs))
	for _, addr := range addrs {
		batches = append(batches, termBatch{addr: addr, dstTime: now})
		if m.sender.IsDSTExtended(addr) {
			o.RecordsTotal += 3
		} else {
			o.RecordsTotal += 4
		}
	}
	return m.dispatchBatches(ctx, o, batches)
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

	var (
		split    SplitResult
		baseName string
	)
	if len(o.Data) > 0 {
		split, err = SplitReader(bytes.NewReader(o.Data))
		baseName = filepath.Base(o.File)
	} else {
		split, baseName, err = m.splitStagingFile(o.File)
	}
	if err != nil {
		return err
	}

	// Write audit copies in UTF-16 BE with BOM audit layout.
	isMaster := strings.Contains(strings.ToLower(o.OrderType), "master") || strings.EqualFold(baseName, masterRecordFileName)
	suffix := auditSuffixParameter
	if isMaster {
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
				recs = append(recs, addr+TermProto.BufferResetCmd)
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
				recs = append(recs, addr+TermProto.BufferResetCmd)
				recs = append(recs, lines...)
			}
			o.RecordsTotal += len(recs)
			batches = append(batches, termBatch{addr: addr, lines: recs})
		}
		// During stream-wide MasterRecordDownload (SEND.REC), stream-wide sync also sends
		// "<subAddr> Y9" commits to RS-485 sub-terminals whose master controller (DID=0)
		// received master records (observed at +78.63s..+97.74s in live capture).
		if isMaster && targetAddr == "" {
			for _, subAddr := range addrs {
				if _, explicit := split.ByAddress[subAddr]; explicit {
					continue
				}
				gid, did, ok := TermProto.ParseAddress(subAddr)
				if !ok || did == 0 {
					continue
				}
				masterAddr, err := TermProto.FormatAddress(gid, 0)
				if err != nil {
					continue
				}
				if masterLines := split.ByAddress[masterAddr]; len(masterLines) > 0 {
					o.RecordsTotal++
					batches = append(batches, termBatch{
						addr:  subAddr,
						lines: []string{subAddr + TermProto.MasterCommitCmd},
					})
				}
			}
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
	recordErr := func(e error) {
		errMu.Lock()
		errs = append(errs, e)
		errMu.Unlock()
	}

	for ctrlKey, ctrlBatches := range byController {
		key := ctrlKey
		group := ctrlBatches
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					m.logger.Error("panic recovered in order controller worker", "controller", key, "panic", r, "stack", string(debug.Stack()))
					recordErr(fmt.Errorf("controller %q panic: %v", key, r))
				}
			}()
			sendLine := func(addr, rec string) (transportAbort bool) {
				status, _, err := m.sender.SendRecord(ctx, addr, rec)
				if err != nil {
					if errors.Is(err, TermProto.ErrUnknownTerminal) {
						m.logger.Debug("skipping record for unconfigured terminal", "addr", addr)
						return true
					}
					recordErr(fmt.Errorf("addr %q: %w", addr, err))
					return true
				}
				if !TermProto.IsAckOK(status) {
					// Record the terminal NACK (e.g. 0x0004 on unsupported >3lk parameter)
					// so the order finishes FinishedError, while continuing remaining records
					// in the batch so trailing ">9" / "Y9" commit records are still delivered
					// (verified against captured controller traffic seq=15967..15968).
					recordErr(fmt.Errorf("addr %q returned non-OK AckStatus=0x%04x", addr, status))
					return false
				}
				sent.Add(1)
				return false
			}

			for _, batch := range group {
				if ctx.Err() != nil {
					recordErr(ctx.Err())
					break
				}
				if !batch.dstTime.IsZero() {
					if sendLine(batch.addr, batch.addr+TermProto.ProgramNumberReadCmd) {
						continue
					}
					extended := m.sender.IsDSTExtended(batch.addr)
					if !extended {
						if sendLine(batch.addr, batch.addr+TermProto.DSTReadCmd) {
							continue
						}
					}
					dstRec := TermProto.FormatDSTRecord(batch.addr, batch.dstTime, m.loc, extended)
					if sendLine(batch.addr, dstRec) {
						continue
					}
					_ = sendLine(batch.addr, batch.addr+TermProto.ParameterCommitCmd)
					continue
				}
				for _, rec := range batch.lines {
					if ctx.Err() != nil {
						recordErr(ctx.Err())
						break
					}
					if sendLine(batch.addr, rec) {
						break
					}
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
		m.logger.Error("invalid backup_time format; nightly backup scheduler disabled", "backup_time", m.cfg.BackupTime, "err", err)
		return
	}
	for {
		now := time.Now().In(m.loc)
		next := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, m.loc)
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
