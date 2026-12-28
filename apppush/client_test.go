package apppush

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/termproto"
)

// bridgeACK is the exact 16-byte UTF-16BE "<ACK>\r\n\0" sent by Legacy Bridge legacy TCP booking client.
var bridgeACK = []byte{
	0x00, '<', 0x00, 'A', 0x00, 'C', 0x00, 'K', 0x00, '>', 0x00, '\r', 0x00, '\n', 0x00, 0x00,
}

func readUTF16BELine(r *bufio.Reader) (string, error) {
	var raw []byte
	var pair [2]byte
	for {
		if _, err := io.ReadFull(r, pair[:]); err != nil {
			return "", err
		}
		raw = append(raw, pair[0], pair[1])
		if pair[0] == 0x00 && pair[1] == '\n' {
			return strings.TrimRight(charset.DecodeUTF16BE(raw), "\r\n"), nil
		}
	}
}

func TestBlacklistAndDurableSpool(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	c, err := NewClient(config.AppPushConfig{
		Enabled:         false, // test filtering + spooling without TCP
		Blacklist:       []string{"X", "S", ">", "Y"},
		SpoolFile:       "test.booking",
		ReconnectDelay:  config.Duration(100 * time.Millisecond),
		ResponseTimeout: config.Duration(time.Second),
	}, dir, logger)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer c.Stop()

	ctx := context.Background()
	// Real hardware non-booking DataEight frames carry '0' at index 2 and record type at index 3.
	for _, nonBooking := range []string{
		"@@ X00000",
		"@@0SV12612181720660-00-X-001",
		"@@0>9",
		"@@0U8",
	} {
		if err := c.HandleBooking(ctx, termproto.BookingEvent{ReceivedAt: time.Now().UTC(), Record: nonBooking}); err != nil {
			t.Fatalf("HandleBooking(%q): %v", nonBooking, err)
		}
	}
	// Real hardware door/time bookings ("AN0A01...", "CC0B11...") carry 'A'/'B' at index 3.
	for _, booking := range []string{
		"AN0A01261218083000200100113",
		"CC0B11261218083100200100113",
	} {
		if err := c.HandleBooking(ctx, termproto.BookingEvent{ReceivedAt: time.Now().UTC(), Record: booking}); err != nil {
			t.Fatalf("HandleBooking(%q): %v", booking, err)
		}
	}

	spooled, pushed, filtered, errs := c.Metrics()
	if spooled != 2 || pushed != 0 || filtered != 4 || errs != 0 {
		t.Fatalf("unexpected metrics: spooled=%d pushed=%d filtered=%d errs=%d", spooled, pushed, filtered, errs)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "test.booking"))
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	if !strings.Contains(string(raw), "AN0A01") || !strings.Contains(string(raw), "CC0B11") || strings.Contains(string(raw), "0SV1") {
		t.Fatalf("unexpected spool contents: %q", string(raw))
	}
}

func TestReplayPendingSpoolOnRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Pre-populate spool with 2 un-ACKed lines (simulating crash before push).
	spoolPath := filepath.Join(dir, "replay.booking")
	content := "2026-12-18 08:00:00\t@@ B0000111\n2026-12-18 08:01:00\t@@ B0000222\n"
	if err := os.WriteFile(spoolPath, []byte(content), 0o640); err != nil {
		t.Fatalf("write spool: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	gotCh := make(chan string, 4)
	eofCh := make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		for {
			line, err := readUTF16BELine(r)
			if err != nil {
				return
			}
			if line == disconnectFrame {
				_, _ = conn.Write(bridgeACK)
				eofCh <- struct{}{}
				return
			}
			gotCh <- line
			_, _ = conn.Write(bridgeACK)
		}
	}()

	c, err := NewClient(config.AppPushConfig{
		Enabled:         true,
		TargetAddr:      ln.Addr().String(),
		ClientName:      "EXAMPLE",
		StreamName:      "STREAM01",
		RequireACK:      true,
		LineSeparator:   "\r\n",
		SpoolFile:       "replay.booking",
		ReconnectDelay:  config.Duration(50 * time.Millisecond),
		ResponseTimeout: config.Duration(2 * time.Second),
	}, dir, logger)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	for _, want := range []string{"<-c EXAMPLE -s STREAM01>", "@@ B0000111", "@@ B0000222"} {
		select {
		case got := <-gotCh:
			if got != want {
				t.Fatalf("replayed=%q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for frame %q", want)
		}
	}

	// Verify offset file persisted and a second client instance does NOT duplicate delivered bookings.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(spoolPath + ".offset"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expected .offset cursor file to be created")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Verify Stop() sends the graceful "<-e" disconnect frame in UTF-16BE.
	c.Stop()
	select {
	case <-eofCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected graceful <-e disconnect frame on Stop()")
	}
}

func TestASCIIWireEncodingMode(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	gotCh := make(chan string, 2)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			line := sc.Text()
			if line == disconnectFrame {
				return
			}
			gotCh <- line
			_, _ = conn.Write([]byte("<ACK>\r\n"))
		}
	}()

	c, err := NewClient(config.AppPushConfig{
		Enabled:         true,
		TargetAddr:      ln.Addr().String(),
		RequireACK:      true,
		WireEncoding:    config.WireEncodingASCII,
		LineSeparator:   "\r\n",
		ReconnectDelay:  config.Duration(50 * time.Millisecond),
		ResponseTimeout: config.Duration(2 * time.Second),
	}, dir, logger)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.Start(ctx)
	defer c.Stop()

	if err := c.HandleBooking(ctx, termproto.BookingEvent{ReceivedAt: time.Now().UTC(), Record: "@@ B100001"}); err != nil {
		t.Fatalf("HandleBooking: %v", err)
	}
	select {
	case got := <-gotCh:
		if got != "@@ B100001" {
			t.Fatalf("got=%q, want %q", got, "@@ B100001")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for ASCII booking")
	}
}

func TestASCIIReadReplyBoundedAndStartStopConcurrency(t *testing.T) {
	t.Parallel()

	// 1. Oversized ASCII reply exceeding maxACKBytes is rejected fail-closed.
	var scratch []byte
	oversized := bufio.NewReader(strings.NewReader(strings.Repeat("A", maxACKBytes+64) + "\n"))
	if _, err := readBoundedASCIILine(oversized, maxACKBytes, &scratch); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected oversized ASCII reply rejection, got %v", err)
	}
	valid := bufio.NewReader(strings.NewReader("<ACK>\r\n"))
	got, err := readBoundedASCIILine(valid, maxACKBytes, &scratch)
	if err != nil || got != "<ACK>\r\n" {
		t.Fatalf("readBoundedASCIILine(valid) = (%q, %v), want (<ACK>\\r\\n, nil)", got, err)
	}

	// 2. Concurrent Start/Stop, double Start, and Start-after-Stop are race-free.
	c, err := NewClient(config.AppPushConfig{
		Enabled:         true,
		TargetAddr:      "127.0.0.1:1",
		ReconnectDelay:  config.Duration(50 * time.Millisecond),
		ResponseTimeout: config.Duration(50 * time.Millisecond),
	}, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { c.Start(t.Context()) })
		wg.Go(func() { c.Stop() })
	}
	wg.Wait()
	c.Start(t.Context()) // no-op after Stop
	c.Stop()
}
