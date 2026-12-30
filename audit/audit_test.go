package audit

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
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

func TestParseOutboundAndInboundWireConformity(t *testing.T) {
	t.Parallel()

	outCases := []struct {
		rec     string
		wantTyp string
		wantBdg string
		wantDet string
	}{
		{"@@ Y0000011300410FFFFFFFF00    1:51     7.0    0:00    0:00000000000", "badge_authorize", "0000113", "flags=004 group=10"},
		{"CA Y0001234501400FFFF00", "badge_authorize", "0012345", "flags=014 group=00"},
		{"@@ Y0001130102", "badge_authorize", "00113", "seq=01 group=02"},
		{"@@ Y10000402", "badge_revoke", "0000402", ""},
		{"@@ Y9", "master_commit", "", ""},
		{"@@ >3p1000002359FF0000004F", "access_rule", "", "1000002359FF0000004F"},
		{"@@ >3lk404000000000000Nebentuer", "reader_label", "", "404000000000000Nebentuer"},
		{"@@ >3L0100000-00000-", "reader_list", "", "0100000-00000-"},
		{"@@ >8E01", "dst_read", "", ""},
		{"@@ >3E01032800", "dst_schedule", "", "032800"},
		{"@@ -00", "buffer_reset", "", ""},
		{"@@ >9", "param_commit", "", ""},
	}
	for _, tc := range outCases {
		typ, bdg, det := ParseOutboundCommand(tc.rec)
		if typ != tc.wantTyp || bdg != tc.wantBdg || det != tc.wantDet {
			t.Errorf("ParseOutboundCommand(%q) = (%q, %q, %q), want (%q, %q, %q)",
				tc.rec, typ, bdg, det, tc.wantTyp, tc.wantBdg, tc.wantDet)
		}
	}

	inCases := []struct {
		rec     string
		wantTyp string
		wantCod string
		wantBdg string
	}{
		{"CC0B112612210608002001>?600005", "time_booking", "B1", "00005"},
		{"CC0B112612210815002001>?612345", "time_booking", "B1", "12345"},
		{"CC0B112612210815002001>?612345 ", "time_booking", "B1", "12345"},
		{"@D0A012612210559902001>?600294", "access_booking", "A0", "00294"},
		{"@D0b012612210601002001>?600294", "door_feedback", "b0", "00294"},
		{"@@0>3E01032800", "status", ">3", ""},
		{"@@0>9", "status", ">9", ""},
		{"A* sb3261112005927192.0.2.102", "status", "sb", ""},
	}
	for _, tc := range inCases {
		_, typ, cod, bdg := ParseInboundRecord(tc.rec)
		if typ != tc.wantTyp || cod != tc.wantCod || bdg != tc.wantBdg {
			t.Errorf("ParseInboundRecord(%q) = (%q, %q, %q), want (%q, %q, %q)",
				tc.rec, typ, cod, bdg, tc.wantTyp, tc.wantCod, tc.wantBdg)
		}
	}
}

func TestAuditReaderRejectsSymlinkAndTraversalViaOpenRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.ndjson")
	if err := os.WriteFile(outside, []byte(`{"change_type":"badge_authorize"}`+"\n"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	linkName := "audit-config-2026-12-27.ndjson"
	if err := os.Symlink(outside, filepath.Join(dir, linkName)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := ReadConfigEntriesFromDir(dir, linkName, 10, "", "", ""); err == nil {
		t.Fatal("expected symlink audit file to be rejected")
	}
	if _, err := ReadConfigEntriesFromDir(dir, "../"+linkName, 10, "", "", ""); err == nil {
		t.Fatal("expected path traversal audit file to be rejected")
	}
	// Directory listing must skip symlinks so default scan never reads outside dir.
	entries, err := ReadConfigEntriesFromDir(dir, "", 10, "", "", "")
	if err != nil {
		t.Fatalf("default scan errored: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 entries from symlink-only dir, got %d", len(entries))
	}
}

func TestTrailSQLStreamToggleAndFilter(t *testing.T) {
	dir := t.TempDir()
	tr, err := New(dir, false, false, 1024*1024, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer func() { _ = tr.Close() }()

	// Disabled by default: RecordSQLQuery is a zero-write no-op.
	tr.RecordSQLQuery("Ping", "PING", 2*time.Millisecond, 0, nil)
	entries, err := tr.ReadSQLEntries("", 50, "", false)
	if err != nil {
		t.Fatalf("ReadSQLEntries disabled: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected 0 SQL entries while disabled, got %d", len(entries))
	}

	// Enable at runtime and verify both OK and error entries persist with op/error filtering.
	if err := tr.SetSQLEnabled(true); err != nil {
		t.Fatalf("SetSQLEnabled(true): %v", err)
	}
	tr.RecordSQLQuery("LoadActiveTerminals", "SELECT TEINDEX FROM dbo.TERMINALS", 12*time.Millisecond, 6, nil)
	tr.RecordSQLQuery("InsertBooking.Access", "INSERT INTO dbo.ZUTRITTSDATEN VALUES (@finr)", 5*time.Millisecond, 0, os.ErrPermission)

	st := tr.Status()
	if !st.SQLEnabled || st.SQLFiles != 1 || st.SQLEntries != 2 {
		t.Fatalf("unexpected SQL audit status: %+v", st)
	}

	all, err := tr.ReadSQLEntries("", 50, "", false)
	if err != nil || len(all) != 2 {
		t.Fatalf("ReadSQLEntries all: len=%d err=%v", len(all), err)
	}
	byOp, err := tr.ReadSQLEntries("", 50, "InsertBooking", false)
	if err != nil || len(byOp) != 1 || byOp[0].Op != "InsertBooking.Access" {
		t.Fatalf("ReadSQLEntries op filter: got=%+v err=%v", byOp, err)
	}
	errsOnly, err := tr.ReadSQLEntries("", 50, "", true)
	if err != nil || len(errsOnly) != 1 || errsOnly[0].Error == "" {
		t.Fatalf("ReadSQLEntries errorsOnly: got=%+v err=%v", errsOnly, err)
	}

	files, err := tr.ListFiles(StreamSQL)
	if err != nil || len(files) != 1 || files[0].Stream != StreamSQL {
		t.Fatalf("ListFiles(sql): got=%+v err=%v", files, err)
	}

	if err := tr.SetBridgeEnabled(true); err != nil {
		t.Fatalf("SetBridgeEnabled(true): %v", err)
	}
	tr.RecordBridgeEvent("helper_xml", "rx", "127.0.0.1:41234", "ReadClients", "ACK", 2*time.Millisecond, "", 0, "<HelperCommand .../>", nil)
	tr.RecordBridgeEvent("file_parse", "local", "", "MasterRecordDownload", "OK", 4*time.Millisecond, "SEND.REC", 12, "bytes=1024 targets=2 records=12", nil)
	tr.RecordBridgeEvent("helper_xml", "rx", "192.0.2.99:5555", "connect", "REJECTED", 0, "", 0, "", os.ErrPermission)

	bAll, err := tr.ReadBridgeEntries("", 50, "", false)
	if err != nil || len(bAll) != 3 {
		t.Fatalf("ReadBridgeEntries all: len=%d err=%v", len(bAll), err)
	}
	bErrs, err := tr.ReadBridgeEntries("", 50, "helper_xml", true)
	if err != nil || len(bErrs) != 1 || bErrs[0].Status != "REJECTED" {
		t.Fatalf("ReadBridgeEntries errorsOnly: got=%+v err=%v", bErrs, err)
	}
}
