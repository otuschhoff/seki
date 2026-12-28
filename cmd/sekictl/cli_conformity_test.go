package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/charset"
)

func TestBuildAuditConfigRequestValidation(t *testing.T) {
	t.Parallel()
	if _, err := buildAuditConfigRequest(auditConfigFlags{enable: true, disable: true}, false); err == nil {
		t.Fatal("expected error when both --enable and --disable set")
	}
	if _, err := buildAuditConfigRequest(auditConfigFlags{configEnable: true, configDisable: true}, false); err == nil {
		t.Fatal("expected error when both --config-enable and --config-disable set")
	}
	if _, err := buildAuditConfigRequest(auditConfigFlags{termEnable: true, termDisable: true}, false); err == nil {
		t.Fatal("expected error when both --terminal-enable and --terminal-disable set")
	}
	if _, err := buildAuditConfigRequest(auditConfigFlags{}, false); err == nil {
		t.Fatal("expected error when no flags specified")
	}
	req, err := buildAuditConfigRequest(auditConfigFlags{configEnable: true, termDisable: true, maxSize: "256MB"}, true)
	if err != nil {
		t.Fatalf("valid audit config request failed: %v", err)
	}
	if req.ConfigEnabled == nil || !*req.ConfigEnabled || req.TerminalEnabled == nil || *req.TerminalEnabled || req.MaxBytes == nil || *req.MaxBytes != 256*bytesPerMiB {
		t.Fatalf("unexpected AuditConfigRequest: %+v", req)
	}
}

func TestParseDSTExtendedFlagConformity(t *testing.T) {
	t.Parallel()
	if val, isSet, err := parseDSTExtendedFlag("auto"); err != nil || isSet || val {
		t.Fatalf("auto = (%v, %v, %v)", val, isSet, err)
	}
	if val, isSet, err := parseDSTExtendedFlag("true"); err != nil || !isSet || !val {
		t.Fatalf("true = (%v, %v, %v)", val, isSet, err)
	}
	if val, isSet, err := parseDSTExtendedFlag("no"); err != nil || !isSet || val {
		t.Fatalf("no = (%v, %v, %v)", val, isSet, err)
	}
	if _, _, err := parseDSTExtendedFlag("maybe"); err == nil {
		t.Fatal("expected error for invalid --dst-extended value")
	}
}

func TestFilterBadgeRowsAndReplayEncodings(t *testing.T) {
	t.Parallel()
	entries := []TimeAccess.BadgeDirectoryEntry{
		{BadgeID: "00113", CompanyID: 1, EmployeeNo: 42, DisplayName: "Alice", ADUsername: "alice", AccessGroup: "1", AccessGroupName: "Eng", Active: true},
		{BadgeID: "00402", CompanyID: 1, EmployeeNo: 43, DisplayName: "Bob", ADUsername: "", AccessGroup: "2", AccessGroupName: "Ops", Active: true},
		{BadgeID: "0", CompanyID: 1, EmployeeNo: 44, DisplayName: "NoBadge", Active: false},
	}
	rows := filterBadgeRows(entries, badgeFilterOpts{})
	if len(rows) != 2 {
		t.Fatalf("default filter returned %d rows, want 2", len(rows))
	}
	rows = filterBadgeRows(entries, badgeFilterOpts{badge: "113", search: "eng", group: "1", activeOnly: true})
	if len(rows) != 1 {
		t.Fatalf("narrowed filter returned %d rows, want 1", len(rows))
	}

	// Verify replayBookingFiles handles UTF-8 BOM and UTF-16LE BOM files cleanly.
	dir := t.TempDir()
	line := "CC0B112612210608002001>?600005\r\n"
	utf8Path := filepath.Join(dir, "utf8.dat")
	utf16Path := filepath.Join(dir, "utf16.dat")
	if err := os.WriteFile(utf8Path, append([]byte{0xEF, 0xBB, 0xBF}, []byte(line)...), 0o600); err != nil {
		t.Fatalf("write utf8.dat: %v", err)
	}
	if err := os.WriteFile(utf16Path, charset.EncodeUTF16LEWithBOM(line), 0o600); err != nil {
		t.Fatalf("write utf16.dat: %v", err)
	}
	rep, err := replayBookingFiles([]string{utf8Path, utf16Path}, TimeAccess.DefaultBookingLayout(), time.UTC)
	if err != nil {
		t.Fatalf("replayBookingFiles: %v", err)
	}
	if rep.Files != 2 || rep.TimeCount != 2 || len(rep.ErrorLines) != 0 {
		t.Fatalf("unexpected booking replay report: %+v", rep)
	}
}
