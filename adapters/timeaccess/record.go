package timeaccess

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/termproto"
)

// BookingKind classifies a parsed terminal swipe.
type BookingKind string

const (
	// BookingKindTime classifies time-attendance swipes (B0..B6/BA/BB -> BUCHUNGSDATEI).
	BookingKindTime BookingKind = "time"
	// BookingKindAccess classifies door access swipes (A0/a0 -> ZUTRITTSDATEN).
	BookingKindAccess BookingKind = "access"
	// BookingKindStatus classifies non-booking status/feedback records (SV1, >3E, >9, b0, etc.).
	BookingKindStatus BookingKind = "status"

	// allTerminalsIndex is TimeAccess's sentinel ZUTERMINAL value meaning "all access-enabled terminals".
	allTerminalsIndex     = 32123
	termprotoGIDStride    = 256
	termprotoFileHeader   = "000-00"
	badgePadWidth         = 7 // 7-digit master-record badge field (MasterRecordIDLength=7)
	groupPadWidth         = 2
	defaultFromHHMM       = "0000"
	defaultToHHMM         = "2359"
	defaultDayMask        = "1111111"
	daysPerWeek           = 7
	specialFlagBits       = 8
	profileRecordLen      = 134
	profileZeroPadLen     = 108 // trailing zero padding after door bitmask in 134-char >3p records
	clearProfile99PadLen  = 126 // trailing zero padding for cleared profile 99 sentinel ("<addr> >3p99" + 126x'0')
	readerSlotCount       = 16
	readerLabelRecordLen  = 42
	readerLabelWidth      = 20
	unusedReaderLabel     = "Raumnummer-------XXX"
	readerSlotChars       = "12345678ABCDEFGH" // slots 1..8 use '1'..'8'; slots 9..16 use 'A'..'H' (no '9')
	hr1ZeroPadLen         = 71                 // 55-char header/balances + 71 zeros + 48-char trailing balances = 174 chars
	wideNameWidth         = 55                 // 71-char prefix + 55-char name + 49-char trailing balances = 175 chars
	archivedHourIdx       = 12                 // 0-based index of hour-tens char in 30/31-char bookings_*.dat archive lines
	archivedMinTimestampL = 16

	// 1-based fixed-width default booking field positions/lengths.
	defaultTerminalPos  = 1
	defaultTerminalLen  = 2
	defaultOnlineKzPos  = 3
	defaultBuchkzPos    = 4
	defaultBuchkzLen    = 2
	defaultYearPos      = 7
	defaultYearLen      = 2
	defaultMonthPos     = 9
	defaultDayPos       = 11
	defaultHourPos      = 13
	defaultMinutePos    = 15
	defaultErrorBytePos = 17
	defaultCompanyPos   = 18
	defaultCompanyLen   = 7
	defaultBadgePos     = 26
	defaultBadgeLen     = 5
	minBookingRecordLen = 4
	twoDigitFieldLen    = 2
	centuryOffset       = 2000
)

// BookingLayout defines 1-based fixed-width field positions matching TimeAccess's
// SQL EINSTELLUNGEN section "TerminalDefinition".
type BookingLayout struct {
	TerminalPos    int      `json:"terminal_pos"`    // default 1
	TerminalLen    int      `json:"terminal_len"`    // default 2
	OnlineKzPos    int      `json:"online_kz_pos"`   // default 3
	BuchkzPos      int      `json:"buchkz_pos"`      // default 4
	BuchkzLen      int      `json:"buchkz_len"`      // default 2
	YearPos        int      `json:"year_pos"`        // default 7
	YearLen        int      `json:"year_len"`        // default 2
	MonthPos       int      `json:"month_pos"`       // default 9
	DayPos         int      `json:"day_pos"`         // default 11
	HourPos        int      `json:"hour_pos"`        // default 13
	MinutePos      int      `json:"minute_pos"`      // default 15
	ErrorBytePos   int      `json:"error_byte_pos"`  // default 17
	CompanyPos     int      `json:"company_pos"`     // default 18
	CompanyLen     int      `json:"company_len"`     // default 7
	BadgePos       int      `json:"badge_pos"`       // default 26
	BadgeLen       int      `json:"badge_len"`       // default 5
	AccessCodes    []string `json:"access_codes"`    // default ["A0", "a0"]
	TimeCodes      []string `json:"time_codes"`      // default ["B0","B1","B2","B3","B4","B5","B6","BA","BB"]
	StatusPrefixes []string `json:"status_prefixes"` // e.g. ["0S"]
}

