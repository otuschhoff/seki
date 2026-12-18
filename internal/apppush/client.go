// Package apppush implements the outbound TCP (:3005) live booking push client
// to TimeAccess LegacyBridge, with blacklist filtering, crash-safe local spooling,
// and <ACK> acknowledgement handling.
package apppush

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/internal/TermProto"
	"github.com/otuschhoff/seki/internal/config"
	"github.com/otuschhoff/seki/internal/fsutil"
)

const (
	pushChannelCapacity = 512
	dialTimeout         = 5 * time.Second
	ackPrefix           = "<ACK>"
	spoolTimestampFmt   = "2006-01-02 15:04:05"
	offsetFlushBatch    = 32
	panicRestartBackoff = time.Second
)

// Client filters, spools, and pushes live TermProto booking records to LegacyBridge over TCP :3005.
// When SpoolFile is configured, the spool file + atomic <spool>.offset cursor is the single
// source of truth, eliminating queue drift and supporting unbounded outage backlogs.
type Client struct {
	cfg            config.AppPushConfig
	spoolPath      string
	offsetPath     string
	spoolFile      *os.File
	spoolBuf       []byte // guarded by spoolMu
	pushBuf        []byte // owned exclusively by the push loop goroutine
	blacklist      map[string]struct{}
	reconnectDelay time.Duration
	respTimeout    time.Duration
	logger         *slog.Logger

	spoolMu  sync.Mutex
	notifyCh chan struct{} // signals spool tailer when spoolPath != ""
	memCh    chan string   // fallback in-memory queue when spoolPath == ""
	wg       sync.WaitGroup
	cancel   context.CancelFunc
	stopped  atomic.Bool

	spooledTotal   atomic.Uint64
	pushedTotal    atomic.Uint64
	filteredTotal  atomic.Uint64
	pushErrorTotal atomic.Uint64
}

// NewClient constructs an apppush.Client and opens the persistent spool file if configured.
func NewClient(cfg config.AppPushConfig, dataDir string, logger *slog.Logger) (*Client, error) {
	if logger == nil {
		logger = slog.Default()
	}
	rd := cfg.ReconnectDelay.Std()
	if rd <= 0 {
		return nil, errors.New("apppush: reconnect_delay must be > 0")
	}
	rt := cfg.ResponseTimeout.Std()
	if rt <= 0 {
		return nil, errors.New("apppush: response_timeout must be > 0")
	}
	bl := make(map[string]struct{}, len(cfg.Blacklist))
	for _, b := range cfg.Blacklist {
		if b != "" {
			bl[b] = struct{}{}
		}
	}
	spoolPath := ""
	offsetPath := ""
	var spoolFile *os.File
	if cfg.SpoolFile != "" {
		if filepath.IsAbs(cfg.SpoolFile) {
			spoolPath = cfg.SpoolFile
		} else {
			spoolPath = filepath.Join(dataDir, cfg.SpoolFile)
		}
		offsetPath = spoolPath + ".offset"
		if err := os.MkdirAll(filepath.Dir(spoolPath), fsutil.DirPerm); err != nil {
			return nil, fmt.Errorf("create spool dir: %w", err)
		}
		var err error
		spoolFile, err = os.OpenFile(spoolPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, fsutil.FilePerm)
		if err != nil {
			return nil, fmt.Errorf("open spool file %q: %w", spoolPath, err)
		}
	}
	return &Client{
		cfg:            cfg,
		spoolPath:      spoolPath,
		offsetPath:     offsetPath,
		spoolFile:      spoolFile,
		spoolBuf:       make([]byte, 0, 256),
		pushBuf:        make([]byte, 0, 256),
		blacklist:      bl,
		reconnectDelay: rd,
		respTimeout:    rt,
		logger:         logger.With("component", "apppush"),
		notifyCh:       make(chan struct{}, 1),
		memCh:          make(chan string, pushChannelCapacity),
	}, nil
}

// Start launches the background TCP push loop if Enabled is true.
func (c *Client) Start(ctx context.Context) {
	if !c.cfg.Enabled {
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		if c.spoolPath != "" {
			c.spoolPushLoop(runCtx)
		} else {
			c.memPushLoop(runCtx)
		}
	}()
}

// Stop stops the push loop, waits for exit, and closes the persistent spool file.
// Calling Stop multiple times is safe and idempotent.
func (c *Client) Stop() {
	if !c.stopped.CompareAndSwap(false, true) {
		return
	}
	if c.cancel != nil {
		c.cancel()
	}
	c.wg.Wait()
	c.spoolMu.Lock()
	if c.spoolFile != nil {
		_ = c.spoolFile.Close()
		c.spoolFile = nil
	}
	c.spoolMu.Unlock()
}

// Metrics returns counters for Prometheus /metrics.
func (c *Client) Metrics() (spooled, pushed, filtered, pushErrors uint64) {
	return c.spooledTotal.Load(), c.pushedTotal.Load(), c.filteredTotal.Load(), c.pushErrorTotal.Load()
}

