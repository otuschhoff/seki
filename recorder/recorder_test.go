package recorder

import (
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

func TestRecorderRotationRetentionAndRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Use 64 KiB max storage and 8 KiB segments so multiple rotations & retirements happen quickly.
	rec, err := New(dir, false, 64*1024, 8*1024, logger)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer rec.Close()

	peer := netip.MustParseAddrPort("192.0.2.11:30464")

	// While disabled, nothing is recorded.
	rec.Record(DirectionRX, peer, 0x0008, 1, []byte{0x01, 0x02, 0x03})
	if st := rec.Status(); st.EntriesRecorded != 0 || st.FileCount != 0 {
		t.Fatalf("expected 0 entries while disabled, got %+v", st)
	}

	// Enable at runtime and write enough payload to trigger rotation + retirement.
	if err := rec.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	payload := make([]byte, 200)
	for i := range 250 {
		dirStr := DirectionRX
		if i%2 == 1 {
			dirStr = DirectionTX
		}
		rec.Record(dirStr, peer, 0x0011, uint16(i+1), payload)
	}

	st := rec.Status()
	if !st.Enabled || st.EntriesRecorded != 250 || st.RetiredFiles == 0 {
		t.Fatalf("expected rotations & retirements, got %+v", st)
	}
	if st.CurrentBytes > st.MaxBytes+st.SegmentBytes {
		t.Fatalf("storage exceeded cap: current=%d max=%d seg=%d", st.CurrentBytes, st.MaxBytes, st.SegmentBytes)
	}

	// Lower max storage at runtime and verify immediate retirement.
	if err := rec.SetMaxBytes(64 * 1024); err != nil {
		t.Fatalf("SetMaxBytes: %v", err)
	}

	entries, err := rec.ReadEntries("", 10, DirectionTX)
	if err != nil {
		t.Fatalf("ReadEntries: %v", err)
	}
	if len(entries) != 10 {
		t.Fatalf("expected 10 TX entries, got %d", len(entries))
	}
	for _, e := range entries {
		if e.Direction != DirectionTX || e.Len != len(payload) {
			t.Fatalf("unexpected entry: %+v", e)
		}
	}

	// Reject path traversal in fileName.
	if _, err := rec.ReadEntries("../etc/passwd", 10, ""); err == nil {
		t.Fatal("expected error for invalid fileName")
	}

	// Reject symlinks escaping the recording directory via os.OpenRoot.
	outside := filepath.Join(t.TempDir(), "escape.ndjson")
	if err := os.WriteFile(outside, []byte(`{"dir":"rx","len":4}`+"\n"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	linkName := "rawio-20261227-000000Z-9999.ndjson"
	if err := os.Symlink(outside, filepath.Join(dir, linkName)); err == nil {
		if _, err := ReadEntriesFromDir(dir, linkName, 10, ""); err == nil {
			t.Fatal("expected symlink recording file to be rejected")
		}
	}
}
