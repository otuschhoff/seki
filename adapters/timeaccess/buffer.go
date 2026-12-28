package timeaccess

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/internal/fsutil"
)

const (
	// DefaultBufferFileName is the default filename for the local booking catch-up spool.
	DefaultBufferFileName = "timeaccess_bookings.spool"

	defaultBufferReplayInterval = 10 * time.Second
	defaultMSSQLPort            = "1433"
	bufferScannerMaxBytes       = 64 * 1024
	bufferReplayBatchSize       = 64
)

// DSNInfo holds sanitized (password-redacted) SQL Server connection metadata.
type DSNInfo struct {
	Driver      string `json:"driver"`
	Server      string `json:"server"`
	Port        string `json:"port"`
	Database    string `json:"database"`
	Username    string `json:"username"`
	Encrypt     string `json:"encrypt"`
	RedactedDSN string `json:"redacted_dsn"`
}

// SanitizeDSN parses a sqlserver:// DSN and strips any password so it is safe
// to display in sekictl or logs.
func SanitizeDSN(dsn string) DSNInfo {
	info := DSNInfo{Driver: "sqlserver"}
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" {
		return info
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" {
		info.RedactedDSN = "<unparseable-dsn-redacted>"
		return info
	}
	info.Driver = u.Scheme
	info.Server = u.Hostname()
	info.Port = u.Port()
	if info.Port == "" {
		info.Port = defaultMSSQLPort
	}
	if u.User != nil {
		info.Username = u.User.Username()
		if _, hasPass := u.User.Password(); hasPass {
			u.User = url.UserPassword(info.Username, "***")
		}
	}
	q := u.Query()
	for k, vals := range q {
		if len(vals) == 0 {
			continue
		}
		switch strings.ToLower(k) {
		case "database":
			info.Database = vals[0]
		case "encrypt":
			info.Encrypt = vals[0]
		case "password", "pwd":
			q.Set(k, "***")
		}
	}
	u.RawQuery = q.Encode()
	info.RedactedDSN = u.String()
	return info
}

// BufferStats summarizes the current state of the local DB catch-up buffer.
type BufferStats struct {
	BufferFile    string    `json:"buffer_file"`
	PendingCount  int64     `json:"pending_count"`
	ReplayedTotal uint64    `json:"replayed_total"`
	LastError     string    `json:"last_error,omitempty"`
	LastReplayAt  time.Time `json:"last_replay_at,omitzero"`
}

// BufferedStore wraps any Store with a crash-safe local JSONL booking buffer.
// When the TimeAccess SQL Server is unreachable, InsertBooking durably appends
// the booking to disk and returns nil so terminals do not stall or overflow
// their internal ring buffers. A background replay loop automatically drains
// buffered bookings in strict FIFO order once SQL Server recovers.
type BufferedStore struct {
	inner          Store
	bufferPath     string
	offsetPath     string
	replayInterval time.Duration
	logger         *slog.Logger

	fileMu     sync.Mutex // guards appendFile, offset, and compaction (never held across SQL I/O)
	appendFile *os.File
	offset     int64

	replayMu sync.Mutex // serializes DrainOnce replays
	pending  atomic.Int64
	replayed atomic.Uint64

	errMu        sync.RWMutex
	lastError    string
	lastReplayAt time.Time

	lifecycleMu sync.Mutex
	started     bool
	cancel      context.CancelFunc
	wakeCh      chan struct{}
	wg          sync.WaitGroup
}

// NewBufferedStore wraps inner with durable booking buffering at bufferPath.
// Any un-replayed records already present on disk from a previous crash/restart
// are counted immediately and drained once StartReplay runs.
func NewBufferedStore(inner Store, bufferPath string, replayInterval time.Duration, logger *slog.Logger) (*BufferedStore, error) {
	if inner == nil {
		return nil, errors.New("timeaccess: inner store is required")
	}
	if strings.TrimSpace(bufferPath) == "" {
		return nil, errors.New("timeaccess: bufferPath is required")
	}
	if replayInterval <= 0 {
		replayInterval = defaultBufferReplayInterval
	}
	if logger == nil {
		logger = slog.Default()
	}
	if err := os.MkdirAll(filepath.Dir(bufferPath), fsutil.DirPerm); err != nil {
		return nil, fmt.Errorf("create buffer dir: %w", err)
	}

	bs := &BufferedStore{
		inner:          inner,
		bufferPath:     bufferPath,
		offsetPath:     bufferPath + ".offset",
		replayInterval: replayInterval,
		logger:         logger.With("component", "timeaccess-buffer"),
		wakeCh:         make(chan struct{}, 1),
	}
	bs.offset = bs.loadOffset()
	bs.pending.Store(bs.countPendingLocked())
	return bs, nil
}

