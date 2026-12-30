package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/charset"
)

func TestCompareSendRecExactAndDiff(t *testing.T) {
	t.Parallel()

	terms := []timeaccess.Terminal{
		{Index: 0, Name: "SiteA", Line: "@", Number: "@", Type: "Tuer", Active: true, AccessEnabled: true},
	}
	emps := []timeaccess.Employee{
		{CompanyID: 1, EmployeeNo: 100, BadgeID: "113", SequenceNo: "01", AccessGroup: "12", Active: true},
		{CompanyID: 1, EmployeeNo: 101, BadgeID: "402", SequenceNo: "00", AccessGroup: "0", Active: false},
	}

	raw, err := timeaccess.BuildSendRec(emps, terms)
	if err != nil {
		t.Fatalf("BuildSendRec: %v", err)
	}
	tmp := t.TempDir()
	exactPath := filepath.Join(tmp, "SEND.REC")
	if err := os.WriteFile(exactPath, raw, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	rep, err := compareSendRec(exactPath, emps, terms)
	if err != nil {
		t.Fatalf("compareSendRec exact: %v", err)
	}
	if len(rep.LegacyOnly) != 0 || len(rep.SekiOnly) != 0 || rep.Matched != rep.LegacyCount || rep.Matched != 3 {
		t.Fatalf("expected 3/3 exact match, got %+v", rep)
	}

	// Mutate one badge line in legacy file (encoded as UTF-16LE with BOM to verify auto-decode).
	mutated := strings.Replace(string(raw), "Y0000011300412", "Y0000011300499", 1)
	utf16Path := filepath.Join(tmp, "SEND_UTF16.REC")
	if err := os.WriteFile(utf16Path, charset.EncodeUTF16LEWithBOM(mutated), 0o600); err != nil {
		t.Fatalf("WriteFile utf16: %v", err)
	}
	rep, err = compareSendRec(utf16Path, emps, terms)
	if err != nil {
		t.Fatalf("compareSendRec utf16 diff: %v", err)
	}
	if rep.Matched != 2 || len(rep.LegacyOnly) != 1 || len(rep.SekiOnly) != 1 {
		t.Fatalf("expected 1 legacy-only and 1 seki-only diff, got %+v", rep)
	}
}

func TestCompareZutrittDir(t *testing.T) {
	t.Parallel()

	terms := []timeaccess.Terminal{
		{Index: 257, Name: "Serverraum", Line: "A", Number: "A", Type: "Tuer", Active: true, AccessEnabled: true},
	}
	rules := []timeaccess.AccessRule{
		{RuleID: 1, GroupID: 12, GroupCode: "12", TerminalIdx: 257, FromHHMM: "00:00", ToHHMM: "23:59", DayMask: "1111111"},
	}

	generated := timeaccess.BuildZutrittFiles(rules, terms)
	tmp := t.TempDir()
	for idx, payload := range generated {
		p := filepath.Join(tmp, "ZUTRITT.257")
		_ = idx
		if err := os.WriteFile(p, payload, 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	}

	perFile, err := compareZutrittDir(tmp, rules, terms)
	if err != nil {
		t.Fatalf("compareZutrittDir: %v", err)
	}
	rep, ok := perFile["ZUTRITT.257"]
	if !ok {
		t.Fatalf("expected ZUTRITT.257 report, got %+v", perFile)
	}
	// 1x >3p + 4x >3L + 1x >9 = 6 lines.
	if len(rep.LegacyOnly) != 0 || len(rep.SekiOnly) != 0 || rep.Matched != 6 {
		t.Fatalf("expected exact 6-line match for ZUTRITT.257, got %+v", rep)
	}
}

func TestReplayBookingFiles(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	bookingFile := filepath.Join(tmp, "stream01.booking")
	content := strings.Join([]string{
		"2026-12-21 08:15:00 CA0B112612210815002001>?600113",
		"A@0A012612210816002001>?600113",
		"CA0B11261111X749002001>?600647 ",
		"@D0b01261222B307002001>?600151 ",
		"A* sb3261112005927192.0.2.102",
		"A* sa3261112010047192.0.2.102",
		"@@0SV1261221081766100",
	}, "\r\n") + "\r\n"
	if err := os.WriteFile(bookingFile, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	rep, err := replayBookingFiles([]string{bookingFile}, timeaccess.DefaultBookingLayout(), time.UTC)
	if err != nil {
		t.Fatalf("replayBookingFiles: %v", err)
	}
	if rep.Files != 1 || rep.TotalLines != 7 || rep.TimeCount != 2 || rep.AccessCount != 1 || rep.StatusCount != 4 || len(rep.ErrorLines) != 0 {
		t.Fatalf("unexpected booking replay report: %+v", rep)
	}
}

func TestCLI_DebugDiffSync_BookingsOffline(t *testing.T) {
	tmp := t.TempDir()
	bookingFile := filepath.Join(tmp, "bookings_20261221.dat")
	if err := os.WriteFile(bookingFile, []byte("@@0SV1261221081766100\r\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	out, _, err := execCLI(t, "debug", "diff-sync", "--bookings", bookingFile)
	if err != nil {
		t.Fatalf("debug diff-sync --bookings: err=%v out=%s", err, out)
	}
	if !strings.Contains(out, "Bookings Replay") || !strings.Contains(out, "PASS") {
		t.Fatalf("expected PASS in output, got: %s", out)
	}

	// Verify readBoundedFile enforces exact byte limits cleanly without Stat TOCTOU.
	exactPath := filepath.Join(tmp, "exact.dat")
	if err := os.WriteFile(exactPath, []byte("12345"), 0o600); err != nil {
		t.Fatalf("WriteFile exact: %v", err)
	}
	if raw, rerr := readBoundedFile(exactPath, 5); rerr != nil || string(raw) != "12345" {
		t.Fatalf("readBoundedFile(exact=5) = (%q, %v)", raw, rerr)
	}
	if _, rerr := readBoundedFile(exactPath, 4); rerr == nil || !strings.Contains(rerr.Error(), "exceeds limit") {
		t.Fatalf("expected limit error for 5B file with 4B cap, got %v", rerr)
	}
}
