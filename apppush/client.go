// Package apppush implements the outbound TCP (:3005) live booking push client
// to Legacy Bridge over the TCP :3005 booking stream protocol,
// with index-3 TermProto blacklist filtering, crash-safe local spooling, UTF-16BE
// framing, "<-c <Client> -s <Stream>>" connect handshake, 16-byte "<ACK>\r\n\0"
// acknowledgement handling, and "<-e>" disconnect framing.
package apppush

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/internal/fsutil"
	"github.com/otuschhoff/seki/termproto"
)

const (
	pushChannelCapacity = 512
	dialTimeout         = 5 * time.Second
	closeFrameTimeout   = 500 * time.Millisecond
	ackPrefix           = "<ACK>"
	disconnectFrame     = "<-e>" // standard TCP :3005 session-end frame
	maxACKBytes         = 1024
	maxLeadingNULs      = 4
	maxSpoolLineBytes   = 16 * 1024 // 16 KiB safety cap per spool line (TermProto records are <= 512 B)
	spoolReadBufSize    = 4096
	initWireBufCap      = 256
	utf16NULPairLen     = 2
	spoolTimestampFmt   = "2006-01-02 15:04:05"
	offsetFlushBatch    = 32
	panicRestartBackoff = time.Second
)

// AuditHook receives TCP :3005 LegacyBridge booking-push interactions
// (handshake, pushed booking records, ACKs, and transport errors).
type AuditHook func(dir, peer, command, status string, dur time.Duration, payload string, opErr error)

// Client filters, spools, and pushes live TermProto booking records to LegacyBridge over TCP :3005.
// When SpoolFile is configured, the spool file + atomic <spool>.offset cursor is the single
// source of truth, eliminating queue drift and supporting unbounded outage backlogs.
type Client struct {
	cfg            config.AppPushConfig
	utf16be        bool
	lineSep        string
	connectFrame   string // "<-c <ClientName> -s <StreamName>>" when ClientName & StreamName are set
	spoolPath      string
	offsetPath     string
	spoolFile      *os.File
	spoolBuf       []byte // guarded by spoolMu
	pushBuf        []byte // owned exclusively by the push loop goroutine
	replyBuf       []byte // reusable scratch buffer for UTF-16BE ACK reads (owned by push loop goroutine)
	blacklist      map[string]struct{}
	reconnectDelay time.Duration
	respTimeout    time.Duration
	logger         *slog.Logger
	auditHook      atomic.Pointer[AuditHook]

	spoolMu     sync.Mutex
	lifecycleMu sync.Mutex
	started     bool
	stopped     bool
	notifyCh    chan struct{} // signals spool tailer when spoolPath != ""
	memCh       chan string   // fallback in-memory queue when spoolPath == ""
	wg          sync.WaitGroup
	cancel      context.CancelFunc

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
	spoolPath, offsetPath, spoolFile, err := openSpoolFile(cfg.SpoolFile, dataDir)
	if err != nil {
		return nil, err
	}
	lineSep := cfg.LineSeparator
	if lineSep == "" {
		lineSep = "\r\n"
	}
	connectFrame := ""
	if cn, sn := strings.TrimSpace(cfg.ClientName), strings.TrimSpace(cfg.StreamName); cn != "" && sn != "" {
		connectFrame = fmt.Sprintf("<-c %s -s %s>", cn, sn)
	}
	return &Client{
		cfg:            cfg,
		utf16be:        !strings.EqualFold(strings.TrimSpace(cfg.WireEncoding), config.WireEncodingASCII),
		lineSep:        lineSep,
		connectFrame:   connectFrame,
		spoolPath:      spoolPath,
		offsetPath:     offsetPath,
		spoolFile:      spoolFile,
		spoolBuf:       make([]byte, 0, initWireBufCap),
		pushBuf:        make([]byte, 0, initWireBufCap),
		replyBuf:       make([]byte, 0, initWireBufCap),
		blacklist:      bl,
		reconnectDelay: rd,
		respTimeout:    rt,
		logger:         logger.With("component", "apppush"),
		notifyCh:       make(chan struct{}, 1),
		memCh:          make(chan string, pushChannelCapacity),
	}, nil
}