// DefaultBookingLayout returns the exact 1-based field positions verified from
// live 30-byte TermProto DataEight bookings (e.g. "CC0B112612210608002001>?600005").
//
// Field breakdown (1-based):
//   - 1..2:   2-byte TermProto address ("@@", "A@", "CA", "@D")
//   - 3:      online status flag ('0')
//   - 4..5:   2-char booking code ("A0"/"a0" access, "B0".."B6"/"BA"/"BB" time, "b0" door-contact feedback)
//   - 6:      sub-type / reader digit ('1')
//   - 7..16:  timestamp YYMMDDHHMM
//   - 17:     error/result byte ('0' = OK/granted; non-'0' such as '9'/'2'/'A' = denied/error)
//   - 18..24: 7-char company/card header field
//   - 25:     card version/segment digit
//   - 26..30: 5-digit badge ID (pos 26, len 5; avoids truncating 5-digit badges >= 10000)
func DefaultBookingLayout() BookingLayout {
	return BookingLayout{
		TerminalPos:    defaultTerminalPos,
		TerminalLen:    defaultTerminalLen,
		OnlineKzPos:    defaultOnlineKzPos,
		BuchkzPos:      defaultBuchkzPos,
		BuchkzLen:      defaultBuchkzLen,
		YearPos:        defaultYearPos,
		YearLen:        defaultYearLen,
		MonthPos:       defaultMonthPos,
		DayPos:         defaultDayPos,
		HourPos:        defaultHourPos,
		MinutePos:      defaultMinutePos,
		ErrorBytePos:   defaultErrorBytePos,
		CompanyPos:     defaultCompanyPos,
		CompanyLen:     defaultCompanyLen,
		BadgePos:       defaultBadgePos,
		BadgeLen:       defaultBadgeLen,
		AccessCodes:    []string{"A0", "a0"},
		TimeCodes:      []string{"B0", "B1", "B2", "B3", "B4", "B5", "B6", "BA", "BB"},
		StatusPrefixes: []string{"0S", " sa", " sb", " Sa", " Sb"},
	}
}

// NormalizeArchivedBooking reverses LegacyBridge's processed-archive hour-tens
// character shift in bookings_*.dat files so archived lines can be parsed by
// ParseBooking identically to live wire frames:
//   - Uppercase booking codes (A0, B0..B6, BA, BB): 'X'->'0', 'Y'->'1', 'Z'->'2'
//   - Lowercase/status codes (b0, sa, sb, X4, X5):  'A'->'0', 'B'->'1', 'C'->'2'
//
// Live UDP DataEight and TCP :3005 frames always carry plain ASCII digits at
// index 12 and are returned unchanged.
func NormalizeArchivedBooking(raw string) string {
	line := strings.TrimRight(raw, "\r\n\x00")
	if len(line) <= archivedHourIdx+1 {
		return line
	}
	var repl byte
	switch line[archivedHourIdx] {
	case 'X', 'A':
		repl = '0'
	case 'Y', 'B':
		repl = '1'
	case 'Z', 'C':
		repl = '2'
	default:
		return line
	}
	// Only normalize when surrounding YYMMDD (6..12) and hour-ones/minute (13..16) are digits.
	if len(line) < archivedMinTimestampL {
		return line
	}
	for _, idx := range []int{6, 7, 8, 9, 10, 11, 13, 14, 15} {
		if line[idx] < '0' || line[idx] > '9' {
			return line
		}
	}
	b := []byte(line)
	b[archivedHourIdx] = repl
	return string(b)
}

// ParsedBooking is a structured swipe parsed from a raw TermProto DataEight line.
type ParsedBooking struct {
	Kind        BookingKind
	Raw         string
	Terminal    string // 2-byte TermProto address (e.g. "@@", "A@", "CA")
	GID         int
	DID         int
	TerminalIdx int // TimeAccess TEINDEX = GID*256 + DID
	Code        string
	Timestamp   time.Time
	CompanyID   string
	BadgeID     string
	ErrorByte   string
}

