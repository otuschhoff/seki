package TermProto

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"sort"
	"sync"
	"time"
)

// runPerController groups addrs by physical controller IP and runs fn sequentially
// for each address on a controller (one goroutine per controller IP) with panic recovery.
func (e *Engine) runPerController(ctx context.Context, addrs []string, fn func(addr string) error) error {
	if len(addrs) == 0 {
		return nil
	}
	byController := make(map[string][]string, len(addrs))
	for _, addr := range addrs {
		key := e.ControllerKey(addr)
		byController[key] = append(byController[key], addr)
	}
	for _, group := range byController {
		sort.Strings(group)
	}

	var (
		wg    sync.WaitGroup
		errMu sync.Mutex
		errs  []error
	)
	recordErr := func(err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		errs = append(errs, err)
		errMu.Unlock()
	}

	for ctrlKey, ctrlGroup := range byController {
		key := ctrlKey
		group := ctrlGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					e.logger.Error("panic recovered in TermProto controller worker", "controller", key, "panic", r, "stack", string(debug.Stack()))
					recordErr(fmt.Errorf("controller %q panic: %v", key, r))
				}
			}()
			for _, addr := range group {
				if ctx.Err() != nil {
					recordErr(ctx.Err())
					return
				}
				recordErr(fn(addr))
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (e *Engine) sendOneChecked(ctx context.Context, addr, rec string) (transportAbort bool, err error) {
	status, _, sendErr := e.SendRecord(ctx, addr, rec)
	if sendErr != nil {
		if errors.Is(sendErr, ErrUnknownTerminal) {
			e.logger.Debug("skipping direct record for unconfigured terminal", "addr", addr)
			return true, nil
		}
		return true, fmt.Errorf("addr %q: %w", addr, sendErr)
	}
	if !IsAckOK(status) {
		return false, fmt.Errorf("addr %q returned non-OK AckStatus=0x%04x", addr, status)
	}
	return false, nil
}

// SendBatches delivers per-address TermProto record batches directly to terminals,
// parallelized across physical controllers (one sequential goroutine per controller IP)
// without any LegacyBridge staging-file or XML order serialization.
// Non-OK terminal ACK statuses are recorded while continuing the remaining records in
// the batch so trailing Y9 / >9 commit records still reach the terminal.
func (e *Engine) SendBatches(ctx context.Context, byAddr map[string][]string) error {
	addrs := make([]string, 0, len(byAddr))
	for addr, lines := range byAddr {
		if len(lines) > 0 {
			addrs = append(addrs, addr)
		}
	}
	return e.runPerController(ctx, addrs, func(addr string) error {
		var errs []error
		for _, rec := range byAddr[addr] {
			if ctx.Err() != nil {
				errs = append(errs, ctx.Err())
				break
			}
			abort, err := e.sendOneChecked(ctx, addr, rec)
			if err != nil {
				errs = append(errs, err)
			}
			if abort {
				break
			}
		}
		return errors.Join(errs...)
	})
}

// BroadcastCommit sends "<addr> >9" parameter commits directly to every configured terminal.
func (e *Engine) BroadcastCommit(ctx context.Context) error {
	addrs := e.Addresses()
	byAddr := make(map[string][]string, len(addrs))
	for _, addr := range addrs {
		byAddr[addr] = []string{addr + ParameterCommitCmd}
	}
	return e.SendBatches(ctx, byAddr)
}

// SyncDateTime sends "<addr> U1YYMMDDHHMMSS" clock updates directly to every configured terminal.
func (e *Engine) SyncDateTime(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		now = time.Now()
	}
	ts := now.In(e.cfg.Location()).Format(DateTimeWriteLayout)
	addrs := e.Addresses()
	byAddr := make(map[string][]string, len(addrs))
	for _, addr := range addrs {
		byAddr[addr] = []string{addr + DateTimeWritePrefix + ts}
	}
	return e.SendBatches(ctx, byAddr)
}

// SyncDST sends the DST schedule directly to every configured terminal.
// Extended controllers ([666]/[751]) run 3 steps (T8 -> >3E01... -> >9);
// legacy 14-char controllers ([660]) run 4 steps (T8 -> >8E01 read -> >3E01... -> >9),
// matching observed TermProto controller wire traffic.
func (e *Engine) SyncDST(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		now = time.Now()
	}
	loc := e.cfg.Location()
	return e.runPerController(ctx, e.Addresses(), func(addr string) error {
		var errs []error
		if abort, err := e.sendOneChecked(ctx, addr, addr+ProgramNumberReadCmd); err != nil {
			errs = append(errs, err)
			if abort {
				return errors.Join(errs...)
			}
		}
		extended := e.IsDSTExtended(addr)
		if !extended {
			if abort, err := e.sendOneChecked(ctx, addr, addr+DSTReadCmd); err != nil {
				errs = append(errs, err)
				if abort {
					return errors.Join(errs...)
				}
			}
		}
		dstRec := FormatDSTRecord(addr, now, loc, extended)
		if abort, err := e.sendOneChecked(ctx, addr, dstRec); err != nil {
			errs = append(errs, err)
			if abort {
				return errors.Join(errs...)
			}
		}
		if _, err := e.sendOneChecked(ctx, addr, addr+ParameterCommitCmd); err != nil {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})
}