// Start launches the background TCP push loop if Enabled is true.
// Calling Start multiple times or after Stop is a safe no-op.
func (c *Client) Start(ctx context.Context) {
	if !c.cfg.Enabled {
		return
	}
	c.lifecycleMu.Lock()
	if c.started || c.stopped {
		c.lifecycleMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	c.started = true
	c.wg.Go(func() {
		if c.spoolPath != "" {
			c.spoolPushLoop(runCtx)
		} else {
			c.memPushLoop(runCtx)
		}
	})
	c.lifecycleMu.Unlock()
}

// Stop stops the push loop, waits for exit, and closes the persistent spool file.
// Calling Stop multiple times is safe and idempotent.
func (c *Client) Stop() {
	c.lifecycleMu.Lock()
	if c.stopped {
		c.lifecycleMu.Unlock()
		return
	}
	c.stopped = true
	cancel := c.cancel
	c.cancel = nil
	c.lifecycleMu.Unlock()

	if cancel != nil {
		cancel()
	}
	c.wg.Wait()
	c.spoolMu.Lock()
	if c.spoolFile != nil {
		_ = c.spoolFile.Close()
		c.spoolFile = nil
	}
	c.spoolMu.Unlock()
}

// Metrics returns counters for monitoring / InfluxDB export.
func (c *Client) Metrics() (uint64, uint64, uint64, uint64) {
	return c.spooledTotal.Load(), c.pushedTotal.Load(), c.filteredTotal.Load(), c.pushErrorTotal.Load()
}

func openSpoolFile(spoolCfg, dataDir string) (string, string, *os.File, error) {
	if spoolCfg == "" {
		return "", "", nil, nil
	}
	spoolPath := spoolCfg
	if !filepath.IsAbs(spoolCfg) {
		spoolPath = filepath.Join(dataDir, spoolCfg)
	}
	if err := os.MkdirAll(filepath.Dir(spoolPath), fsutil.DirPerm); err != nil {
		return "", "", nil, fmt.Errorf("create spool dir: %w", err)
	}
	//nolint:gosec // G302: fsutil.FilePerm (0640) allows group-readable operational inspection by sekictl
	f, err := os.OpenFile(spoolPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, fsutil.FilePerm)
	if err != nil {
		return "", "", nil, fmt.Errorf("open spool file %q: %w", spoolPath, err)
	}
	return spoolPath, spoolPath + ".offset", f, nil
}

// IsBlacklisted reports whether record should be excluded from the booking spool
// and LegacyBridge TCP :3005 stream, per the TCP :3005 booking stream format:
// inbound TermProto DataEight records always carry a 2-byte terminal address ([0..1]),
// a 1-byte status/separator character ([2], e.g. '0' in "AN0A01..." / "@@0SV1..." or ' '),
// and the 1-byte TermProto record-type identifier at index 3 (record.substring(3, 4)).
// Terminal clock-sync requests ("<addr>0U8") are also excluded.
func (c *Client) IsBlacklisted(record string) bool {
	const recordTypeIdx = 3
	if len(record) < recordTypeIdx {
		return false
	}
	if len(record) >= 5 && strings.TrimSpace(record[recordTypeIdx:]) == termproto.TimeRequestSuffix {
		return true
	}
	idx := recordTypeIdx
	if len(record) == recordTypeIdx {
		idx = recordTypeIdx - 1
	}
	_, blocked := c.blacklist[record[idx:idx+1]]
	return blocked
}

// HandleBooking implements termproto.BookingSink. It durably appends the booking
// to the local spool file BEFORE returning nil so the TermProto engine only sends
// DataEightAck after the swipe is safely persisted.
func (c *Client) HandleBooking(ctx context.Context, ev termproto.BookingEvent) error {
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
		return fmt.Errorf("enqueue booking canceled: %w", ctx.Err())
	default:
		c.pushErrorTotal.Add(1)
		c.logger.WarnContext(ctx, "apppush memory queue full; dropping booking (configure spool_file for durability)", "tid", ev.TerminalID, "seq", ev.Seq)
	}
	return nil
}

