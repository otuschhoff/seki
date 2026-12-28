package TimeAccess

import (
	"testing"
	"time"
)

func FuzzParseBookingAndNormalizeArchive(f *testing.F) {
	f.Add("@@0B11261218083000200100113")
	f.Add("AA0A00261221081500000000010042")
	f.Add("AA0A01261221081500000000010042")
	f.Add("A@0b00261221081500000000000000")
	f.Add("A* sa0001")
	f.Add("@@0SV12612210403660-00-X-001")
	f.Add("AA0A00261221X81500000000010042")
	f.Add("")

	layout := DefaultBookingLayout()

	f.Fuzz(func(t *testing.T, raw string) {
		norm := NormalizeArchivedBooking(raw)
		if _, err := ParseBooking(raw, layout, time.UTC); err == nil {
			// Also ensure normalized form parses cleanly without panicking.
			_, _ = ParseBooking(norm, layout, time.UTC)
		}
		if len(norm) > len(raw) {
			t.Fatalf("NormalizeArchivedBooking grew byte length: %d -> %d", len(raw), len(norm))
		}
		if again := NormalizeArchivedBooking(norm); again != norm {
			t.Fatalf("NormalizeArchivedBooking not idempotent: %q -> %q", norm, again)
		}
	})
}
