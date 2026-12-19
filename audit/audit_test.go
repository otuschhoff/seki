package audit

import (
	"io"
	"log/slog"
	"testing"
	"time"
)

func TestAuditTrailConfigAndTerminalStreams(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	tr, err := New(dir, false, false, DefaultMaxBytes, logger)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer tr.Close()

	// Disabled by default: nothing written.
	tr.RecordConfigChange("0000", "SiteA", "@@", "@@ Y0001130102", "ok", nil)
	tr.RecordTerminalEvent(time.Now().UTC(), "0000", "192.0.2.11", 1, "@@ B1 2612180830000000010000113")
	if st := tr.Status(); st.ConfigEntries != 0 || st.TerminalEntries != 0 {
		t.Fatalf("expected 0 entries when disabled, got %+v", st)
	}

	// Enable both at runtime.
	if err := tr.SetConfigEnabled(true); err != nil {
		t.Fatalf("SetConfigEnabled: %v", err)
	}
	if err := tr.SetTerminalEnabled(true); err != nil {
		t.Fatalf("SetTerminalEnabled: %v", err)
	}

	tr.RecordConfigChange("0000", "SiteA", "@@", "@@ Y0001130102", "ok", nil)
	tr.RecordConfigChange("0000", "SiteA", "@@", "@@ Y100402", "ok", nil)
	tr.RecordConfigChange("0100", "SiteB", "A@", "A@ >3p01060022001111100", "ok", nil)
	tr.RecordTerminalEvent(time.Now().UTC(), "0000", "192.0.2.11", 10, "@@ B1 2612180830000000010000113")
	tr.RecordTerminalEvent(time.Now().UTC(), "0100", "192.0.2.12", 11, "A@ A0 2612181903000000010000402")

	st := tr.Status()
	if !st.ConfigEnabled || !st.TerminalEnabled || st.ConfigEntries != 3 || st.TerminalEntries != 2 {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Filter config entries by badge.
	cfgEntries, err := tr.ReadConfigEntries("", 50, "", "113", "")
	if err != nil {
		t.Fatalf("ReadConfigEntries: %v", err)
	}
	if len(cfgEntries) != 1 || cfgEntries[0].ChangeType != "badge_authorize" || cfgEntries[0].Badge != "00113" {
		t.Fatalf("unexpected filtered config entries: %+v", cfgEntries)
	}

	// Filter config entries by change type.
	revokes, err := tr.ReadConfigEntries("", 50, "", "", "badge_revoke")
	if err != nil || len(revokes) != 1 || revokes[0].Badge != "00402" {
		t.Fatalf("unexpected revoke entries: %+v err=%v", revokes, err)
	}

	// Filter terminal entries by event type.
	accEntries, err := tr.ReadTerminalEntries("", 50, "", "", "access_booking")
	if err != nil || len(accEntries) != 1 || accEntries[0].Badge != "00402" || accEntries[0].Code != "A0" {
		t.Fatalf("unexpected access booking entries: %+v err=%v", accEntries, err)
	}

	// Reject path traversal.
	if _, err := tr.ReadConfigEntries("../evil.ndjson", 10, "", "", ""); err == nil {
		t.Fatal("expected error for invalid config audit filename")
	}
}