// StartReplay starts the background SQL catch-up worker. Calling StartReplay
// more than once without StopReplay is a no-op.
func (s *BufferedStore) StartReplay(ctx context.Context) {
	s.lifecycleMu.Lock()
	if s.started {
		s.lifecycleMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.started = true
	s.wg.Add(1)
	s.lifecycleMu.Unlock()

	go func() {
		defer s.wg.Done()
		s.replayLoop(runCtx)
	}()
	if s.pending.Load() > 0 {
		s.triggerReplay()
	}
}

// StopReplay stops the background catch-up worker cleanly. Safe to call multiple times.
func (s *BufferedStore) StopReplay() {
	s.lifecycleMu.Lock()
	if !s.started {
		s.lifecycleMu.Unlock()
		return
	}
	cancel := s.cancel
	s.cancel = nil
	s.started = false
	s.lifecycleMu.Unlock()

	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

// Stats returns a point-in-time snapshot of buffer backlog and replay counters.
func (s *BufferedStore) Stats() BufferStats {
	s.errMu.RLock()
	lastErr := s.lastError
	lastAt := s.lastReplayAt
	s.errMu.RUnlock()
	return BufferStats{
		BufferFile:    s.bufferPath,
		PendingCount:  s.pending.Load(),
		ReplayedTotal: s.replayed.Load(),
		LastError:     lastErr,
		LastReplayAt:  lastAt,
	}
}

// BufferMetrics returns pending buffered bookings and cumulative replayed count
// for optional InfluxDB daemon telemetry export.
func (s *BufferedStore) BufferMetrics() (int64, uint64) {
	return s.pending.Load(), s.replayed.Load()
}

// Ping checks the underlying store's health if it implements Pinger.
func (s *BufferedStore) Ping(ctx context.Context) error {
	if p, ok := s.inner.(Pinger); ok {
		if err := p.Ping(ctx); err != nil {
			return fmt.Errorf("ping timeaccess store: %w", err)
		}
	}
	return nil
}

// LoadActiveTerminals delegates terminal loading to the underlying [Store].
func (s *BufferedStore) LoadActiveTerminals(ctx context.Context) ([]Terminal, error) {
	out, err := s.inner.LoadActiveTerminals(ctx)
	if err != nil {
		return nil, fmt.Errorf("load active terminals: %w", err)
	}
	return out, nil
}

// LoadActiveEmployees delegates employee loading to the underlying [Store].
func (s *BufferedStore) LoadActiveEmployees(ctx context.Context, filter []BadgeQueueItem) ([]Employee, error) {
	out, err := s.inner.LoadActiveEmployees(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("load active employees: %w", err)
	}
	return out, nil
}

// LoadBadgeDirectory returns enriched badge directory rows from the underlying
// [BadgeDirectoryLoader] when supported, falling back to LoadActiveEmployees.
func (s *BufferedStore) LoadBadgeDirectory(ctx context.Context) ([]BadgeDirectoryEntry, error) {
	if loader, ok := s.inner.(BadgeDirectoryLoader); ok {
		out, err := loader.LoadBadgeDirectory(ctx)
		if err != nil {
			return nil, fmt.Errorf("load badge directory: %w", err)
		}
		return out, nil
	}
	emps, err := s.inner.LoadActiveEmployees(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("load active employees for badge directory: %w", err)
	}
	return employeesToBadgeDirectory(emps), nil
}

// LoadAccessRules delegates access-rule loading to the underlying [Store].
func (s *BufferedStore) LoadAccessRules(ctx context.Context) ([]AccessRule, error) {
	out, err := s.inner.LoadAccessRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("load access rules: %w", err)
	}
	return out, nil
}

// LoadAccessGroups delegates access-group loading to the underlying [AccessGroupLoader] when supported.
func (s *BufferedStore) LoadAccessGroups(ctx context.Context) ([]AccessGroup, error) {
	if loader, ok := s.inner.(AccessGroupLoader); ok {
		out, err := loader.LoadAccessGroups(ctx)
		if err != nil {
			return nil, fmt.Errorf("load access groups: %w", err)
		}
		return out, nil
	}
	return nil, nil
}

// PopBadgeQueue delegates badge-queue draining to the underlying [Store].
func (s *BufferedStore) PopBadgeQueue(ctx context.Context) ([]BadgeQueueItem, error) {
	out, err := s.inner.PopBadgeQueue(ctx)
	if err != nil {
		return nil, fmt.Errorf("pop badge queue: %w", err)
	}
	return out, nil
}

// PollAndClearFlag delegates FLAGS polling to the underlying [Store].
func (s *BufferedStore) PollAndClearFlag(ctx context.Context, flnr int) (bool, error) {
	ok, err := s.inner.PollAndClearFlag(ctx, flnr)
	if err != nil {
		return false, fmt.Errorf("poll flag %d: %w", flnr, err)
	}
	return ok, nil
}

// WriteEvent delegates EREIGNIS logging to the underlying [Store].
func (s *BufferedStore) WriteEvent(ctx context.Context, level int, msg string) error {
	if err := s.inner.WriteEvent(ctx, level, msg); err != nil {
		return fmt.Errorf("write timeaccess event: %w", err)
	}
	return nil
}

// Close stops the replay loop, closes the local append file, and closes the underlying [Store].
func (s *BufferedStore) Close() error {
	s.StopReplay()
	s.fileMu.Lock()
	var closeErr error
	if s.appendFile != nil {
		closeErr = s.appendFile.Close()
		s.appendFile = nil
	}
	s.fileMu.Unlock()
	return errors.Join(closeErr, s.inner.Close())
}

// InsertBooking writes directly to SQL Server when healthy and no backlog exists.
// If SQL Server fails or a backlog is already queued (preserving strict FIFO order),
// it durably appends the booking to the local spool file and returns nil.
func (s *BufferedStore) InsertBooking(ctx context.Context, b ParsedBooking) error {
	if b.Kind == BookingKindStatus {
		return nil
	}
	if s.pending.Load() == 0 {
		err := s.inner.InsertBooking(ctx, b)
		if err == nil {
			return nil
		}
		s.recordError(err)
		s.logger.WarnContext(ctx, "TimeAccess SQL insert failed; buffering booking locally for catch-up",
			"terminal", b.Terminal, "code", b.Code, "err", err)
	}
	if err := s.appendBuffer(b); err != nil {
		return fmt.Errorf("durable buffer append failed: %w", err)
	}
	s.triggerReplay()
	return nil
}

type bufferedLine struct {
	raw       []byte
	endOffset int64
	oversized bool
}

// replayBufferedItem unmarshals and inserts one buffered line. Corrupt or
// oversized lines are logged and skipped (returning inserted=false, err=nil)
// so a single bad line never permanently blocks FIFO catch-up.
func (s *BufferedStore) replayBufferedItem(ctx context.Context, item bufferedLine) (bool, error) {
	if item.oversized {
		s.logger.WarnContext(ctx, "skipping oversized corrupted buffered booking line", "limit", bufferScannerMaxBytes)
		return false, nil
	}
	trimmed := strings.TrimSpace(string(item.raw))
	if trimmed == "" {
		return false, nil
	}
	var b ParsedBooking
	if err := json.Unmarshal([]byte(trimmed), &b); err != nil {
		s.logger.WarnContext(ctx, "skipping corrupt buffered booking line", "err", err)
		return false, nil
	}
	if err := s.inner.InsertBooking(ctx, b); err != nil {
		return false, fmt.Errorf("replay buffered booking: %w", err)
	}
	return true, nil
}

// DrainOnce attempts to replay all currently buffered bookings to SQL Server in FIFO order.
// fileMu is NEVER held across SQL I/O so live bookings can still be appended concurrently
// without stalling terminal ACKs. Lines are read and checkpointed in batches (and flushed
// immediately on error, cancellation, or EOF compaction) to avoid per-line file opens and fsyncs.
func (s *BufferedStore) DrainOnce(ctx context.Context) (int, error) {
	s.replayMu.Lock()
	defer s.replayMu.Unlock()

	replayed := 0
	for {
		if ctx.Err() != nil {
			return replayed, ctx.Err()
		}
		batch, done, err := s.readNextBufferedBatch(bufferReplayBatchSize)
		if err != nil {
			return replayed, err
		}
		if done {
			break
		}

		var lastOffset int64
		processed := 0
		for _, item := range batch {
			if ctx.Err() != nil {
				s.advanceOffsetBatch(lastOffset, processed)
				return replayed, ctx.Err()
			}
			inserted, ierr := s.replayBufferedItem(ctx, item)
			if ierr != nil {
				s.advanceOffsetBatch(lastOffset, processed)
				s.recordError(ierr)
				return replayed, ierr
			}
			if inserted {
				replayed++
				s.replayed.Add(1)
			}
			lastOffset = item.endOffset
			processed++
		}
		s.advanceOffsetBatch(lastOffset, processed)
	}

	if replayed > 0 {
		s.errMu.Lock()
		s.lastError = ""
		s.lastReplayAt = time.Now().UTC()
		s.errMu.Unlock()
		s.logger.InfoContext(ctx, "replayed buffered bookings to TimeAccess SQL", "count", replayed, "remaining", s.pending.Load())
	}
	return replayed, nil
}

// readBoundedBufferLine reads one newline-terminated line from r while capping
// memory at maxBytes so a corrupted/unterminated buffer file can never cause OOM.
func readBoundedBufferLine(r *bufio.Reader, maxBytes int) ([]byte, int64, bool, bool, error) {
	var buf []byte
	var consumed int64
	oversized := false
	for {
		frag, err := r.ReadSlice('\n')
		consumed += int64(len(frag))
		if !oversized {
			if len(buf)+len(frag) > maxBytes {
				oversized = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			wrapped := fmt.Errorf("read buffer line: %w", err)
			if len(frag) > 0 && frag[len(frag)-1] == '\n' {
				return buf, consumed, true, oversized, wrapped
			}
			return nil, consumed, false, oversized, wrapped
		}
		return buf, consumed, true, oversized, nil
	}
}

func (s *BufferedStore) readNextBufferedBatch(maxLines int) ([]bufferedLine, bool, error) {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()

	f, err := os.Open(s.bufferPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.pending.Store(0)
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("open booking buffer %q: %w", s.bufferPath, err)
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("stat booking buffer %q: %w", s.bufferPath, err)
	}
	if s.offset > info.Size() {
		s.offset = 0
	}
	if s.offset == info.Size() {
		s.pending.Store(0)
		if info.Size() > 0 {
			_ = f.Close()
			s.compactLocked()
		}
		return nil, true, nil
	}
	if _, err := f.Seek(s.offset, io.SeekStart); err != nil {
		return nil, false, fmt.Errorf("seek booking buffer %q: %w", s.bufferPath, err)
	}

	r := bufio.NewReaderSize(f, bufferScannerMaxBytes)
	curOffset := s.offset
	batch := make([]bufferedLine, 0, maxLines)
	for len(batch) < maxLines {
		line, consumed, complete, oversized, rerr := readBoundedBufferLine(r, bufferScannerMaxBytes)
		if !complete {
			if rerr != nil && !errors.Is(rerr, io.EOF) && len(batch) == 0 {
				return nil, false, rerr
			}
			break
		}
		curOffset += consumed
		batch = append(batch, bufferedLine{raw: line, endOffset: curOffset, oversized: oversized})
		if rerr != nil {
			break
		}
	}
	return batch, len(batch) == 0, nil
}

func (s *BufferedStore) advanceOffsetBatch(nextOffset int64, processed int) {
	if processed <= 0 {
		return
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()

	s.offset = nextOffset
	s.saveOffsetLocked(s.offset)
	if cur := s.pending.Add(-int64(processed)); cur < 0 {
		s.pending.Store(0)
	}
	// Only compact when our cursor has truly caught up with the current on-disk EOF.
	if info, err := os.Stat(s.bufferPath); err == nil && info.Size() > 0 && s.offset >= info.Size() {
		s.compactLocked()
		s.pending.Store(0)
	}
}

func (s *BufferedStore) replayLoop(ctx context.Context) {
	ticker := time.NewTicker(s.replayInterval)
	defer ticker.Stop()

	runDrain := func() {
		defer func() {
			if r := recover(); r != nil {
				s.logger.ErrorContext(ctx, "panic recovered in TimeAccess buffer replay", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		if s.pending.Load() == 0 {
			return
		}
		if _, err := s.DrainOnce(ctx); err != nil && ctx.Err() == nil {
			s.logger.DebugContext(ctx, "buffered booking replay deferred; SQL still unreachable", "pending", s.pending.Load(), "err", err)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wakeCh:
			runDrain()
		case <-ticker.C:
			runDrain()
		}
	}
}

func (s *BufferedStore) triggerReplay() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *BufferedStore) appendBuffer(b ParsedBooking) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return fmt.Errorf("marshal buffered booking: %w", err)
	}
	raw = append(raw, '\n')

	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if s.appendFile == nil {
		//nolint:gosec // G302: fsutil.FilePerm (0640) allows group-readable operational inspection by sekictl
		f, err := os.OpenFile(s.bufferPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, fsutil.FilePerm)
		if err != nil {
			return fmt.Errorf("open booking buffer %q: %w", s.bufferPath, err)
		}
		s.appendFile = f
	}
	if _, err := s.appendFile.Write(raw); err != nil {
		_ = s.appendFile.Close()
		s.appendFile = nil
		return fmt.Errorf("write booking buffer: %w", err)
	}
	if err := s.appendFile.Sync(); err != nil {
		_ = s.appendFile.Close()
		s.appendFile = nil
		return fmt.Errorf("sync booking buffer: %w", err)
	}
	s.pending.Add(1)
	return nil
}

func (s *BufferedStore) compactLocked() {
	if s.appendFile != nil {
		_ = s.appendFile.Close()
		s.appendFile = nil
	}
	if err := os.Truncate(s.bufferPath, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		s.logger.Warn("failed compacting booking buffer", "path", s.bufferPath, "err", err)
		return
	}
	s.offset = 0
	s.saveOffsetLocked(0)
}

func (s *BufferedStore) loadOffset() int64 {
	return loadOffsetFromFile(s.offsetPath)
}

func loadOffsetFromFile(offsetPath string) int64 {
	//nolint:gosec // G304: offsetPath is derived from the configured local booking buffer path
	raw, err := os.ReadFile(offsetPath)
	if err != nil {
		return 0
	}
	off, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || off < 0 {
		return 0
	}
	return off
}

func (s *BufferedStore) saveOffsetLocked(off int64) {
	if err := fsutil.AtomicWriteFile(s.offsetPath, []byte(strconv.FormatInt(off, 10)+"\n"), fsutil.FilePerm); err != nil {
		s.logger.Warn("failed persisting booking buffer offset", "path", s.offsetPath, "err", err)
	}
}

func (s *BufferedStore) countPendingLocked() int64 {
	return countPendingFromFile(s.bufferPath, s.offset)
}

func countPendingFromFile(bufferPath string, offset int64) int64 {
	//nolint:gosec // G304: bufferPath is the configured local booking buffer path
	f, err := os.Open(bufferPath)
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || offset >= info.Size() {
		return 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return 0
	}
	// Reuse readBoundedBufferLine (same bounded reader as replay) so an oversized
	// corrupted line (>64 KiB) never terminates scanning early and strands valid
	// bookings behind it on restart. Count oversized lines as pending work so the
	// replay worker wakes up, skips/logs them, and advances the offset cursor.
	var count int64
	r := bufio.NewReaderSize(f, bufferScannerMaxBytes)
	for {
		line, _, complete, oversized, rerr := readBoundedBufferLine(r, bufferScannerMaxBytes)
		if complete && (oversized || len(bytes.TrimSpace(line)) > 0) {
			count++
		}
		if !complete || rerr != nil {
			break
		}
	}
	return count
}

// ReadBufferStats inspects a booking spool file on disk without constructing
// a BufferedStore or creating any directories.
func ReadBufferStats(bufferPath string) BufferStats {
	off := loadOffsetFromFile(bufferPath + ".offset")
	return BufferStats{
		BufferFile:   bufferPath,
		PendingCount: countPendingFromFile(bufferPath, off),
	}
}

func (s *BufferedStore) recordError(err error) {
	if err == nil {
		return
	}
	s.errMu.Lock()
	s.lastError = err.Error()
	s.errMu.Unlock()
}
