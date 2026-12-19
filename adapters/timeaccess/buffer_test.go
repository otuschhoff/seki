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
	bs2.StartReplay(ctx) // idempotent double-start
	defer func() {
		bs2.StopReplay()
		bs2.StopReplay() // idempotent double-stop
	}()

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

type slowInsertStore struct {
	*MemoryStore
	entered chan struct{}
	release chan struct{}
}

func (s *slowInsertStore) InsertBooking(ctx context.Context, b ParsedBooking) error {
	if s.entered != nil {
		select {
		case s.entered <- struct{}{}:
		default:
		}
		<-s.release
	}
	return s.MemoryStore.InsertBooking(ctx, b)
}

// TestBufferedStoreConcurrentAppendDuringSlowReplay verifies that a slow SQL replay
// does not block live InsertBooking appends and never truncates newly appended records.
func TestBufferedStoreConcurrentAppendDuringSlowReplay(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	tmp := t.TempDir()
	bufPath := filepath.Join(tmp, "slow.spool")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	mem := NewMemoryStore()
	mem.InsertErr = errors.New("db down")
	slow := &slowInsertStore{
		MemoryStore: mem,
		entered:     make(chan struct{}, 1),
		release:     make(chan struct{}),
	}

	bs, err := NewBufferedStore(slow, bufPath, time.Hour, logger)
	if err != nil {
		t.Fatalf("NewBufferedStore: %v", err)
	}
	defer bs.Close()

	// Buffer first booking while DB is down (disable slow gate for initial failing call).
	close(slow.release)
	b1 := ParsedBooking{Kind: BookingKindTime, Terminal: "@@", Code: "B1", BadgeID: "00113", Timestamp: time.Now().UTC(), Raw: "1"}
	if err := bs.InsertBooking(ctx, b1); err != nil {
		t.Fatalf("InsertBooking b1: %v", err)
	}

	// Re-arm slow gate and bring DB back online.
	mem.mu.Lock()
	mem.InsertErr = nil
	mem.mu.Unlock()
	slow.release = make(chan struct{})
	slow.entered = make(chan struct{}, 1)

	drainDone := make(chan error, 1)
	go func() {
		_, derr := bs.DrainOnce(ctx)
		drainDone <- derr
	}()

	<-slow.entered

	// While DrainOnce is blocked inside SQL InsertBooking, append b2 live: must not block.
	b2 := ParsedBooking{Kind: BookingKindTime, Terminal: "@@", Code: "B1", BadgeID: "00402", Timestamp: time.Now().UTC(), Raw: "2"}
	appendDone := make(chan error, 1)
	go func() {
		appendDone <- bs.InsertBooking(ctx, b2)
	}()
	select {
	case aerr := <-appendDone:
		if aerr != nil {
			t.Fatalf("concurrent InsertBooking failed: %v", aerr)
		}
	case <-time.After(time.Second):
		close(slow.release)
		t.Fatal("InsertBooking blocked while DrainOnce was waiting on SQL I/O")
	}

	close(slow.release)
	if derr := <-drainDone; derr != nil {
		t.Fatalf("DrainOnce: %v", derr)
	}

	got := mem.RecordedBookings()
	if len(got) != 2 || got[0].BadgeID != "00113" || got[1].BadgeID != "00402" {
		t.Fatalf("expected both bookings replayed in FIFO without truncation, got %+v", got)
	}
}
