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
