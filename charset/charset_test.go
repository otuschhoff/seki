package charset

import "testing"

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
