package orders

import (
	"strings"
	"testing"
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
	if res.Skipped != 1 {
		t.Fatalf("Skipped=%d, want 1 (000-00 header)", res.Skipped)
	}
	if len(res.ByAddress["@@"]) != 2 {
		t.Fatalf("@@ count=%d, want 2", len(res.ByAddress["@@"]))
	}
	if len(res.ByAddress["A@"]) != 1 || len(res.ByAddress["CA"]) != 1 {
		t.Fatalf("unexpected split map: %#v", res.ByAddress)
	}
}
