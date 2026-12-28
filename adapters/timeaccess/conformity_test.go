package timeaccess

import (
	"strings"
	"testing"
	"time"
)

func TestParseBookingWireConformity(t *testing.T) {
	t.Parallel()
	layout := DefaultBookingLayout()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("LoadLocation: %v", err)
	}

	cases := []struct {
		name      string
		raw       string
		wantKind  BookingKind
		wantCode  string
		wantBadge string
		wantErrB  string
		wantTime  string
	}{
		{
			name:      "30-byte live B1 time booking",
			raw:       "CC0B112612210608002001>?600005",
			wantKind:  BookingKindTime,
			wantCode:  "B1",
			wantBadge: "00005",
			wantErrB:  "0",
			wantTime:  "2026-12-21 06:08",
		},
		{
			name:      "30-byte live B2 time booking",
			raw:       "CB0B212612211742002001>?600368",
			wantKind:  BookingKindTime,
			wantCode:  "B2",
			wantBadge: "00368",
			wantErrB:  "0",
			wantTime:  "2026-12-21 17:42",
		},
		{
			name:      "5-digit badge >= 10000 must not lose leading digit",
			raw:       "CC0B112612210815002001>?612345",
			wantKind:  BookingKindTime,
			wantCode:  "B1",
			wantBadge: "12345",
			wantErrB:  "0",
			wantTime:  "2026-12-21 08:15",
		},
		{
			name:      "30-byte live A0 granted door access",
			raw:       "@D0A012612210601002001>?600294",
			wantKind:  BookingKindAccess,
			wantCode:  "A0",
			wantBadge: "00294",
			wantErrB:  "0",
			wantTime:  "2026-12-21 06:01",
		},
		{
			name:      "30-byte live A0 denied door access (ErrorByte='9')",
			raw:       "@D0A012612210559902001>?600294",
			wantKind:  BookingKindAccess,
			wantCode:  "A0",
			wantBadge: "00294",
			wantErrB:  "9",
			wantTime:  "2026-12-21 05:59",
		},
		{
			name:      "31-byte archived line with trailing space after normalization",
			raw:       NormalizeArchivedBooking("AJ0A01261202X70320200260800535 "),
			wantKind:  BookingKindAccess,
			wantCode:  "A0",
			wantBadge: "00535",
			wantErrB:  "2",
			wantTime:  "2026-12-02 07:03",
		},
		{
			name:     "lowercase b0 door-contact feedback classified as status",
			raw:      "@D0b012612210601002001>?600294",
			wantKind: BookingKindStatus,
			wantCode: "b0",
		},
		{
			name:     "wildcard controller offline status (A* sb) classified as status",
			raw:      "A* sb3261112005927192.0.2.102",
			wantKind: BookingKindStatus,
		},
		{
			name:     "wildcard controller online status (A* sa) classified as status",
			raw:      "A* sa3261112010047192.0.2.102",
			wantKind: BookingKindStatus,
		},
		{
			name:     "firmware version status (0SV1) classified as status",
			raw:      "@@0SV12612210403660-00-X-0012702                    ",
			wantKind: BookingKindStatus,
		},
		{
			name:     "DST readback (>3E) classified as status",
			raw:      "@@0>3E01032800",
			wantKind: BookingKindStatus,
			wantCode: ">3",
		},
		{
			name:     "parameter commit echo (>9) classified as status",
			raw:      "@@0>9",
			wantKind: BookingKindStatus,
			wantCode: ">9",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseBooking(tc.raw, layout, loc)
			if err != nil {
				t.Fatalf("ParseBooking(%q) unexpected err: %v", tc.raw, err)
			}
			if got.Kind != tc.wantKind {
				t.Fatalf("Kind = %q, want %q (full=%+v)", got.Kind, tc.wantKind, got)
			}
			if tc.wantCode != "" && got.Code != tc.wantCode {
				t.Fatalf("Code = %q, want %q", got.Code, tc.wantCode)
			}
			if tc.wantBadge != "" && got.BadgeID != tc.wantBadge {
				t.Fatalf("BadgeID = %q, want %q", got.BadgeID, tc.wantBadge)
			}
			if tc.wantErrB != "" && got.ErrorByte != tc.wantErrB {
				t.Fatalf("ErrorByte = %q, want %q", got.ErrorByte, tc.wantErrB)
			}
			if tc.wantTime != "" && got.Timestamp.Format("2006-01-02 15:04") != tc.wantTime {
				t.Fatalf("Timestamp = %q, want %q", got.Timestamp.Format("2006-01-02 15:04"), tc.wantTime)
			}
		})
	}
}

