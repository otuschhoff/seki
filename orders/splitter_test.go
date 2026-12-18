package orders

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestSplitReader(t *testing.T) {
	t.Parallel()
	input := strings.Join([]string{
		"000-00",
		"@@ Y0000011300410FFFFFFFF00",
		"A@ Y0000011300410FFFFFFFF00",
		"@@ Y10000402",
		"CA >3p0100002359FF00007FFF",
		"",
	}, "\r\n")

	res, err := SplitReader(strings.NewReader(input))
	if err != nil {
		t.Fatalf("SplitReader error: %v", err)
	}
	if res.Skipped != 1 || !res.HasResetHeader {
		t.Fatalf("Skipped=%d HasResetHeader=%v, want 1 / true", res.Skipped, res.HasResetHeader)
	}
	if len(res.ByAddress["@@"]) != 2 {
		t.Fatalf("@@ count=%d, want 2", len(res.ByAddress["@@"]))
	}
	if len(res.ByAddress["A@"]) != 1 || len(res.ByAddress["CA"]) != 1 {
		t.Fatalf("unexpected split map: %#v", res.ByAddress)
	}
}

func encodeUTF16LEWithBOM(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	out := make([]byte, 2+len(u16)*2)
	out[0] = 0xFF
	out[1] = 0xFE
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(out[2+2*i:4+2*i], v)
	}
	return out
}

func TestSplitReaderUTF16LEAndAuditUTF16BE(t *testing.T) {
	t.Parallel()
	raw := encodeUTF16LEWithBOM("000-00\r\n@@ >9\r\n")
	res, err := SplitReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("SplitReader UTF-16 LE error: %v", err)
	}
	if !res.HasResetHeader {
		t.Fatal("expected HasResetHeader=true for PARA.rec")
	}
	if got := res.ByAddress["@@"]; len(got) != 1 || got[0] != "@@ >9" {
		t.Fatalf("unexpected UTF-16 LE records: %#v", got)
	}

	dir := t.TempDir()
	if err := WriteAuditFiles(dir, "parameterDown", res.ByAddress); err != nil {
		t.Fatalf("WriteAuditFiles: %v", err)
	}
	auditPath := filepath.Join(dir, "terminal0000.parameterDown")
	auditBytes, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit file: %v", err)
	}
	if len(auditBytes) < 2 || auditBytes[0] != 0xFE || auditBytes[1] != 0xFF {
		t.Fatalf("expected UTF-16 BE BOM (FE FF), got %x", auditBytes[:min(4, len(auditBytes))])
	}
	roundTrip, err := SplitFile(auditPath)
	if err != nil {
		t.Fatalf("SplitFile on UTF-16 BE audit file: %v", err)
	}
	if got := roundTrip.ByAddress["@@"]; len(got) != 1 || got[0] != "@@ >9" {
		t.Fatalf("audit round-trip mismatch: %#v", got)
	}
}