// ParseBooking decodes a raw TermProto record line using layout.
// Status frames (e.g. "A@0SV1...") return Kind == BookingKindStatus with nil error.
func ParseBooking(raw string, layout BookingLayout, loc *time.Location) (ParsedBooking, error) {
	if loc == nil {
		loc = time.Local
	}
	line := strings.TrimRight(raw, "\r\n\x00")
	if len(line) < minBookingRecordLen {
		return ParsedBooking{}, fmt.Errorf("booking record too short (%d bytes): %q", len(line), line)
	}
	for _, pfx := range layout.StatusPrefixes {
		if len(line) >= termproto.AddrLen+len(pfx) && line[termproto.AddrLen:termproto.AddrLen+len(pfx)] == pfx {
			return ParsedBooking{Kind: BookingKindStatus, Raw: line, Terminal: line[:termproto.AddrLen]}, nil
		}
	}

	termAddr := substr1(line, layout.TerminalPos, layout.TerminalLen)
	gid, did, ok := termproto.ParseAddress(termAddr)
	if !ok {
		return ParsedBooking{}, fmt.Errorf("invalid TermProto terminal address %q in %q", termAddr, line)
	}
	code := strings.TrimSpace(substr1(line, layout.BuchkzPos, layout.BuchkzLen))
	var kind BookingKind
	switch {
	case slices.Contains(layout.AccessCodes, code):
		kind = BookingKindAccess
	case slices.Contains(layout.TimeCodes, code):
		kind = BookingKindTime
	default:
		// Unknown code: classify as status so non-booking diagnostics don't fail the stream.
		return ParsedBooking{
			Kind:        BookingKindStatus,
			Raw:         line,
			Terminal:    termAddr,
			GID:         gid,
			DID:         did,
			TerminalIdx: gid*termprotoGIDStride + did,
			Code:        code,
		}, nil
	}

	yrStr := substr1(line, layout.YearPos, layout.YearLen)
	moStr := substr1(line, layout.MonthPos, twoDigitFieldLen)
	dyStr := substr1(line, layout.DayPos, twoDigitFieldLen)
	hrStr := substr1(line, layout.HourPos, twoDigitFieldLen)
	mnStr := substr1(line, layout.MinutePos, twoDigitFieldLen)

	yr, err1 := strconv.Atoi(yrStr)
	mo, err2 := strconv.Atoi(moStr)
	dy, err3 := strconv.Atoi(dyStr)
	hr, err4 := strconv.Atoi(hrStr)
	mn, err5 := strconv.Atoi(mnStr)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil ||
		yr < 0 || mo < 1 || mo > 12 || dy < 1 || dy > 31 || hr < 0 || hr > 23 || mn < 0 || mn > 59 {
		return ParsedBooking{}, fmt.Errorf("invalid timestamp fields (%s-%s-%s %s:%s) in %q", yrStr, moStr, dyStr, hrStr, mnStr, line)
	}
	if layout.YearLen == twoDigitFieldLen {
		yr += centuryOffset
	}
	ts := time.Date(yr, time.Month(mo), dy, hr, mn, 0, 0, loc)
	// Reject impossible calendar dates (e.g. Feb 30, Apr 31) that time.Date
	// would otherwise roll forward silently. Checking Year/Month/Day (rather
	// than Hour) preserves compatibility with local DST spring-forward gaps.
	if ts.Year() != yr || int(ts.Month()) != mo || ts.Day() != dy {
		return ParsedBooking{}, fmt.Errorf("invalid calendar date (%04d-%02d-%02d) in %q", yr, mo, dy, line)
	}

	return ParsedBooking{
		Kind:        kind,
		Raw:         line,
		Terminal:    termAddr,
		GID:         gid,
		DID:         did,
		TerminalIdx: gid*termprotoGIDStride + did,
		Code:        code,
		Timestamp:   ts,
		CompanyID:   strings.TrimSpace(substr1(line, layout.CompanyPos, layout.CompanyLen)),
		BadgeID:     strings.TrimSpace(substr1(line, layout.BadgePos, layout.BadgeLen)),
		ErrorByte:   strings.TrimSpace(substr1(line, layout.ErrorBytePos, 1)),
	}, nil
}

func substr1(s string, pos1, length int) string {
	if pos1 < 1 || length <= 0 {
		return ""
	}
	start := pos1 - 1
	if start >= len(s) {
		return ""
	}
	end := min(start+length, len(s))
	return s[start:end]
}

