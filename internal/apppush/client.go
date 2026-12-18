// Package apppush implements the outbound TCP (:3005) live booking push client
// to TimeAccess LegacyBridge, with blacklist filtering, crash-safe local spooling,
// and <ACK> acknowledgement handling.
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

	"github.com/otuschhoff/seki/internal/TermProto"
	"github.com/otuschhoff/seki/internal/config"
)

const (
	pushChannelCapacity = 512
	dialTimeout         = 5 * time.Second
	ackPrefix           = "<ACK>"
)

// Client filters, spools, and pushes live TermProto booking records to LegacyBridge over TCP :3005.
type Client struct {
	cfg            config.AppPushConfig
	spoolPath      string
	spoolFile      *os.File
	blacklist      map[string]struct{}
	reconnectDelay time.Duration
	respTimeout    time.Duration
	logger         *slog.Logger

	spoolMu sync.Mutex
	ch      chan TermProto.BookingEvent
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
	var spoolFile *os.File
	if cfg.SpoolFile != "" {
		if filepath.IsAbs(cfg.SpoolFile) {
			spoolPath = cfg.SpoolFile
		} else {
			spoolPath = filepath.Join(dataDir, cfg.SpoolFile)
		}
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
		spoolFile:      spoolFile,
		blacklist:      bl,
		reconnectDelay: rd,
		respTimeout:    rt,
		logger:         logger.With("component", "apppush"),
		ch:             make(chan TermProto.BookingEvent, pushChannelCapacity),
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
	if err := c.appendSpool(ev); err != nil {
		return fmt.Errorf("spool booking: %w", err)
	}
	c.spooledTotal.Add(1)
	if !c.cfg.Enabled {
		return nil
	}
	select {
	case c.ch <- ev:
	case <-ctx.Done():
		return ctx.Err()
	default:
		c.logger.Warn("apppush channel full; booking safely persisted in spool file", "tid", ev.TerminalID, "seq", ev.Seq)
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
	line := fmt.Sprintf("%s\t%s\n", ev.ReceivedAt.Format("2006-01-02 15:04:05"), ev.Record)
	if _, err := c.spoolFile.WriteString(line); err != nil {
		return err
	}
	return c.spoolFile.Sync()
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
		case ev := <-c.ch:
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

				if err := c.sendOne(conn, reader, ev.Record); err != nil {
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