func TestNormalizeArchivedBookingConformity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{"CA0B11261111X749002001>?600647 ", "CA0B112611110749002001>?600647 "},
		{"CB0B11261222Y307002001>?600151 ", "CB0B112612221307002001>?600151 "},
		{"AD0A01261110Z328002001>?600025 ", "AD0A012611102328002001>?600025 "},
		{"@D0b01261118A629002001>?600304 ", "@D0b012611180629002001>?600304 "},
		{"@D0b01261222B307002001>?600151 ", "@D0b012612221307002001>?600151 "},
		{"@G0b01261208C045002001>?600025 ", "@G0b012612082045002001>?600025 "},
		// Already numeric live frame is returned unchanged.
		{"CC0B112612210608002001>?600005", "CC0B112612210608002001>?600005"},
		// Short or non-timestamp diagnostic line is untouched.
		{"@@0>9", "@@0>9"},
		{"@@0>3E01032800", "@@0>3E01032800"},
	}
	for _, tc := range cases {
		if got := NormalizeArchivedBooking(tc.in); got != tc.want {
			t.Errorf("NormalizeArchivedBooking(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAccessProfileBitmaskConformity(t *testing.T) {
	t.Parallel()

	weekdayCases := []struct {
		day     string
		special string
		want    string
	}{
		{"1111111", "100000000", "FF"}, // Mon-Sun + Holiday
		{"1111111", "000000000", "FE"}, // Mon-Sun without Holiday
		{"1111100", "000000000", "F8"}, // Mon-Fri
		{"1111100", "010000000", "F8"}, // Mon-Fri (ZUS2 belongs in flags, not weekday byte)
		{"0000000", "000000000", "00"}, // Disabled schedule
		{"1000000", "000000000", "80"}, // Monday only
		{"0000001", "000000000", "02"}, // Sunday only
		{"0000000", "100000000", "01"}, // Holiday only
	}
	for _, tc := range weekdayCases {
		if got := EncodeWeekdayHolidayHex(tc.day, tc.special); got != tc.want {
			t.Errorf("EncodeWeekdayHolidayHex(%q, %q) = %q, want %q", tc.day, tc.special, got, tc.want)
		}
	}

	flagsCases := []struct {
		special string
		want    string
	}{
		{"", "0000"},
		{"000000000", "0000"},
		{"100000000", "0000"}, // ZUS1 is bit 0 of weekday byte, not flags
		{"010000000", "8000"}, // ZUS2 -> bit 7 of flags byte
		{"000000001", "0100"}, // ZUS9 -> bit 0 of flags byte
		{"011111111", "FF00"}, // ZUS2..ZUS9 all set
	}
	for _, tc := range flagsCases {
		if got := EncodeSpecialFlagsHex(tc.special); got != tc.want {
			t.Errorf("EncodeSpecialFlagsHex(%q) = %q, want %q", tc.special, got, tc.want)
		}
	}

	doorCases := []struct {
		sub  string
		want string
	}{
		{"", "0000"},
		{"0000000000000000", "0000"},
		{"1111001000000000", "004F"}, // doors 1,2,3,4,7
		{"1001001000000000", "0049"}, // doors 1,4,7
		{"0001001000000000", "0048"}, // doors 4,7
		{"0011010001001100", "322C"}, // doors 3,4,6,10,13,14
		{"1111011111001100", "33EF"}, // doors 1..4,6..10,13,14
		{"1111111111111110", "7FFF"}, // doors 1..15
		{"1111111111111111", "FFFF"}, // doors 1..16
	}
	for _, tc := range doorCases {
		if got := EncodeDoorBitmaskHex(tc.sub); got != tc.want {
			t.Errorf("EncodeDoorBitmaskHex(%q) = %q, want %q", tc.sub, got, tc.want)
		}
	}

	// Verify exact 134-char >3p wire golden record.
	rule := AccessRule{
		GroupCode:   "20",
		FromHHMM:    "06:00",
		ToHHMM:      "21:00",
		DayMask:     "1111100",
		SpecialMask: "010000000",
		SubReader:   "0011010000001000", // 0x102C
	}
	got := FormatAccessProfileRecord("A@", rule)
	want := "A@ >3p2006002100F88000102C" + strings.Repeat("0", 108)
	if len(got) != 134 || got != want {
		t.Fatalf("FormatAccessProfileRecord len=%d\n got: %q\nwant: %q", len(got), got, want)
	}
}

func TestReaderLabelAndListConformity(t *testing.T) {
	t.Parallel()
	// Verify slots 1..16 map to '1'..'8','A'..'H' (explicitly skipping '9') and are 42 chars.
	wantSlots := "12345678ABCDEFGH"
	for slot := 1; slot <= 16; slot++ {
		rec := FormatReaderLabelRecord("A@", slot, "Serverraum (1. Tuer)", true)
		if len([]rune(rec)) != 42 {
			t.Fatalf("slot %d rune len = %d, want 42: %q", slot, len([]rune(rec)), rec)
		}
		if rec[7] != wantSlots[slot-1] {
			t.Fatalf("slot %d char = %q, want %q", slot, rec[7], wantSlots[slot-1])
		}
	}
	// Verify multi-byte UTF-8 label pads by rune width (20 runes) rather than byte length.
	umlaut := FormatReaderLabelRecord("A@", 5, "Rezeption 2. Tür", true)
	if want := "A@ >3lk505000000000000Rezeption 2. Tür    "; umlaut != want {
		t.Fatalf("umlaut label mismatch:\n got: %q\nwant: %q", umlaut, want)
	}
	// Verify unused slot format.
	unused := FormatReaderLabelRecord("@@", 9, "", false)
	if want := "@@ >3lkA00000000000000Raumnummer-------XXX"; unused != want {
		t.Fatalf("unused slot mismatch:\n got: %q\nwant: %q", unused, want)
	}
	// Verify 4 reader-list lines.
	lists := FormatReaderListRecords("@@")
	if len(lists) != 4 || lists[0] != "@@ >3L0100000-00000-00000-00000-00000-00000-00000-00000-" || lists[3] != "@@ >3L0400000-00000-00000-00000-00000-00000-00000-00000-" {
		t.Fatalf("unexpected reader-list records: %#v", lists)
	}
}

func TestBuildAccessRuleBatchesMasterAndSubReaders(t *testing.T) {
	t.Parallel()
	terms := []Terminal{
		{Index: 0, Name: "Master-0", Line: "@", Number: "@", Type: "9290", Active: true, MasterRecords: true, AccessEnabled: true, Com: "Netz"},
		{Index: 1, Name: "Door 1", Line: "@", Number: "A", Type: "9120/9290", Active: true, MasterRecords: true, AccessEnabled: true, Com: "COM0", GroupMembers: "1"},
		{Index: 2, Name: "Door 2", Line: "@", Number: "B", Type: "9120/9290", Active: true, MasterRecords: true, AccessEnabled: true, Com: "COM0", GroupMembers: "2"},
		{Index: 769, Name: "Clock-1", Line: "C", Number: "A", Type: "9340BN", Active: true, MasterRecords: true, AccessEnabled: false, Com: "Netz"},
		{Index: 6679, Name: "Group-All", Line: "Z", Number: "W", Type: "Gruppe", Active: true, Com: "", GroupMembers: "0,1,2,769"},
	}
	rules := []AccessRule{
		{GroupID: 1, GroupCode: "1", TerminalIdx: allTerminalsIndex, FromHHMM: "00:00", ToHHMM: "23:59", DayMask: "1111111", SpecialMask: "100000000", SubReader: "1111111111111110"},
		{GroupID: 9, GroupCode: "10", TerminalIdx: 0, FromHHMM: "00:00", ToHHMM: "23:59", DayMask: "1111111", SpecialMask: "100000000", SubReader: "1100000000000000"},
	}

	byAddr := BuildAccessRuleBatches(rules, terms)
	if len(byAddr) != 1 {
		t.Fatalf("expected only master controller @@ (no COM0 sub-doors, no ZE-only clock, no Gruppe), got keys: %v", byAddr)
	}
	recs := byAddr["@@"]
	// 2x >3p + 1x >3p99 clear sentinel + 16x >3lk + 4x >3L + 1x >9 = 24 records.
	if len(recs) != 24 {
		t.Fatalf("expected 24 records for multi-reader controller @@, got %d", len(recs))
	}
	if recs[0] != "@@ >3p0100002359FF00007FFF"+strings.Repeat("0", 108) {
		t.Fatalf("unexpected rule 0: %q", recs[0])
	}
	if recs[1] != "@@ >3p1000002359FF00000003"+strings.Repeat("0", 108) {
		t.Fatalf("unexpected rule 1: %q", recs[1])
	}
	if recs[2] != "@@ >3p99"+strings.Repeat("0", 126) {
		t.Fatalf("unexpected clear profile 99 sentinel: %q", recs[2])
	}
	if recs[3] != "@@ >3lk101000000000000Door 1              " {
		t.Fatalf("unexpected slot 1 label: %q", recs[3])
	}
	if recs[5] != "@@ >3lk300000000000000Raumnummer-------XXX" {
		t.Fatalf("unexpected unused slot 3 label: %q", recs[5])
	}
	if recs[len(recs)-1] != "@@ >9" {
		t.Fatalf("expected trailing @@ >9, got %q", recs[len(recs)-1])
	}
}

func TestBuildMasterRecordBatchesConformity(t *testing.T) {
	t.Parallel()
	terms := []Terminal{
		{Index: 0, Name: "AC-0000", Line: "@", Number: "@", Type: "9290", Active: true, MasterRecords: true, AccessEnabled: true, Com: "Netz"},
		{Index: 1, Name: "Sub-Door-1", Line: "@", Number: "A", Type: "9120/9290", Active: true, MasterRecords: true, AccessEnabled: true, Com: "COM0", GroupMembers: "1"},
		{Index: 512, Name: "Clock-9340", Line: "B", Number: "@", Type: "9340", Active: true, MasterRecords: true, Com: "Netz"},
		{Index: 769, Name: "Clock-HR1", Line: "C", Number: "A", Type: "9340BN", Active: true, MasterRecords: true, Com: "Netz"},
		{Index: 1281, Name: "Clock-WIDE", Line: "E", Number: "A", Type: "WIDE-TERM", Active: true, MasterRecords: true, Com: "Netz"},
		{Index: 1026, Name: "NoMasterFlag", Line: "D", Number: "B", Type: "9290", Active: true, MasterRecords: false, AccessEnabled: true, Com: "Netz"},
		{Index: 6679, Name: "Site-DE", Line: "Z", Number: "W", Type: "Gruppe", Active: true, GroupMembers: "0,769"},
	}
	emps := []Employee{
		{CompanyID: 1, EmployeeNo: 52, BadgeID: "113", DisplayName: "Alice Example", AccessGroup: "10", TerminalGroupID: 6679, HasTariff: true, Active: true},
		{CompanyID: 1, EmployeeNo: 53, BadgeID: "12345", DisplayName: "Bob Example", AccessGroup: "20", TerminalGroupID: 0, HasTariff: false, Active: true},
		{CompanyID: 1, EmployeeNo: 107, BadgeID: "402", AccessGroup: "40", Active: false, DeletedBadge: true},
		{CompanyID: 1, EmployeeNo: 999, BadgeID: "0", Active: true}, // unassigned badge skipped
	}

	byAddr, err := BuildMasterRecordBatches(emps, terms)
	if err != nil {
		t.Fatalf("BuildMasterRecordBatches: %v", err)
	}
	// Exactly the 4 network master controllers with MasterRecords=true: @@, B@, CA, EA.
	if len(byAddr) != 4 {
		t.Fatalf("expected 4 master controllers, got %d: %v", len(byAddr), byAddr)
	}
	if _, hasSub := byAddr["@A"]; hasSub {
		t.Fatal("COM0 sub-reader @A must not receive separate master record batch")
	}
	if _, hasNoMaster := byAddr["DB"]; hasNoMaster {
		t.Fatal("MasterRecords=false controller DB must not receive master record batch")
	}

	// Verify 9290 (@@): Alice Y0 (group 10, 7-digit badge), Bob Y0 (5-digit badge padded to 7), 402 Y1 (7-digit), Y9.
	aa := byAddr["@@"]
	if len(aa) != 4 ||
		aa[0] != "@@ Y0000011300410FFFFFFFF00    0:00     0.0    0:00    0:00000000000" ||
		aa[1] != "@@ Y0001234500420FFFFFFFF00    0:00     0.0    0:00    0:00000000000" ||
		aa[2] != "@@ Y10000402" ||
		aa[3] != "@@ Y9" {
		t.Fatalf("unexpected @@ master batch:\n%s", strings.Join(aa, "\n"))
	}

	// Verify 9340BN (CA): Alice has HasTariff=true -> "014", Bob has HasTariff=false -> "004", both 174 chars.
	ca := byAddr["CA"]
	if len(ca) != 4 || len(ca[0]) != 174 || !strings.HasPrefix(ca[0], "CA Y0000011301400FFFF00") ||
		len(ca[1]) != 174 || !strings.HasPrefix(ca[1], "CA Y0001234500400FFFF00") ||
		ca[2] != "CA Y10000402" {
		t.Fatalf("unexpected CA (9340BN) master batch: len0=%d pfx0=%q len1=%d pfx1=%q", len(ca[0]), ca[0][:24], len(ca[1]), ca[1][:24])
	}

	// Verify PETERMINAL group routing: Alice (Site-DE = 0,769) must get Y1 revoke on B@ (512) and EA (1281).
	bAt := byAddr["B@"]
	if len(bAt) != 4 || bAt[0] != "B@ Y10000113" {
		t.Fatalf("expected Alice revoked on B@ outside her PETERMINAL group, got %#v", bAt)
	}
	if len(bAt[1]) != 55 || !strings.HasPrefix(bAt[1], "B@ Y0001234500400FFFF00") {
		t.Fatalf("unexpected B@ (9340) Y0 record: %q (len=%d)", bAt[1], len(bAt[1]))
	}
	ea := byAddr["EA"]
	if len(ea) != 4 || ea[0] != "EA Y10000113" {
		t.Fatalf("expected Alice revoked on EA outside her PETERMINAL group, got %#v", ea)
	}
	if len(ea[1]) != 175 || !strings.Contains(ea[1], "Bob Example") {
		t.Fatalf("unexpected EA (WIDE-TERM) Y0 record: %q (len=%d)", ea[1], len(ea[1]))
	}
}

func TestParseBookingRejectsInvalidCalendarTimestampsAndConfigBounds(t *testing.T) {
	t.Parallel()

	layout := DefaultBookingLayout()
	// Valid leap day (2024-02-29) succeeds.
	if _, err := ParseBooking("@@0B112402290830002001>?600113", layout, time.UTC); err != nil {
		t.Fatalf("expected valid leap day booking to parse, got %v", err)
	}
	// Invalid months, days, hours, minutes, and impossible calendar dates (Feb 30, Feb 29 non-leap, Apr 31) fail closed.
	badTimestamps := []struct {
		name string
		rec  string
	}{
		{"month 00", "@@0B112600150830002001>?600113"},
		{"month 13", "@@0B112613150830002001>?600113"},
		{"day 00", "@@0B112612000830002001>?600113"},
		{"day 32", "@@0B112612320830002001>?600113"},
		{"hour 24", "@@0B112612152430002001>?600113"},
		{"minute 60", "@@0B112612150860002001>?600113"},
		{"Feb 30 rollover", "@@0B112602300830002001>?600113"},
		{"Feb 29 non-leap year", "@@0B112602290830002001>?600113"},
		{"Apr 31 rollover", "@@0B112604310830002001>?600113"},
		{"negative month", "@@0B1126-1150830002001>?600113"},
	}
	for _, tc := range badTimestamps {
		if got, err := ParseBooking(tc.rec, layout, time.UTC); err == nil {
			t.Errorf("%s: ParseBooking(%q) unexpectedly succeeded with ts=%v", tc.name, tc.rec, got.Timestamp)
		}
	}

	// Config.Validate rejects NUL/CR/LF in audit_file_prefix and negative buffer_replay_interval.
	for _, badPfx := range []string{"bad\x00pfx", "bad\npfx", "bad\rpfx", "../escape", "sub/dir"} {
		cfg := DefaultConfig(ModeInMemory)
		cfg.AuditFilePrefix = badPfx
		if err := cfg.Validate(); err == nil {
			t.Errorf("expected Validate() to reject audit_file_prefix=%q", badPfx)
		}
	}
	negBufCfg := DefaultConfig(ModeInMemory)
	negBufCfg.BufferReplayInterval = -1
	if err := negBufCfg.Validate(); err == nil {
		t.Fatal("expected Validate() to reject negative buffer_replay_interval")
	}
}
