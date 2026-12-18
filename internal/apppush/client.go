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
)

const (
	pushChannelCapacity = 512
	dialTimeout         = 5 * time.Second
	ackPrefix           = "<ACK>"
	spoolTimestampFmt   = "2006-01-02 15:04:05"
)

type queuedBooking struct {
	record    string
	endOffset int64 // byte offset in spool file after this line (0 if no spool)
}

// Client filters, spools, and pushes live TermProto booking records to LegacyBridge over TCP :3005.
type Client struct {
	cfg            config.AppPushConfig
	spoolPath      string
	offsetPath     string
	spoolFile      *os.File
	spoolBuf       []byte
	blacklist      map[string]struct{}
	reconnectDelay time.Duration
	respTimeout    time.Duration
	logger         *slog.Logger

	spoolMu sync.Mutex
	ch      chan queuedBooking
	wg      sync.WaitGroup
	cancel  context.CancelFunc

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
		if err := os.MkdirAll(filepath.Dir(spoolPath), 0o750); err != nil {
			return nil, fmt.Errorf("create spool dir: %w", err)
		}
		var err error
		spoolFile, err = os.OpenFile(spoolPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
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
		blacklist:      bl,
		reconnectDelay: rd,
		respTimeout:    rt,
		logger:         logger.With("component", "apppush"),
		ch:             make(chan queuedBooking, pushChannelCapacity),
	}, nil
}

// Start launches the background TCP push loop if Enabled is true, replaying any
// un-ACKed lines left in the spool file from before a restart.
func (c *Client) Start(ctx context.Context) {
	if !c.cfg.Enabled {
		return
	}
	c.replayPendingSpool()
	runCtx, cancel := context.WithCancel(ctx)
	c.cancel = cancel
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		c.pushLoop(runCtx)
	}()
}

// Stop stops the push loop, waits for exit, and closes the persistent spool file.
func (c *Client) Stop() {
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
	endOff, err := c.appendSpool(ev)
	if err != nil {
		return fmt.Errorf("spool booking: %w", err)
	}
	c.spooledTotal.Add(1)
	if !c.cfg.Enabled {
		return nil
	}
	item := queuedBooking{record: ev.Record, endOffset: endOff}
	select {
	case c.ch <- item:
	case <-ctx.Done():
		return ctx.Err()
	default:
		c.logger.Warn("apppush channel full; booking safely persisted in spool file", "tid", ev.TerminalID, "seq", ev.Seq)
	}
	return nil
}

func (c *Client) appendSpool(ev TermProto.BookingEvent) (int64, error) {
	if c.spoolPath == "" {
		return 0, nil
	}
	c.spoolMu.Lock()
	defer c.spoolMu.Unlock()
	if c.spoolFile == nil {
		return 0, errors.New("spool file closed")
	}
	c.spoolBuf = c.spoolBuf[:0]
	c.spoolBuf = ev.ReceivedAt.AppendFormat(c.spoolBuf, spoolTimestampFmt)
	c.spoolBuf = append(c.spoolBuf, '\t')
	c.spoolBuf = append(c.spoolBuf, ev.Record...)
	c.spoolBuf = append(c.spoolBuf, '\n')
	if _, err := c.spoolFile.Write(c.spoolBuf); err != nil {
		return 0, err
	}
	if err := c.spoolFile.Sync(); err != nil {
		return 0, err
	}
	off, err := c.spoolFile.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, nil
	}
	return off, nil
}

func (c *Client) replayPendingSpool() {
	if c.spoolPath == "" {
		return
	}
	var startOff int64
	if raw, err := os.ReadFile(c.offsetPath); err == nil {
		if v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && v > 0 {
			startOff = v
		}
	}
	f, err := os.Open(c.spoolPath)
	if err != nil {
		return
	}
	defer f.Close()
	if startOff > 0 {
		if _, err := f.Seek(startOff, io.SeekStart); err != nil {
			return
		}
	}
	r := bufio.NewReader(f)
	pos := startOff
	replayed := 0
	for {
		line, err := r.ReadString('\n')
		if len(line) > 0 {
			pos += int64(len(line))
			trimmed := strings.TrimRight(line, "\r\n")
			if _, rec, ok := strings.Cut(trimmed, "\t"); ok && rec != "" {
				select {
				case c.ch <- queuedBooking{record: rec, endOffset: pos}:
					replayed++
				default:
					c.logger.Warn("apppush replay capped by channel capacity", "replayed", replayed)
					return
				}
			}
		}
		if err != nil {
			break
		}
	}
	if replayed > 0 {
		c.logger.Info("replayed un-ACKed bookings from spool", "count", replayed)
	}
}

func (c *Client) saveOffset(off int64) {
	if c.offsetPath == "" || off <= 0 {
		return
	}
	_ = os.WriteFile(c.offsetPath, []byte(strconv.FormatInt(off, 10)+"\n"), 0o640)
}

func (c *Client) pushLoop(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			c.logger.Error("panic recovered in apppush pushLoop", "panic", r, "stack", string(debug.Stack()))
		}
	}()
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
		case item := <-c.ch:
			for {
				if ctx.Err() != nil {
					return
				}
				if conn == nil {
					var err error
					conn, err = (&net.Dialer{Timeout: dialTimeout}).DialContext(ctx, "tcp", c.cfg.TargetAddr)
					if err != nil {
						c.pushErrorTotal.Add(1)
						c.logger.Warn("dial LegacyBridge failed, retrying", "target", c.cfg.TargetAddr, "err", err)
						if !sleepCtx(ctx, c.reconnectDelay) {
							return
						}
						continue
					}
					reader = bufio.NewReader(conn)
					c.logger.Info("connected to LegacyBridge booking receiver", "target", c.cfg.TargetAddr)
				}

				if err := c.sendOne(conn, reader, item.record); err != nil {
					c.pushErrorTotal.Add(1)
					c.logger.Warn("push booking failed; reconnecting", "err", err)
					_ = conn.Close()
					conn = nil
					reader = nil
					if !sleepCtx(ctx, c.reconnectDelay) {
						return
					}
					continue
				}
				c.pushedTotal.Add(1)
				c.saveOffset(item.endOffset)
				break
			}
		}
	}
}

func (c *Client) sendOne(conn net.Conn, reader *bufio.Reader, record string) error {
	_ = conn.SetWriteDeadline(time.Now().Add(c.respTimeout))
	if _, err := conn.Write([]byte(record + c.cfg.LineSeparator)); err != nil {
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