// Terminal models a row from TimeAccess dbo.TERMINALS.
type Terminal struct {
	Index         int    // TEINDEX
	Name          string // TEBEZ
	Line          string // TELINIE (ASCII '@', 'A', ...)
	Number        string // TENR (ASCII '@', 'A', ...)
	Type          string // TEART (e.g. "9290", "9340BN", "9120/9290", "Gruppe")
	Active        bool   // TEAKTIV <> 0
	MasterRecords bool   // TESTAMM <> 0 (terminal receives Y0/Y1 master records)
	AccessEnabled bool   // TEZUTRITT <> 0 (terminal receives >3p access profiles)
	WideName      bool   // true when Type matches Config.WideNameTerminalTypes (175-char Y0 layout)
	Com           string // TECOM ("Netz", "COM0", ...)
	GroupMembers  string // TEGRUPPE (comma-separated member TEINDEX list for Gruppe rows, or "1".."15" sub-reader slot for COM0 rows)
}

// ApplyWideNameTypes marks terminals whose Type matches any configured
// case-insensitive substring in patterns so [FormatMasterRecord] emits the
// 175-char wide-name Y0 layout.
func ApplyWideNameTypes(terminals []Terminal, patterns []string) {
	if len(patterns) == 0 {
		return
	}
	norm := make([]string, 0, len(patterns))
	for _, p := range patterns {
		if s := strings.ToUpper(strings.TrimSpace(p)); s != "" {
			norm = append(norm, s)
		}
	}
	if len(norm) == 0 {
		return
	}
	for i := range terminals {
		art := strings.ToUpper(strings.TrimSpace(terminals[i].Type))
		for _, p := range norm {
			if strings.Contains(art, p) {
				terminals[i].WideName = true
				break
			}
		}
	}
}

// IsNetworkMaster reports whether t is a physical network-attached master
// controller (not a logical "Gruppe" row and not a serial "COM0" sub-reader).
func (t Terminal) IsNetworkMaster() bool {
	if !t.Active || strings.EqualFold(strings.TrimSpace(t.Type), "Gruppe") {
		return false
	}
	com := strings.TrimSpace(t.Com)
	if com != "" && !strings.EqualFold(com, "Netz") {
		return false
	}
	_, _, _, ok := t.TerminalAddress()
	return ok
}

// TerminalAddress returns the 2-byte TermProto address (TELINIE + TENR) and numeric GID/DID.
func (t Terminal) TerminalAddress() (string, int, int, bool) {
	if len(t.Line) != 1 || len(t.Number) != 1 {
		return "", 0, 0, false
	}
	addr := t.Line + t.Number
	gid, did, ok := termproto.ParseAddress(addr)
	return addr, gid, did, ok
}

// Employee models a badge holder from TimeAccess dbo.PERSONAL.
type Employee struct {
	CompanyID       int    // PEFINR
	EmployeeNo      int    // PENR
	BadgeID         string // PEAUSWEIS (numeric badge ID, zero-padded to 7 digits on wire)
	SequenceNo      string // PEFOLGE
	DisplayName     string // PENAME / display text
	AccessGroup     string // ZGBEZGR (2-digit hardware profile code joined via PEZUTRITT = ZGLNR)
	PIN             string // PEPIN
	TerminalGroupID int    // PETERMINAL (TEINDEX of assigned terminal or Gruppe row; 0 = unrestricted)
	HasTariff       bool   // PETARIF <> 0 (enables HR1 balance/time-tracking flag '1' vs '0')
	Active          bool   // PEAKTIV <> 0 (true = Y0 on allowed controllers, false = Y1 revoke)
	DeletedBadge    bool
}

// AccessRule models a door/time-window row from TimeAccess dbo.ZUTRITT + ZUTRITTSGRUPPEN.
type AccessRule struct {
	RuleID      int    // ZULFD
	GroupID     int    // ZULNR
	GroupCode   string // ZGBEZGR
	TerminalIdx int    // ZUTERMINAL (32123 = all access-enabled master controllers)
	FromHHMM    string // ZUVON ("00:00")
	ToHHMM      string // ZUBIS ("23:59")
	DayMask     string // 7-char Mon..Sun '0'/'1' (ZU1..ZU7)
	SpecialMask string // 9-char '0'/'1' (ZUS1..ZUS9; ZUS1 = holiday bit 0 of weekday byte, ZUS2..ZUS9 = flags byte)
	SubReader   string // 16-char '0'/'1' (ZUL01..ZUL16; LSB-first 16-bit door bitmask)
	ValidFrom   string // ZUGUELTIG ("YYYY-MM-DD")
}

