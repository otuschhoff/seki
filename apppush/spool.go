package apppush

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/internal/fsutil"
)

// appendSpool durably appends "<YYYY-MM-DD HH:MM:SS>\t<record>\n" to spoolFile
// and fsyncs before returning, ensuring crash-safe at-least-once delivery prior
// to sending DataEightAck back to the physical terminal.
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

// loadOffset reads the last ACKed byte offset from <spool>.offset, returning 0 if missing or invalid.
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

// saveOffset atomically persists the current byte offset cursor to <spool>.offset.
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
		c.closeConnGracefully(conn)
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
			c.logger.ErrorContext(ctx, "panic recovered in apppush drainSpool", "panic", r, "stack", string(debug.Stack()))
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
		rotated := pErr == nil && fErr == nil && pathStat != nil && fdStat != nil && !os.SameFile(pathStat, fdStat)
		truncated := pErr == nil && pathStat != nil && pathStat.Size() < offset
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
