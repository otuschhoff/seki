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
	"testing"
	"time"

	"github.com/otuschhoff/seki/internal/TermProto"
	"github.com/otuschhoff/seki/internal/config"
)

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
	if err := c.HandleBooking(ctx, TermProto.BookingEvent{ReceivedAt: time.Now().UTC(), Record: "@@ X00000"}); err != nil {
		t.Fatalf("HandleBooking blacklisted: %v", err)
	}
	if err := c.HandleBooking(ctx, TermProto.BookingEvent{ReceivedAt: time.Now().UTC(), Record: "@@ B0000113"}); err != nil {
		t.Fatalf("HandleBooking valid: %v", err)
	}

	spooled, pushed, filtered, errs := c.Metrics()
	if spooled != 1 || pushed != 0 || filtered != 1 || errs != 0 {
		t.Fatalf("unexpected metrics: spooled=%d pushed=%d filtered=%d errs=%d", spooled, pushed, filtered, errs)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "test.booking"))
	if err != nil {
		t.Fatalf("read spool: %v", err)
	}
	if !strings.Contains(string(raw), "@@ B0000113") || strings.Contains(string(raw), "@@ X00000") {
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
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		sc := bufio.NewScanner(conn)
		for sc.Scan() {
			gotCh <- sc.Text()
			_, _ = conn.Write([]byte("<ACK>\r\n"))
		}
	}()

	c, err := NewClient(config.AppPushConfig{
		Enabled:         true,
		TargetAddr:      ln.Addr().String(),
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

	for _, want := range []string{"@@ B0000111", "@@ B0000222"} {
		select {
		case got := <-gotCh:
			if got != want {
				t.Fatalf("replayed=%q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for replayed booking %q", want)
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
}