// parseTerminalGroupMap indexes all TEART="Gruppe" rows into groupIndex -> memberIndex -> true.
func parseTerminalGroupMap(terminals []Terminal) map[int]map[int]bool {
	groups := make(map[int]map[int]bool)
	for _, t := range terminals {
		if !strings.EqualFold(strings.TrimSpace(t.Type), "Gruppe") {
			continue
		}
		members := make(map[int]bool)
		for tok := range strings.SplitSeq(t.GroupMembers, ",") {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			if idx, err := strconv.Atoi(tok); err == nil {
				members[idx] = true
			}
		}
		groups[t.Index] = members
	}
	return groups
}

// employeeAllowedOnTerminal reports whether emp should receive Y0 (true) vs Y1
// (false) on master controller termIdx according to PEAKTIV, DeletedBadge, and
// PETERMINAL group membership.
func employeeAllowedOnTerminal(emp Employee, termIdx int, groupMap map[int]map[int]bool) bool {
	if !emp.Active || emp.DeletedBadge {
		return false
	}
	if emp.TerminalGroupID <= 0 {
		return true
	}
	if emp.TerminalGroupID == termIdx {
		return true
	}
	if members, ok := groupMap[emp.TerminalGroupID]; ok {
		return members[termIdx]
	}
	return false
}

// FormatMasterRecord formats one Y0 (authorize) or Y1 (revoke) TermProto master
// record for employee emp on master controller term.
//
// Wire layouts verified against production SEND.REC captures:
//   - Y1 (all controllers, 12 chars): "<addr> Y1<badge:7>"
//   - Y0 (9290, 68 chars):             "<addr> Y0<badge:7>004<group:2>FFFFFFFF00" + balances/zeros
//   - Y0 (9340BN HR1, 174 chars):      "<addr> Y0<badge:7>0<tariff:1>400FFFF00" + balances + 71x'0' + 6x"    0:00"
//   - Y0 (9340, 55 chars):             "<addr> Y0<badge:7>00400FFFF00    0:00     0.0    0:00    0:00"
//   - Y0 (WIDE-TERM, 175 chars):           "<addr> Y0<badge:7>00400FFFF00" + balances + "<name:55>" + 6x"    0:00" + '0'
func FormatMasterRecord(addr string, term Terminal, emp Employee, authorize bool) string {
	badge := strings.TrimSpace(emp.BadgeID)
	var line strings.Builder
	line.WriteString(addr)
	if !authorize {
		line.WriteString(" Y1")
		writeZeroPadded(&line, badge, badgePadWidth)
		return line.String()
	}

	line.WriteString(" Y0")
	writeZeroPadded(&line, badge, badgePadWidth)
	art := strings.ToUpper(strings.TrimSpace(term.Type))
	switch {
	case strings.Contains(art, "9340BN"):
		line.WriteByte('0')
		if emp.HasTariff {
			line.WriteByte('1')
		} else {
			line.WriteByte('0')
		}
		line.WriteString("400FFFF00    0:00     0.0    0:00    0:00")
		line.WriteString(strings.Repeat("0", hr1ZeroPadLen))
		line.WriteString("    0:00    0:00    0:00    0:00    0:00    0:00")
	case term.WideName || strings.Contains(art, "WIDE-TERM"):
		line.WriteString("00400FFFF00    0:00     0.0    0:00    0:000000000000      ")
		writeFixedWidth(&line, strings.TrimSpace(emp.DisplayName), wideNameWidth)
		line.WriteString("    0:00    0:00    0:00    0:00    0:00    0:000")
	case strings.Contains(art, "9340"):
		line.WriteString("00400FFFF00    0:00     0.0    0:00    0:00")
	default:
		// 9290 / AC3 access controller (default).
		line.WriteString("004")
		writeZeroPadded(&line, strings.TrimSpace(emp.AccessGroup), groupPadWidth)
		line.WriteString("FFFFFFFF00    0:00     0.0    0:00    0:00000000000")
	}
	return line.String()
}