// IsBlacklisted returns true if record's TermProto record-type character (index 3
// after the 2-byte terminal address + space, or index 2 if no space) is blacklisted.
func (c *Client) IsBlacklisted(record string) bool {
	if len(record) < 3 {
		return false
	}
	idx := 2
	if record[2] == ' ' && len(record) >= 4 {
		idx = 3
	}
	_, blocked := c.blacklist[record[idx:idx+1]]
	return blocked
}

// HandleBooking implements TermProto.BookingSink. It durably appends the booking
// to the local spool file BEFORE returning nil so the TermProto engine only sends
// DataEightAck after the swipe is safely persisted.
func (c *Client) HandleBooking(ctx context.Context, ev TermProto.BookingEvent) error {
	if c.IsBlacklisted(ev.Record) {
		c.filteredTotal.Add(1)
		return nil
	}
	if err := c.appendSpool(ev); err != nil {
		return fmt.Errorf("spool booking: %w", err)
	}
	c.spooledTotal.Add(1)
	if !c.cfg.Enabled {
		return nil
	}
	if c.spoolPath != "" {
		select {
		case c.notifyCh <- struct{}{}:
		default:
		}
		return nil
	}
	select {
	case c.memCh <- ev.Record:
	case <-ctx.Done():
		return ctx.Err()
	default:
		c.logger.Warn("apppush memory queue full; dropping booking (configure spool_file for durability)", "tid", ev.TerminalID, "seq", ev.Seq)
	}
	return nil
}

func (c *Client) appendSpool(ev TermProto.BookingEvent) error {
	if c.spoolPath == "" {
		return nil
	}
	c.spoolMu.Lock()
	defer c.spoolMu.Unlock()
	if c.spoolFile == nil {
		return errors.New("spool file closed")
	}
	c.spoolBuf = c.spoolBuf[:0]
	c.spoolBuf = ev.ReceivedAt.AppendFormat(c.spoolBuf, spoolTimestampFmt)
	c.spoolBuf = append(c.spoolBuf, '\t')
	c.spoolBuf = append(c.spoolBuf, ev.Record...)
	c.spoolBuf = append(c.spoolBuf, '\n')
	if _, err := c.spoolFile.Write(c.spoolBuf); err != nil {
		return err
	}
	return c.spoolFile.Sync()
}

