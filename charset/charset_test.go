package charset

import (
	"bufio"
	"bytes"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		enc  Encoding
		in   string
	}{
		{"iso-ascii", ISO88591, "@@ Y00000113"},
		{"iso-german", ISO88591, "SiteB Süd Straße ÄÖÜ"},
		{"din66003", DIN66003, "SiteB Süd Straße ÄÖÜ"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw := Encode(tc.in, tc.enc)
			got := Decode(raw, tc.enc)
			if got != tc.in {
				t.Fatalf("round-trip mismatch: got %q, want %q (raw=%x)", got, tc.in, raw)
			}
		})
	}
}

func TestUTF16BERoundTrip(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"", "<ACK>\r\n", "@@ B100001\r\n", "SiteB Süd Straße ÄÖÜß"} {
		enc := EncodeUTF16BE(in)
		if got := DecodeUTF16BE(enc); got != in {
			t.Fatalf("UTF-16BE round-trip mismatch: got %q, want %q (raw=%x)", got, in, enc)
		}
		// Verify optional UTF-16BE BOM (0xFE 0xFF) is stripped cleanly.
		withBOM := append([]byte{0xFE, 0xFF}, enc...)
		if got := DecodeUTF16BE(withBOM); got != in {
			t.Fatalf("UTF-16BE BOM decode mismatch: got %q, want %q", got, in)
		}
	}
}

func TestUTF16LERoundTrip(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"", "000-00\r\n@@ >9\r\n", "SiteB Süd Straße ÄÖÜß"} {
		enc := EncodeUTF16LEWithBOM(in)
		if len(enc) < 2 || enc[0] != 0xFF || enc[1] != 0xFE {
			t.Fatalf("expected UTF-16LE BOM, got %x", enc)
		}
		if got := DecodeUTF16LE(enc); got != in {
			t.Fatalf("UTF-16LE round-trip mismatch: got %q, want %q", got, in)
		}
	}
}

func TestReadUTF16BELine(t *testing.T) {
	t.Parallel()

	// Oversized line without newline must fail.
	oversized := bytes.Repeat([]byte{0x00, 'A'}, 40)
	if _, err := ReadUTF16BELine(bufio.NewReader(bytes.NewReader(oversized)), 64, 4, nil); err == nil {
		t.Fatal("expected error for oversized UTF-16BE line")
	}

	// Excessive leading NUL padding must fail.
	nulFlood := bytes.Repeat([]byte{0x00, 0x00}, 6)
	if _, err := ReadUTF16BELine(bufio.NewReader(bytes.NewReader(nulFlood)), 64, 4, nil); err == nil {
		t.Fatal("expected error for excessive leading NULs")
	}

	// Normal line with 1 leading NUL and scratch buffer reuse succeeds.
	var scratch []byte
	valid := append([]byte{0x00, 0x00}, EncodeUTF16BE("OK\r\n")...)
	line, err := ReadUTF16BELine(bufio.NewReader(bytes.NewReader(valid)), 64, 4, &scratch)
	if err != nil || line != "OK\r\n" {
		t.Fatalf("unexpected valid line result: %q err=%v", line, err)
	}
}