// BuildMasterRecordBatches builds native per-address TermProto master-record slices
// (Y0 add/update, Y1 delete, trailing Y9 commit) directly from TimeAccess structs
// with zero LegacyBridge SEND.REC file serialization.
//
// Only network-attached master controllers (TEAKTIV<>0, TECOM="Netz", TEART<>"Gruppe")
// receive records. When any terminal sets MasterRecords=true (TESTAMM<>0), only
// terminals with MasterRecords=true are included; otherwise all active network
// master controllers are included for backward compatibility with minimal configs.
func BuildMasterRecordBatches(employees []Employee, terminals []Terminal) (map[string][]string, error) {
	hasExplicitMasterFlag := false
	for _, t := range terminals {
		if t.IsNetworkMaster() && t.MasterRecords {
			hasExplicitMasterFlag = true
			break
		}
	}

	netTerms := make([]Terminal, 0, len(terminals))
	for _, t := range terminals {
		if !t.IsNetworkMaster() {
			continue
		}
		if hasExplicitMasterFlag && !t.MasterRecords {
			continue
		}
		netTerms = append(netTerms, t)
	}
	if len(netTerms) == 0 {
		return nil, errors.New("no active TermProto terminals available for master records")
	}

	groupMap := parseTerminalGroupMap(terminals)
	byAddr := make(map[string][]string, len(netTerms))
	for _, t := range netTerms {
		addr, _, _, _ := t.TerminalAddress()
		recs := make([]string, 0, len(employees)+1)
		for _, emp := range employees {
			badge := strings.TrimSpace(emp.BadgeID)
			if badge == "" || badge == "0" {
				continue
			}
			auth := employeeAllowedOnTerminal(emp, t.Index, groupMap)
			recs = append(recs, FormatMasterRecord(addr, t, emp, auth))
		}
		recs = append(recs, addr+termproto.MasterCommitCmd)
		byAddr[addr] = recs
	}
	return byAddr, nil
}

// EncodeWeekdayHolidayHex packs 7-char Mon..Sun DayMask (ZU1..ZU7 -> bits 7..1)
// and SpecialMask[0] (ZUS1 holiday -> bit 0) into 2 uppercase hex characters.
// Examples: "1111111"+"1" -> "FF", "1111111"+"0" -> "FE", "1111100"+"0" -> "F8".
func EncodeWeekdayHolidayHex(dayMask, specialMask string) string {
	if len(dayMask) != daysPerWeek {
		dayMask = defaultDayMask
	}
	var b byte
	for i := range daysPerWeek {
		if dayMask[i] == '1' {
			b |= 1 << uint(daysPerWeek-i)
		}
	}
	if len(specialMask) >= 1 && specialMask[0] == '1' {
		b |= 1
	}
	return fmt.Sprintf("%02X", b)
}

// EncodeSpecialFlagsHex packs SpecialMask[1..8] (ZUS2..ZUS9 -> bits 7..0 of the
// first byte) followed by "00" into 4 uppercase hex characters.
// Examples: "010000000" -> "8000", "000000000" -> "0000".
func EncodeSpecialFlagsHex(specialMask string) string {
	var b byte
	for i := 1; i < len(specialMask) && i <= specialFlagBits; i++ {
		if specialMask[i] == '1' {
			b |= 1 << uint(specialFlagBits-i)
		}
	}
	return fmt.Sprintf("%02X00", b)
}

// EncodeDoorBitmaskHex packs 16-char SubReader (ZUL01..ZUL16) LSB-first into
// 4 uppercase hex characters (ZUL01 -> bit 0 / 0x0001, ZUL16 -> bit 15 / 0x8000).
// Examples: "1111001000000000" -> "004F", "1111011111001100" -> "33EF",
// "1111111111111110" -> "7FFF".
func EncodeDoorBitmaskHex(subReader string) string {
	var mask uint16
	for i := 0; i < len(subReader) && i < readerSlotCount; i++ {
		if subReader[i] == '1' {
			mask |= 1 << uint(i)
		}
	}
	return fmt.Sprintf("%04X", mask)
}

