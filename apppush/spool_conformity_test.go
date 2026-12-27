package apppush

import (
	"bufio"
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/config"
)

// TestSpoolRecordSanitizationPreventsInjection verifies that CR, LF, and TAB
// characters inside an inbound booking record are neutralized to spaces so
// they can never split or forge entries in the newline/tab-delimited spool.
func TestSpoolRecordSanitizationPreventsInjection(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c, err := NewClient(config.AppPushConfig{
		Enabled:         false,
		SpoolFile:       "sanitize.booking",
		ReconnectDelay:  config.Duration(50 * time.Millisecond),
		ResponseTimeout: config.Duration(time.Second),
	}, dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer c.Stop()

	malicious := "@@0B112612210800\r\n2026-12-21 08:01:00\tFORGED_LINE"
	if err := c.HandleBooking(t.Context(), TermProto.BookingEvent{
		ReceivedAt: time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC),
		Record:     malicious,
	}); err != nil {
		t.Fatalf("HandleBooking: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "sanitize.booking"))
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected exactly 1 spool line after CR/LF sanitization, got %d: %q", len(lines), string(raw))
	}
	if strings.Count(lines[0], "\t") != 1 {
		t.Fatalf("expected exactly 1 tab delimiter in sanitized spool line, got %q", lines[0])
	}
}

// TestReadBoundedSpoolLineConformity verifies normal lines, oversized corrupt
// lines (> maxSpoolLineBytes), and unterminated partial trailing lines at EOF.
func TestReadBoundedSpoolLineConformity(t *testing.T) {
	t.Parallel()

	oversizedBody := strings.Repeat("A", maxSpoolLineBytes+256)
	stream := "2026-12-21 08:00:00\t@@0B112612210800\n" +
		"2026-12-21 08:01:00\t" + oversizedBody + "\n" +
		"2026-12-21 08:02:00\t@@0B212612210802\n" +
		"2026-12-21 08:03:00\tPARTIAL_NO_NEWLINE"

	r := bufio.NewReaderSize(strings.NewReader(stream), spoolReadBufSize)

	// 1. Normal line.
	l1, n1, comp1, ov1, err1 := readBoundedSpoolLine(r)
	if err1 != nil || !comp1 || ov1 || n1 != int64(len(l1)) || !strings.Contains(l1, "@@0B112612210800") {
		t.Fatalf("line 1 unexpected: line=%q n=%d comp=%v ov=%v err=%v", l1, n1, comp1, ov1, err1)
	}

	// 2. Oversized corrupt line is discarded cleanly while reporting exact consumed byte count.
	l2, n2, comp2, ov2, err2 := readBoundedSpoolLine(r)
	wantN2 := int64(len("2026-12-21 08:01:00\t") + len(oversizedBody) + 1)
	if err2 != nil || !comp2 || !ov2 || l2 != "" || n2 != wantN2 {
		t.Fatalf("line 2 unexpected: line=%q n=%d(want %d) comp=%v ov=%v err=%v", l2, n2, wantN2, comp2, ov2, err2)
	}

	// 3. Subsequent normal line after oversized corruption still parses cleanly.
	l3, n3, comp3, ov3, err3 := readBoundedSpoolLine(r)
	if err3 != nil || !comp3 || ov3 || n3 != int64(len(l3)) || !strings.Contains(l3, "@@0B212612210802") {
		t.Fatalf("line 3 unexpected: line=%q n=%d comp=%v ov=%v err=%v", l3, n3, comp3, ov3, err3)
	}

	// 4. Partial trailing line without '\n' returns complete=false and exact consumed bytes for rewind.
	l4, n4, comp4, ov4, err4 := readBoundedSpoolLine(r)
	wantN4 := int64(len("2026-12-21 08:03:00\tPARTIAL_NO_NEWLINE"))
	if err4 == nil || comp4 || ov4 || l4 != "" || n4 != wantN4 {
		t.Fatalf("line 4 unexpected: line=%q n=%d(want %d) comp=%v ov=%v err=%v", l4, n4, wantN4, comp4, ov4, err4)
	}
}

// TestSpoolOversizedSkipAndTruncationRecovery exercises the full spoolPushLoop
// when a spool file contains an oversized corrupt line followed by a valid
// booking, and when the spool is truncated below the saved .offset cursor.
func TestSpoolOversizedSkipAndTruncationRecovery(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	spoolPath := filepath.Join(dir, "recover.booking")

	// Seed spool with an oversized corrupt line followed by a valid booking.
	var seed bytes.Buffer
	seed.WriteString("2026-12-21 08:00:00\t")
	seed.WriteString(strings.Repeat("X", maxSpoolLineBytes+128))
	seed.WriteByte('\n')
	seed.WriteString("2026-12-21 08:01:00\tCC0B112612210801002001>?600113\n")
	if err := os.WriteFile(spoolPath, seed.Bytes(), 0o640); err != nil {
		t.Fatalf("write spool: %v", err)
	}
	// Seed a stale .offset larger than the file size to test truncation recovery on startup.
	if err := os.WriteFile(spoolPath+".offset", []byte("99999999\n"), 0o640); err != nil {
		t.Fatalf("write stale offset: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	gotCh := make(chan string, 4)
	go func() {
		conn, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		for {
			line, rerr := readUTF16BELine(r)
			if rerr != nil {
				return
			}
			if line == disconnectFrame {
				_, _ = conn.Write(LegacyBridgeACK)
				return
			}
			_, _ = conn.Write(LegacyBridgeACK)
			gotCh <- line
		}
	}()

	c, err := NewClient(config.AppPushConfig{
		Enabled:         true,
		TargetAddr:      ln.Addr().String(),
		RequireACK:      true,
		LineSeparator:   "\r\n",
		SpoolFile:       "recover.booking",
		ReconnectDelay:  config.Duration(50 * time.Millisecond),
		ResponseTimeout: config.Duration(2 * time.Second),
	}, dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c.Start(ctx)

	select {
	case got := <-gotCh:
		if got != "CC0B112612210801002001>?600113" {
			c.Stop()
			t.Fatalf("got=%q, want CC0B112612210801002001>?600113", got)
		}
	case <-ctx.Done():
		c.Stop()
		t.Fatal("timed out waiting for valid booking after oversized line & stale offset reset")
	}

	// Wait for the client to process the ACK and advance pushedTotal + .offset.
	deadline := time.Now().Add(2 * time.Second)
	var pushed, pushErrs uint64
	for time.Now().Before(deadline) {
		_, pushed, _, pushErrs = c.Metrics()
		if pushed >= 1 && pushErrs >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.Stop()
	if pushed != 1 || pushErrs < 1 {
		t.Fatalf("expected pushed=1 and pushErrs>=1 (for skipped oversized line), got pushed=%d errs=%d", pushed, pushErrs)
	}
	rawOff, err := os.ReadFile(spoolPath + ".offset")
	if err != nil {
		t.Fatalf("read persisted offset: %v", err)
	}
	if strings.TrimSpace(string(rawOff)) != strconv.Itoa(seed.Len()) {
		t.Fatalf("persisted offset=%q, want %d", strings.TrimSpace(string(rawOff)), seed.Len())
	}
}
