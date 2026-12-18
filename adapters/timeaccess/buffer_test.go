package TimeAccess

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"
)

func TestSanitizeDSN(t *testing.T) {
	t.Parallel()
	dsn := "sqlserver://TimeAccess:SuperSecret123!@sql01.corp.example.com:1433?database=TimeAccess&encrypt=true"
	info := SanitizeDSN(dsn)
	if info.Server != "sql01.corp.example.com" || info.Port != "1433" || info.Database != "TimeAccess" || info.Username != "TimeAccess" || info.Encrypt != "true" {
		t.Fatalf("unexpected DSNInfo: %+v", info)
	}
	if info.RedactedDSN == "" || info.RedactedDSN == dsn {
		t.Fatalf("expected password to be redacted, got %q", info.RedactedDSN)
	}
	if contains(info.RedactedDSN, "SuperSecret123") {
		t.Fatalf("plaintext password leaked in RedactedDSN: %q", info.RedactedDSN)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestBufferedStoreOutageAndCatchUp(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tmp := t.TempDir()
	bufPath := filepath.Join(tmp, "bookings.spool")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	mem := NewMemoryStore()
	mem.InsertErr = errors.New("SQL Server unreachable")

	bs, err := NewBufferedStore(mem, bufPath, 50*time.Millisecond, logger)
	if err != nil {
		t.Fatalf("NewBufferedStore: %v", err)
	}

	b1 := ParsedBooking{Kind: BookingKindTime, Terminal: "@@", Code: "B1", BadgeID: "00113", Timestamp: time.Now().UTC(), Raw: "@@ B1 1"}
	b2 := ParsedBooking{Kind: BookingKindAccess, Terminal: "A@", Code: "A0", BadgeID: "00402", Timestamp: time.Now().UTC(), Raw: "A@ A0 2"}

	// While DB is down, InsertBooking buffers locally and returns nil.
	if err := bs.InsertBooking(ctx, b1); err != nil {
		t.Fatalf("InsertBooking b1 during outage: %v", err)
	}
	if err := bs.InsertBooking(ctx, b2); err != nil {
		t.Fatalf("InsertBooking b2 during outage: %v", err)
	}
	if st := bs.Stats(); st.PendingCount != 2 {
		t.Fatalf("expected 2 pending buffered bookings, got %+v", st)
	}
	if len(mem.RecordedBookings()) != 0 {
		t.Fatalf("expected 0 SQL bookings during outage, got %d", len(mem.RecordedBookings()))
	}

	// Simulate restart: reopen BufferedStore on the same spool path and verify pending count is preserved.
	bs2, err := NewBufferedStore(mem, bufPath, 50*time.Millisecond, logger)
	if err != nil {
		t.Fatalf("reopen NewBufferedStore: %v", err)
	}
	if st := bs2.Stats(); st.PendingCount != 2 {
		t.Fatalf("expected 2 pending after restart, got %+v", st)
	}

	// DB comes back online -> StartReplay drains FIFO and compacts spool.
	mem.mu.Lock()
	mem.InsertErr = nil
	mem.mu.Unlock()

	bs2.StartReplay(ctx)
	defer bs2.StopReplay()

	waitFor(t, 2*time.Second, func() bool {
		return len(mem.RecordedBookings()) == 2 && bs2.Stats().PendingCount == 0
	}, "buffered bookings replayed")

	got := mem.RecordedBookings()
	if got[0].BadgeID != "00113" || got[1].BadgeID != "00402" {
		t.Fatalf("expected FIFO replay order, got %+v", got)
	}
	if st := bs2.Stats(); st.ReplayedTotal != 2 {
		t.Fatalf("expected ReplayedTotal=2, got %+v", st)
	}
}