// FormatAccessProfileRecord formats one 134-character TermProto >3p access profile
// record matching the hardware wire format:
//
//	<addr:2> >3p<groupCode:2><fromHHMM:4><toHHMM:4><weekdayHex:2><flagsHex:4><doorBitmaskHex:4><108x'0'>
func FormatAccessProfileRecord(addr string, r AccessRule) string {
	from := strings.ReplaceAll(strings.TrimSpace(r.FromHHMM), ":", "")
	to := strings.ReplaceAll(strings.TrimSpace(r.ToHHMM), ":", "")
	if from == "" {
		from = defaultFromHHMM
	}
	if to == "" {
		to = defaultToHHMM
	}
	var line strings.Builder
	line.Grow(profileRecordLen)
	line.WriteString(addr)
	line.WriteString(" >3p")
	writeZeroPadded(&line, strings.TrimSpace(r.GroupCode), groupPadWidth)
	line.WriteString(from)
	line.WriteString(to)
	line.WriteString(EncodeWeekdayHolidayHex(r.DayMask, r.SpecialMask))
	line.WriteString(EncodeSpecialFlagsHex(r.SpecialMask))
	line.WriteString(EncodeDoorBitmaskHex(r.SubReader))
	line.WriteString(strings.Repeat("0", profileZeroPadLen))
	return line.String()
}

// FormatReaderLabelRecord formats one 42-character TermProto >3lk reader-label
// record for 1-based slot (1..16 -> slot chars '1'..'8','A'..'H').
// When active is false, emits reader number "00" and unusedReaderLabel.
//
// Note: 7-bit (7E1) controllers may return DataAck 0x0004 (NACK) for labels
// containing high-bit ISO-8859-1 bytes (e.g. 'ü' = 0xFC); callers should log
// non-OK ACKs while continuing to the trailing >9 commit.
func FormatReaderLabelRecord(addr string, slot int, label string, active bool) string {
	if slot < 1 || slot > readerSlotCount {
		return ""
	}
	var line strings.Builder
	line.Grow(readerLabelRecordLen)
	line.WriteString(addr)
	line.WriteString(" >3lk")
	line.WriteByte(readerSlotChars[slot-1])
	if active {
		fmt.Fprintf(&line, "%02d", slot)
		line.WriteString("000000000000")
		writeFixedWidth(&line, label, readerLabelWidth)
	} else {
		line.WriteString("00000000000000")
		line.WriteString(unusedReaderLabel)
	}
	return line.String()
}

// FormatReaderListRecords returns the 4 standard TermProto >3L reader-list records
// emitted before the trailing >9 commit in ZUTRITT.* parameter downloads.
func FormatReaderListRecords(addr string) []string {
	return []string{
		addr + " >3L0100000-00000-00000-00000-00000-00000-00000-00000-",
		addr + " >3L0200000-00000-00000-00000-00000-00000-00000-00000-",
		addr + " >3L0300000-00000-00000-00000-00000-00000-00000-00000-",
		addr + " >3L0400000-00000-00000-00000-00000-00000-00000-00000-",
	}
}

// findSubReadersBySlot maps 1-based reader slot (1..16) -> sub-reader Terminal
// for active COM0 sub-readers belonging to master controller master.
func findSubReadersBySlot(master Terminal, terminals []Terminal) map[int]Terminal {
	masterGID := master.Index / termprotoGIDStride
	out := make(map[int]Terminal)
	for _, sub := range terminals {
		if !sub.Active || !strings.EqualFold(strings.TrimSpace(sub.Com), "COM0") {
			continue
		}
		if sub.Index/termprotoGIDStride != masterGID {
			continue
		}
		slot, err := strconv.Atoi(strings.TrimSpace(sub.GroupMembers))
		if err != nil || slot < 1 || slot > readerSlotCount {
			continue
		}
		if sub.Index == master.Index+slot {
			out[slot] = sub
		}
	}
	return out
}

