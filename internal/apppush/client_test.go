package apppush

import (
	"context"
	"io"
	"log/slog"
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