func (c *Client) memPushLoop(ctx context.Context) {
	var conn net.Conn
	var reader *bufio.Reader
	defer func() {
		c.closeConnGracefully(conn)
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

func (c *Client) safeDeliver(ctx context.Context, conn net.Conn, reader *bufio.Reader, record string) (net.Conn, *bufio.Reader, bool) {
	outConn, outReader, keepGoing := conn, reader, true
	func() {
		defer func() {
			if r := recover(); r != nil {
				c.logger.ErrorContext(ctx, "panic recovered in apppush memPushLoop", "panic", r, "stack", string(debug.Stack()))
				keepGoing = sleepCtx(ctx, panicRestartBackoff)
			}
		}()
		outConn, outReader, keepGoing = c.deliverWithRetry(ctx, conn, reader, record)
	}()
	return outConn, outReader, keepGoing
}

// SetAuditHook installs or clears the callback invoked for every TCP :3005
// handshake and booking push attempt.
func (c *Client) SetAuditHook(fn AuditHook) {
	if c == nil {
		return
	}
	if fn == nil {
		c.auditHook.Store(nil)
		return
	}
	c.auditHook.Store(&fn)
}

func (c *Client) emitAudit(dir, command, status string, dur time.Duration, payload string, opErr error) {
	if ptr := c.auditHook.Load(); ptr != nil && *ptr != nil {
		(*ptr)(dir, c.cfg.TargetAddr, command, status, dur, payload, opErr)
	}
}

func (c *Client) dialAndHandshake(ctx context.Context) (net.Conn, *bufio.Reader, error) {
	started := time.Now()
	conn, err := (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", c.cfg.TargetAddr)
	if err != nil {
		c.emitAudit("tx", "connect", "ERR", time.Since(started), "", err)
		return nil, nil, fmt.Errorf("dial LegacyBridge %s: %w", c.cfg.TargetAddr, err)
	}
	reader := bufio.NewReader(conn)
	if c.connectFrame != "" {
		c.emitAudit("tx", "handshake", "SENT", 0, c.connectFrame, nil)
		if err := c.sendOne(ctx, conn, reader, c.connectFrame); err != nil {
			c.emitAudit("rx", "handshake", "ERR", time.Since(started), "", err)
			_ = conn.Close()
			return nil, nil, fmt.Errorf("connect handshake with %s: %w", c.cfg.TargetAddr, err)
		}
		c.emitAudit("rx", "handshake", "ACK", time.Since(started), ackPrefix, nil)
	}
	c.logger.InfoContext(ctx, "connected to LegacyBridge booking receiver", "target", c.cfg.TargetAddr)
	return conn, reader, nil
}

func (c *Client) deliverWithRetry(ctx context.Context, conn net.Conn, reader *bufio.Reader, record string) (net.Conn, *bufio.Reader, bool) {
	for ctx.Err() == nil {
		if conn == nil {
			var err error
			conn, reader, err = c.dialAndHandshake(ctx)
			if err != nil {
				c.pushErrorTotal.Add(1)
				c.logger.WarnContext(ctx, "LegacyBridge connect failed; retrying", "target", c.cfg.TargetAddr, "err", err)
				if !sleepCtx(ctx, c.reconnectDelay) {
					return nil, nil, false
				}
				continue
			}
		}

		c.emitAudit("tx", "push_booking", "SENT", 0, record, nil)
		started := time.Now()
		if err := c.sendOne(ctx, conn, reader, record); err != nil {
			c.emitAudit("rx", "push_booking", "ERR", time.Since(started), "", err)
			c.pushErrorTotal.Add(1)
			c.logger.WarnContext(ctx, "push booking failed; reconnecting", "err", err)
			_ = conn.Close()
			conn = nil
			reader = nil
			if !sleepCtx(ctx, c.reconnectDelay) {
				return nil, nil, false
			}
			continue
		}
		c.emitAudit("rx", "push_booking", "ACK", time.Since(started), ackPrefix, nil)
		c.pushedTotal.Add(1)
		return conn, reader, true
	}
	return conn, reader, false
}

func (c *Client) encodeFrame(payload string) []byte {
	c.pushBuf = c.pushBuf[:0]
	if c.utf16be {
		c.pushBuf = charset.AppendUTF16BE(c.pushBuf, payload)
		c.pushBuf = charset.AppendUTF16BE(c.pushBuf, c.lineSep)
		return c.pushBuf
	}
	c.pushBuf = append(c.pushBuf, payload...)
	c.pushBuf = append(c.pushBuf, c.lineSep...)
	return c.pushBuf
}

// closeConnGracefully sends the legacy protocol's "<-e>" session-end frame before closing
// the TCP socket so LegacyBridge legacy TCP booking client exits cleanly without logging a socket error.
func (c *Client) closeConnGracefully(conn net.Conn) {
	if conn == nil {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(closeFrameTimeout))
	_, _ = conn.Write(c.encodeFrame(disconnectFrame))
	_ = conn.Close()
}

func (c *Client) sendOne(ctx context.Context, conn net.Conn, reader *bufio.Reader, record string) error {
	stopCancel := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	defer stopCancel()

	frame := c.encodeFrame(record)
	_ = conn.SetWriteDeadline(time.Now().Add(c.respTimeout))
	if _, err := conn.Write(frame); err != nil {
		return fmt.Errorf("write booking: %w", err)
	}
	if !c.cfg.RequireACK {
		return nil
	}
	_ = conn.SetReadDeadline(time.Now().Add(c.respTimeout))
	reply, err := c.readReplyLine(reader)
	if err != nil {
		return fmt.Errorf("read ACK: %w", err)
	}
	reply = strings.TrimSpace(reply)
	if !strings.HasPrefix(reply, ackPrefix) {
		return fmt.Errorf("unexpected LegacyBridge reply %q (want %s)", reply, ackPrefix)
	}
	return nil
}

// readReplyLine reads one line from LegacyBridge bounded by maxACKBytes in both
// ASCII and UTF-16BE modes so a misbehaving peer cannot trigger unbounded reads.
// In UTF-16BE mode it handles LegacyBridge's 16-byte bridgeACK ("<ACK>\r\n\0" =
// 00 3C ... 00 0A 00 00) as well as NUL-free "<ACK>\r\n" replies without leaving
// trailing NUL bytes in the stream.
func (c *Client) readReplyLine(reader *bufio.Reader) (string, error) {
	if !c.utf16be {
		return readBoundedASCIILine(reader, maxACKBytes, &c.replyBuf)
	}
	line, err := charset.ReadUTF16BELine(reader, maxACKBytes, maxLeadingNULs, &c.replyBuf)
	if err != nil {
		return "", fmt.Errorf("read UTF-16BE reply line: %w", err)
	}
	// Consume an immediately-buffered trailing UTF-16BE NUL (LegacyBridge's 16-byte bridgeACK).
	if reader.Buffered() >= utf16NULPairLen {
		if peek, err := reader.Peek(utf16NULPairLen); err == nil && peek[0] == 0x00 && peek[1] == 0x00 {
			_, _ = reader.Discard(utf16NULPairLen)
		}
	}
	return line, nil
}

func readBoundedASCIILine(r *bufio.Reader, maxBytes int, scratch *[]byte) (string, error) {
	var buf []byte
	if scratch != nil {
		buf = (*scratch)[:0]
	}
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > maxBytes {
			return "", fmt.Errorf("ASCII reply line exceeds %d byte limit", maxBytes)
		}
		buf = append(buf, frag...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if scratch != nil {
			*scratch = buf
		}
		if err != nil {
			return "", fmt.Errorf("read ASCII reply line: %w", err)
		}
		return string(buf), nil
	}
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