// BuildAccessRuleBatches builds native per-address TermProto access-rule slices
// (>3p hex-encoded rules, >3lk reader labels when sub-readers exist, >3L reader
// lists, and trailing >9 commit) directly from TimeAccess structs with zero
// LegacyBridge UTF-16LE ZUTRITT.* file serialization.
//
// Only network-attached access-enabled master controllers receive batches
// (RS-485 COM0 sub-readers are encoded into their master controller's >3p door
// bitmask and >3lk reader labels rather than given separate ZUTRITT files).
func BuildAccessRuleBatches(rules []AccessRule, terminals []Terminal) map[string][]string {
	byAddr := make(map[string][]string)
	for _, t := range terminals {
		if !t.IsNetworkMaster() || !t.AccessEnabled {
			continue
		}
		addr, _, _, ok := t.TerminalAddress()
		if !ok {
			continue
		}
		var recs []string
		for _, r := range rules {
			if r.TerminalIdx != t.Index && r.TerminalIdx != allTerminalsIndex {
				continue
			}
			recs = append(recs, FormatAccessProfileRecord(addr, r))
		}
		if len(recs) == 0 {
			continue
		}
		if subs := findSubReadersBySlot(t, terminals); len(subs) > 0 {
			// Multi-reader access controllers always include a cleared profile 99 sentinel
			// followed by the 16 >3lk reader-label records before >3L and >9.
			recs = append(recs, addr+" >3p99"+strings.Repeat("0", clearProfile99PadLen))
			for slot := 1; slot <= readerSlotCount; slot++ {
				sub, active := subs[slot]
				recs = append(recs, FormatReaderLabelRecord(addr, slot, sub.Name, active))
			}
		}
		recs = append(recs, FormatReaderListRecords(addr)...)
		recs = append(recs, addr+termproto.ParameterCommitCmd)
		byAddr[addr] = recs
	}
	return byAddr
}

// BuildSendRec generates a TermProto SEND.REC master-record payload (ISO-8859-1)
// for all active non-group TermProto terminals (used by NetworkTransport / legacy LegacyBridge protocol).
func BuildSendRec(employees []Employee, terminals []Terminal) ([]byte, error) {
	byAddr, err := BuildMasterRecordBatches(employees, terminals)
	if err != nil {
		return nil, err
	}
	addrs := make([]string, 0, len(byAddr))
	totalLines := 0
	for addr, lines := range byAddr {
		addrs = append(addrs, addr)
		totalLines += len(lines)
	}
	slices.Sort(addrs)

	var out strings.Builder
	out.Grow(len(termprotoFileHeader) + 2 + totalLines*24)
	out.WriteString(termprotoFileHeader + "\r\n")
	for _, addr := range addrs {
		for _, rec := range byAddr[addr] {
			out.WriteString(rec)
			out.WriteString("\r\n")
		}
	}
	return charset.Encode(out.String(), charset.ISO88591), nil
}

// BuildParaRec generates the standard TermProto PARA.rec commit payload (UTF-16LE with BOM,
// matching LegacyBridge's output and seki's TransparentDataDownload broadcast template).
func BuildParaRec() []byte {
	return charset.EncodeUTF16LEWithBOM(termprotoFileHeader + "\r\n@@ >9\r\n")
}

// BuildZutrittFiles generates per-terminal ZUTRITT.<TEINDEX> payloads (UTF-16LE with BOM)
// for every active access-enabled network terminal that has matching rules, terminated with "<addr> >9".
func BuildZutrittFiles(rules []AccessRule, terminals []Terminal) map[int][]byte {
	byAddr := BuildAccessRuleBatches(rules, terminals)
	result := make(map[int][]byte, len(byAddr))
	for _, t := range terminals {
		addr, _, _, ok := t.TerminalAddress()
		if !ok {
			continue
		}
		recs := byAddr[addr]
		if len(recs) == 0 {
			continue
		}
		var b strings.Builder
		b.Grow(len(termprotoFileHeader) + 2 + len(recs)*28)
		b.WriteString(termprotoFileHeader + "\r\n")
		for _, rec := range recs {
			b.WriteString(rec)
			b.WriteString("\r\n")
		}
		result[t.Index] = charset.EncodeUTF16LEWithBOM(b.String())
	}
	return result
}

func writeZeroPadded(b *strings.Builder, s string, width int) {
	if len(s) >= width {
		b.WriteString(s[len(s)-width:])
		return
	}
	for i := len(s); i < width; i++ {
		b.WriteByte('0')
	}
	b.WriteString(s)
}

func writeFixedWidth(b *strings.Builder, s string, width int) {
	runes := []rune(s)
	if len(runes) >= width {
		b.WriteString(string(runes[:width]))
		return
	}
	b.WriteString(s)
	for i := len(runes); i < width; i++ {
		b.WriteByte(' ')
	}
}
