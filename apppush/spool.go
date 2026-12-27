package apppush

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/internal/fsutil"
)

// appendSanitizedSpoolRecord appends s to dst while replacing CR, LF, and TAB
// control characters with spaces so no inbound payload can forge or corrupt
// the "\t"- and "\n"-delimited spool file format.
func appendSanitizedSpoolRecord(dst []byte, s string) []byte {
	for i := range len(s) {
		b := s[i]
		if b == '\r' || b == '\n' || b == '\t' {
			dst = append(dst, ' ')
		} else {
			dst = append(dst, b)
		}
	}
	return dst
}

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
	c.spoolBuf = appendSanitizedSpoolRecord(c.spoolBuf, ev.Record)
	c.spoolBuf = append(c.spoolBuf, '\n')
	if _, err := c.spoolFile.Write(c.spoolBuf); err != nil {
		return fmt.Errorf("write spool record: %w", err)
	}
	if err := c.spoolFile.Sync(); err != nil {
		return fmt.Errorf("sync spool file: %w", err)
	}
	return nil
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
func (c *Client) saveOffset(ctx context.Context, off int64) {
	if c.offsetPath == "" || off < 0 {
		return
	}
	data := []byte(strconv.FormatInt(off, 10) + "\n")
	if err := fsutil.AtomicWriteFile(c.offsetPath, data, fsutil.FilePerm); err != nil {
		c.logger.WarnContext(ctx, "failed persisting spool offset", "err", err)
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

// readBoundedSpoolLine reads one newline-terminated line from r while capping
// memory at maxSpoolLineBytes so a corrupted/unterminated spool file can never
// cause unbounded allocation. Returns (line, consumed, complete, oversized, err):
//   - complete == true && !oversized: full line including trailing '\n' (consumed bytes read).
//   - complete == true && oversized:  corrupt line exceeded maxSpoolLineBytes; consumed
//     reports total bytes discarded through '\n' so the caller can skip past it safely.
//   - complete == false:              partial trailing line at EOF (caller should rewind).
func readBoundedSpoolLine(r *bufio.Reader) (string, int64, bool, bool, error) {
	var buf bytes.Buffer
	var consumed int64
	oversized := false
	for {
		frag, err := r.ReadSlice('\n')
		consumed += int64(len(frag))
		if !oversized {
			if buf.Len()+len(frag) > maxSpoolLineBytes {
				oversized = true
				buf.Reset()
			} else {
				buf.Write(frag)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			// EOF or read error before '\n'.
			wrapped := fmt.Errorf("read spool line: %w", err)
			if len(frag) > 0 && frag[len(frag)-1] == '\n' {
				return buf.String(), consumed, true, oversized, wrapped
			}
			return "", consumed, false, oversized, wrapped
		}
		return buf.String(), consumed, true, oversized, nil
	}
}

// spoolPushLoop tails spoolPath sequentially from the persisted byte offset,
// serving both startup replay and live bookings from a single source of truth.
func (c *Client) spoolPushLoop(ctx context.Context) {
	var conn net.Conn
	var reader *bufio.Reader
	tail := &spoolTailer{r: bufio.NewReaderSize(nil, spoolReadBufSize)}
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

func (c *Client) safeDrainSpool(ctx context.Context, tail *spoolTailer, offset int64, conn net.Conn, reader *bufio.Reader) (int64, net.Conn, *bufio.Reader, bool) {
	nextOff, outConn, outReader, keepGoing := offset, conn, reader, true
	func() {
		defer func() {
			if r := recover(); r != nil {
				c.logger.ErrorContext(ctx, "panic recovered in apppush drainSpool", "panic", r, "stack", string(debug.Stack()))
				keepGoing = sleepCtx(ctx, panicRestartBackoff)
			}
		}()
		nextOff, outConn, outReader, keepGoing = c.drainSpool(ctx, tail, offset, conn, reader)
	}()
	return nextOff, outConn, outReader, keepGoing
}

func (c *Client) reopenSpoolIfNeeded(ctx context.Context, tail *spoolTailer, offset int64) (int64, bool) {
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
				c.saveOffset(ctx, 0)
			}
		}
	}
	if tail.f != nil {
		return offset, true
	}
	f, err := os.Open(c.spoolPath)
	if err != nil {
		return offset, false
	}
	if offset > 0 {
		if st, sErr := f.Stat(); sErr == nil && st != nil && st.Size() < offset {
			offset = 0
			c.saveOffset(ctx, 0)
		}
		if _, sErr := f.Seek(offset, io.SeekStart); sErr != nil {
			_ = f.Close()
			return offset, false
		}
	}
	tail.f = f
	tail.r.Reset(f)
	return offset, true
}

func (c *Client) drainSpool(ctx context.Context, tail *spoolTailer, offset int64, conn net.Conn, reader *bufio.Reader) (int64, net.Conn, *bufio.Reader, bool) {
	var ready bool
	offset, ready = c.reopenSpoolIfNeeded(ctx, tail, offset)
	if !ready {
		return offset, conn, reader, true
	}

	pendingFlush := 0
	defer func() {
		if pendingFlush > 0 {
			c.saveOffset(ctx, offset)
		}
	}()

	for {
		line, consumed, complete, oversized, err := readBoundedSpoolLine(tail.r)
		if !complete {
			if consumed > 0 {
				rewindSpoolTailer(tail, offset)
			}
			return offset, conn, reader, true
		}

		var delivered bool
		conn, reader, delivered = c.processSpoolLine(ctx, conn, reader, line, consumed, oversized)
		if !delivered {
			return offset, conn, reader, false
		}
		offset += consumed
		pendingFlush++
		if pendingFlush >= offsetFlushBatch {
			c.saveOffset(ctx, offset)
			pendingFlush = 0
		}
		if err != nil {
			return offset, conn, reader, true
		}
	}
}

func (c *Client) processSpoolLine(
	ctx context.Context,
	conn net.Conn,
	reader *bufio.Reader,
	line string,
	consumed int64,
	oversized bool,
) (net.Conn, *bufio.Reader, bool) {
	if oversized {
		c.pushErrorTotal.Add(1)
		c.logger.WarnContext(ctx, "skipping oversized corrupted spool line", "bytes", consumed, "limit", maxSpoolLineBytes)
		return conn, reader, true
	}
	trimmed := strings.TrimRight(line, "\r\n")
	if _, rec, ok := strings.Cut(trimmed, "\t"); ok && rec != "" {
		return c.deliverWithRetry(ctx, conn, reader, rec)
	}
	return conn, reader, true
}

func rewindSpoolTailer(tail *spoolTailer, offset int64) {
	if _, seekErr := tail.f.Seek(offset, io.SeekStart); seekErr == nil {
		tail.r.Reset(tail.f)
		return
	}
	tail.close()
}
