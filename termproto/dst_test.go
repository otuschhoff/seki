package TermProto

import (
	"testing"
	"time"
)

func TestFormatDSTRecordMatchesLiveCapture(t *testing.T) {
	t.Parallel()
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("LoadLocation Europe/Berlin: %v", err)
	}

	// Exact capture timestamp: 2026-12-18 17:20 CET -> next transition 2027-03-28 02:00 (+0100).
	winterNow := time.Date(2026, 12, 18, 17, 20, 54, 0, berlin)

	// [660] AccessCtrl-9290 (DSTExtendedEnabled=N): capture.pcapng seq=15874.
	if got, want := FormatDSTRecord("@@", winterNow, berlin, false), "@@ >3E01032800"; got != want {
		t.Fatalf("legacy spring DST = %q, want %q", got, want)
	}

	// [666]/[751] AccessCtrl-AC3 / HR1 (DSTExtendedEnabled=Y): capture.pcapng seq=6001.
	if got, want := FormatDSTRecord("A@", winterNow, berlin, true), "A@ >3E010328000200+0100"; got != want {
		t.Fatalf("extended spring DST = %q, want %q", got, want)
	}

	// Summer timestamp: 2026-06-15 12:00 CEST -> next transition 2026-10-25 03:00 (-0100).
	summerNow := time.Date(2026, 6, 15, 12, 0, 0, 0, berlin)
	if got, want := FormatDSTRecord("CA", summerNow, berlin, true), "CA >3E011025000300-0100"; got != want {
		t.Fatalf("extended autumn DST = %q, want %q", got, want)
	}
	if got, want := FormatDSTRecord("@@", summerNow, berlin, false), "@@ >3E01102500"; got != want {
		t.Fatalf("legacy autumn DST = %q, want %q", got, want)
	}

	// Non-DST zone (UTC): uses the standard "----------+0000" sentinel.
	if got, want := FormatDSTRecord("CB", winterNow, time.UTC, true), "CB >3E01----------+0000"; got != want {
		t.Fatalf("non-DST extended = %q, want %q", got, want)
	}
	if got, want := FormatDSTRecord("@@", winterNow, time.UTC, false), "@@ >3E01----00"; got != want {
		t.Fatalf("non-DST legacy = %q, want %q", got, want)
	}
}
