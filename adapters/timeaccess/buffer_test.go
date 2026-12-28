package timeaccess

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSanitizeDSN(t *testing.T) {
	t.Parallel()
	dsn := "sqlserver://timeaccess:SuperSecret123!@sql01.corp.example.com:1433?database=TimeAccess&encrypt=true"
	info := SanitizeDSN(dsn)
	if info.Server != "sql01.corp.example.com" || info.Port != "1433" || info.Database != "TimeAccess" || info.Username != "timeaccess" || info.Encrypt != "true" {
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

	// Simulate restart: close first store cleanly (releasing Windows file handle)
	// before reopening BufferedStore on the same spool path.
	if err := bs.Close(); err != nil {
		t.Fatalf("close bs before restart: %v", err)
	}
	bs2, err := NewBufferedStore(mem, bufPath, 50*time.Millisecond, logger)
	if err != nil {
		t.Fatalf("reopen NewBufferedStore: %v", err)
	}
	defer func() { _ = bs2.Close() }()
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

type failOnNthInsertStore struct {
	*MemoryStore
	failAt int
	calls  int
}

func (f *failOnNthInsertStore) InsertBooking(ctx context.Context, b ParsedBooking) error {
	f.calls++
	if f.calls == f.failAt {
		return errors.New("transient sql drop mid-batch")
	}
	return f.MemoryStore.InsertBooking(ctx, b)
}

func TestBufferedStore_PartialBatchFailureCheckpointsProgress(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	bufPath := filepath.Join(tmp, "partial.spool")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	mem := NewMemoryStore()
	mem.InsertErr = errors.New("db offline")
	bs, err := NewBufferedStore(mem, bufPath, time.Hour, logger)
	if err != nil {
		t.Fatalf("NewBufferedStore: %v", err)
	}

	now := time.Now().UTC()
	for _, badge := range []string{"00001", "00002", "00003"} {
		if err := bs.InsertBooking(ctx, ParsedBooking{
			Kind:      BookingKindTime,
			Terminal:  "@@",
			Code:      "B1",
			BadgeID:   badge,
			Timestamp: now,
			Raw:       badge,
		}); err != nil {
			t.Fatalf("InsertBooking %s: %v", badge, err)
		}
	}
	if err := bs.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen with a store that succeeds on items 1 & 2, then fails on item 3 mid-batch.
	mem.InsertErr = nil
	flaky := &failOnNthInsertStore{MemoryStore: mem, failAt: 3}
	bs2, err := NewBufferedStore(flaky, bufPath, time.Hour, logger)
	if err != nil {
		t.Fatalf("NewBufferedStore 2: %v", err)
	}
	n, derr := bs2.DrainOnce(ctx)
	if derr == nil {
		t.Fatal("expected DrainOnce to return mid-batch SQL error")
	}
	if n != 2 {
		t.Fatalf("expected 2 replayed before failure, got %d", n)
	}
	if err := bs2.Close(); err != nil {
		t.Fatalf("Close 2: %v", err)
	}

	// Simulate daemon restart: items 1 & 2 must stay checkpointed; only item 3 replays.
	bs3, err := NewBufferedStore(mem, bufPath, time.Hour, logger)
	if err != nil {
		t.Fatalf("NewBufferedStore 3: %v", err)
	}
	defer func() { _ = bs3.Close() }()
	n, derr = bs3.DrainOnce(ctx)
	if derr != nil {
		t.Fatalf("DrainOnce 3: %v", derr)
	}
	if n != 1 {
		t.Fatalf("expected exactly 1 remaining booking replayed, got %d", n)
	}
	got := mem.RecordedBookings()
	if len(got) != 3 || got[0].BadgeID != "00001" || got[1].BadgeID != "00002" || got[2].BadgeID != "00003" {
		t.Fatalf("expected exact FIFO [00001, 00002, 00003] with no duplicates, got %+v", got)
	}
}

// TestBufferedStoreSkipsOversizedCorruptLineAndPreservesPartialEOF verifies that
// readBoundedBufferLine prevents OOM on corrupt oversized lines (> bufferScannerMaxBytes),
// skips them cleanly so subsequent valid bookings still replay in FIFO order, and
// leaves an unterminated trailing partial line untouched until its newline arrives.
func TestBufferedStoreSkipsOversizedCorruptLineAndPreservesPartialEOF(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bufPath := filepath.Join(dir, "corrupt.spool")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	valid1, err := json.Marshal(ParsedBooking{
		Kind:      BookingKindTime,
		Terminal:  "@@",
		Code:      "B1",
		BadgeID:   "00113",
		Timestamp: time.Now().UTC(),
		Raw:       "valid1",
	})
	if err != nil {
		t.Fatalf("marshal valid1: %v", err)
	}
	valid2, err := json.Marshal(ParsedBooking{
		Kind:      BookingKindTime,
		Terminal:  "@@",
		Code:      "B2",
		BadgeID:   "00402",
		Timestamp: time.Now().UTC(),
		Raw:       "valid2",
	})
	if err != nil {
		t.Fatalf("marshal valid2: %v", err)
	}

	// Seed: oversized corrupt line (>64 KiB) + valid1 + unterminated valid2 (no trailing '\n').
	var seed strings.Builder
	seed.WriteString(strings.Repeat("X", bufferScannerMaxBytes+2048))
	seed.WriteByte('\n')
	seed.Write(valid1)
	seed.WriteByte('\n')
	seed.Write(valid2) // intentionally missing '\n'
	if err := os.WriteFile(bufPath, []byte(seed.String()), 0o600); err != nil {
		t.Fatalf("write seed buffer: %v", err)
	}

	mem := NewMemoryStore()
	bs, err := NewBufferedStore(mem, bufPath, time.Hour, logger)
	if err != nil {
		t.Fatalf("NewBufferedStore: %v", err)
	}
	defer func() { _ = bs.Close() }()

	// PendingCount on restart MUST be non-zero (1 oversized + 1 complete valid1)
	// so replayLoop wakes up to skip the oversized line and drain valid1.
	if got := bs.Stats().PendingCount; got != 2 {
		t.Fatalf("expected PendingCount=2 on restart with leading oversized line, got %d", got)
	}
	if got := ReadBufferStats(bufPath).PendingCount; got != 2 {
		t.Fatalf("ReadBufferStats().PendingCount = %d, want 2", got)
	}

	n, derr := bs.DrainOnce(t.Context())
	if derr != nil {
		t.Fatalf("DrainOnce 1: %v", derr)
	}
	if n != 1 {
		t.Fatalf("expected 1 replayed (skipping oversized, waiting on partial EOF), got %d", n)
	}

	// Finish the trailing line with '\n' and drain again -> valid2 replays and buffer compacts.
	f, err := os.OpenFile(bufPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	if _, err := f.WriteString("\n"); err != nil {
		_ = f.Close()
		t.Fatalf("append newline: %v", err)
	}
	_ = f.Close()

	n2, derr := bs.DrainOnce(t.Context())
	if derr != nil {
		t.Fatalf("DrainOnce 2: %v", derr)
	}
	if n2 != 1 {
		t.Fatalf("expected 1 replayed after completing partial line, got %d", n2)
	}
	got := mem.RecordedBookings()
	if len(got) != 2 || got[0].BadgeID != "00113" || got[1].BadgeID != "00402" {
		t.Fatalf("unexpected replayed bookings: %+v", got)
	}
}