func (c *Client) loadOffset() int64 {
	raw, err := os.ReadFile(c.offsetPath)
	if err != nil {
		return 0
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

func (c *Client) saveOffset(off int64) {
	if c.offsetPath == "" || off < 0 {
		return
	}
	data := []byte(strconv.FormatInt(off, 10) + "\n")
	if err := fsutil.AtomicWriteFile(c.offsetPath, data, fsutil.FilePerm); err != nil {
		c.logger.Warn("failed persisting spool offset", "err", err)
	}
}

type spoolTailer struct {
	f *os.File
	r *bufio.Reader
}

func (t *spoolTailer) close() {
	if t.f != nil {
		_ = t.f.Close()
		t.f = nil
	}
}

// spoolPushLoop tails spoolPath sequentially from the persisted byte offset,
// serving both startup replay and live bookings from a single source of truth.
func (c *Client) spoolPushLoop(ctx context.Context) {
	var conn net.Conn
	var reader *bufio.Reader
	tail := &spoolTailer{r: bufio.NewReader(nil)}
	defer func() {
		tail.close()
		if conn != nil {
			_ = conn.Close()
		}
	}()

	offset := c.loadOffset()
	for {
		var ok bool
		offset, conn, reader, ok = c.safeDrainSpool(ctx, tail, offset, conn, reader)
		if !ok {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-c.notifyCh:
		}
	}
}

func (c *Client) safeDrainSpool(ctx context.Context, tail *spoolTailer, offset int64, conn net.Conn, reader *bufio.Reader) (nextOff int64, outConn net.Conn, outReader *bufio.Reader, keepGoing bool) {
	nextOff, outConn, outReader, keepGoing = offset, conn, reader, true
	defer func() {
		if r := recover(); r != nil {
			c.logger.Error("panic recovered in apppush drainSpool", "panic", r, "stack", string(debug.Stack()))
			keepGoing = sleepCtx(ctx, panicRestartBackoff)
		}
	}()
	return c.drainSpool(ctx, tail, offset, conn, reader)
}

func (c *Client) drainSpool(ctx context.Context, tail *spoolTailer, offset int64, conn net.Conn, reader *bufio.Reader) (int64, net.Conn, *bufio.Reader, bool) {
	// Detect external rotation or truncation before reading from the persistent handle.
	if tail.f != nil {
		pathStat, pErr := os.Stat(c.spoolPath)
		fdStat, fErr := tail.f.Stat()
		rotated := pErr == nil && fErr == nil && !os.SameFile(pathStat, fdStat)
		truncated := pErr == nil && pathStat.Size() < offset
		if pErr != nil || fErr != nil || rotated || truncated {
			tail.close()
			if rotated || truncated {
				offset = 0
				c.saveOffset(0)
			}
		}
	}
	if tail.f == nil {
		f, err := os.Open(c.spoolPath)
		if err != nil {
			return offset, conn, reader, true
		}
		if offset > 0 {
			if st, err := f.Stat(); err == nil && st.Size() < offset {
				offset = 0
			}
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				_ = f.Close()
				return offset, conn, reader, true
			}
		}
		tail.f = f
		tail.r.Reset(f)
	}

	pendingFlush := 0
	defer func() {
		if pendingFlush > 0 {
			c.saveOffset(offset)
		}
	}()

	for {
		line, err := tail.r.ReadString('\n')
		if len(line) > 0 && strings.HasSuffix(line, "\n") {
			nextOff := offset + int64(len(line))
			trimmed := strings.TrimRight(line, "\r\n")
			if _, rec, ok := strings.Cut(trimmed, "\t"); ok && rec != "" {
				conn, reader, ok = c.deliverWithRetry(ctx, conn, reader, rec)
				if !ok {
					return offset, conn, reader, false
				}
			}
			offset = nextOff
			pendingFlush++
			if pendingFlush >= offsetFlushBatch {
				c.saveOffset(offset)
				pendingFlush = 0
			}
		} else if len(line) > 0 {
			// Partial line without newline: rewind to last committed offset for next wakeup.
			if _, seekErr := tail.f.Seek(offset, io.SeekStart); seekErr == nil {
				tail.r.Reset(tail.f)
			} else {
				tail.close()
			}
		}
		if err != nil {
			return offset, conn, reader, true
		}
	}
}

func (c *Client) memPushLoop(ctx context.Context) {
	var conn net.Conn
	var reader *bufio.Reader
	defer func() {
		if conn != nil {
			_ = conn.Close()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case rec := <-c.memCh:
			var ok bool
			conn, reader, ok = c.safeDeliver(ctx, conn, reader, rec)
			if !ok {
				return
			}
		}
	}
}

func (c *Client) safeDeliver(ctx context.Context, conn net.Conn, reader *bufio.Reader, record string) (outConn net.Conn, outReader *bufio.Reader, keepGoing bool) {
	outConn, outReader, keepGoing = conn, reader, true
	defer func() {
		if r := recover(); r != nil {
			c.logger.Error("panic recovered in apppush memPushLoop", "panic", r, "stack", string(debug.Stack()))
			keepGoing = sleepCtx(ctx, panicRestartBackoff)
		}
	}()
	return c.deliverWithRetry(ctx, conn, reader, record)
}

func (c *Client) deliverWithRetry(ctx context.Context, conn net.Conn, reader *bufio.Reader, record string) (net.Conn, *bufio.Reader, bool) {
	for {
		if ctx.Err() != nil {
			return conn, reader, false
		}
		if conn == nil {
			var err error
			conn, err = (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", c.cfg.TargetAddr)
			if err != nil {
				c.pushErrorTotal.Add(1)
				c.logger.Warn("dial LegacyBridge failed, retrying", "target", c.cfg.TargetAddr, "err", err)
				if !sleepCtx(ctx, c.reconnectDelay) {
					return nil, nil, false
				}
				continue
			}
			reader = bufio.NewReader(conn)
			c.logger.Info("connected to LegacyBridge booking receiver", "target", c.cfg.TargetAddr)
		}

		if err := c.sendOne(ctx, conn, reader, record); err != nil {
			c.pushErrorTotal.Add(1)
			c.logger.Warn("push booking failed; reconnecting", "err", err)
			_ = conn.Close()
			conn = nil
			reader = nil
			if !sleepCtx(ctx, c.reconnectDelay) {
				return nil, nil, false
			}
			continue
		}
		c.pushedTotal.Add(1)
		return conn, reader, true
	}
}

func (c *Client) sendOne(ctx context.Context, conn net.Conn, reader *bufio.Reader, record string) error {
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	c.pushBuf = c.pushBuf[:0]
	c.pushBuf = append(c.pushBuf, record...)
	c.pushBuf = append(c.pushBuf, c.cfg.LineSeparator...)
	_ = conn.SetWriteDeadline(time.Now().Add(c.respTimeout))
	if _, err := conn.Write(c.pushBuf); err != nil {
		return fmt.Errorf("write booking: %w", err)
	}
	if !c.cfg.RequireACK {
		return nil
	}
	_ = conn.SetReadDeadline(time.Now().Add(c.respTimeout))
	reply, err := reader.ReadString('\n')
	if err != nil {
		return fmt.Errorf("read ACK: %w", err)
	}
	reply = strings.TrimSpace(reply)
	if !strings.HasPrefix(reply, ackPrefix) {
		return fmt.Errorf("unexpected LegacyBridge reply %q (want %s)", reply, ackPrefix)
	}
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
