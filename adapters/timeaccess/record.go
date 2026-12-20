package TimeAccess

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/charset"
)

// BookingKind classifies a parsed terminal swipe.
type BookingKind string

const (
	BookingKindTime   BookingKind = "time"   // B1/B2/B0/B3..B6/BA/BB -> BUCHUNGSDATEI
	BookingKindAccess BookingKind = "access" // A0/a0 -> ZUTRITTSDATEN
	BookingKindStatus BookingKind = "status" // non-booking status record (ignored)

	// allTerminalsIndex is TimeAccess's sentinel ZUTERMINAL value meaning "all access-enabled terminals".
	allTerminalsIndex = 32123
	TermProtoFileHeader = "000-00"
	badgePadWidth     = 5
	groupPadWidth     = 2
	defaultFromHHMM   = "0000"
	defaultToHHMM     = "2359"
	defaultDayMask    = "1111111"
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
	BadgePos       int      `json:"badge_pos"`       // default 27
	BadgeLen       int      `json:"badge_len"`       // default 5
	AccessCodes    []string `json:"access_codes"`    // default ["A0", "a0"]
	TimeCodes      []string `json:"time_codes"`      // default ["B0","B1","B2","B3","B4","B5","B6","BA","BB"]
	StatusPrefixes []string `json:"status_prefixes"` // e.g. ["0S"]
}

// DefaultBookingLayout returns the exact positions verified from live sql01:TimeAccess.
func DefaultBookingLayout() BookingLayout {
	return BookingLayout{
		TerminalPos:    1,
		TerminalLen:    2,
		OnlineKzPos:    3,
		BuchkzPos:      4,
		BuchkzLen:      2,
		YearPos:        7,
		YearLen:        2,
		MonthPos:       9,
		DayPos:         11,
		HourPos:        13,
		MinutePos:      15,
		ErrorBytePos:   17,
		CompanyPos:     18,
		CompanyLen:     7,
		BadgePos:       27,
		BadgeLen:       5,
		AccessCodes:    []string{"A0", "a0"},
		TimeCodes:      []string{"B0", "B1", "B2", "B3", "B4", "B5", "B6", "BA", "BB"},
		StatusPrefixes: []string{"0S"},
	}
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
	if len(line) < 4 {
		return ParsedBooking{}, fmt.Errorf("booking record too short (%d bytes): %q", len(line), line)
	}
	for _, pfx := range layout.StatusPrefixes {
		if len(line) >= 2+len(pfx) && line[2:2+len(pfx)] == pfx {
			return ParsedBooking{Kind: BookingKindStatus, Raw: line, Terminal: line[:2]}, nil
		}
	}

	termAddr := substr1(line, layout.TerminalPos, layout.TerminalLen)
	gid, did, ok := TermProto.ParseAddress(termAddr)
	if !ok {
		return ParsedBooking{}, fmt.Errorf("invalid TermProto terminal address %q in %q", termAddr, line)
	}
	code := strings.TrimSpace(substr1(line, layout.BuchkzPos, layout.BuchkzLen))
	kind := BookingKindStatus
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
			TerminalIdx: gid*256 + did,
			Code:        code,
		}, nil
	}

	yrStr := substr1(line, layout.YearPos, layout.YearLen)
	moStr := substr1(line, layout.MonthPos, 2)
	dyStr := substr1(line, layout.DayPos, 2)
	hrStr := substr1(line, layout.HourPos, 2)
	mnStr := substr1(line, layout.MinutePos, 2)

	yr, err1 := strconv.Atoi(yrStr)
	mo, err2 := strconv.Atoi(moStr)
	dy, err3 := strconv.Atoi(dyStr)
	hr, err4 := strconv.Atoi(hrStr)
	mn, err5 := strconv.Atoi(mnStr)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
		return ParsedBooking{}, fmt.Errorf("invalid timestamp fields (%s-%s-%s %s:%s) in %q", yrStr, moStr, dyStr, hrStr, mnStr, line)
	}
	if layout.YearLen == 2 {
		yr += 2000
	}
	ts := time.Date(yr, time.Month(mo), dy, hr, mn, 0, 0, loc)

	return ParsedBooking{
		Kind:        kind,
		Raw:         line,
		Terminal:    termAddr,
		GID:         gid,
		DID:         did,
		TerminalIdx: gid*256 + did,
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
	end := start + length
	if end > len(s) {
		end = len(s)
	}
	return s[start:end]
}

// Terminal models a row from TimeAccess dbo.TERMINALS.
type Terminal struct {
	Index         int    // TEINDEX
	Name          string // TEBEZ
	Line          string // TELINIE (ASCII '@', 'A', ...)
	Number        string // TENR (ASCII '@', 'A', ...)
	Type          string // TEART
	Active        bool   // TEAKTIV <> 0
	AccessEnabled bool   // TEZUTRITT <> 0
	Com           string // TECOM ("Netz", "COM0", ...)
}

// TermProtoAddress returns the 2-byte TermProto address (TELINIE + TENR) and numeric GID/DID.
func (t Terminal) TermProtoAddress() (addr string, gid, did int, ok bool) {
	if len(t.Line) != 1 || len(t.Number) != 1 {
		return "", 0, 0, false
	}
	addr = t.Line + t.Number
	gid, did, ok = TermProto.ParseAddress(addr)
	return addr, gid, did, ok
}

// Employee models an active badge holder from TimeAccess dbo.PERSONAL.
type Employee struct {
	CompanyID    int    // PEFINR
	EmployeeNo   int    // PENR
	BadgeID      string // PEAUSW (5-digit badge)
	SequenceNo   string // PEFOLGE
	DisplayName  string // PENAME / display text
	AccessGroup  string // PEZUTGR (ZGBEZGR)
	PIN          string // PEPIN
	Active       bool   // true = Y0 download, false = Y1 delete
	DeletedBadge bool
}

// AccessRule models a door/time-window row from TimeAccess dbo.ZUTRITT + ZUTRITTSGRUPPEN.
type AccessRule struct {
	RuleID      int    // ZULFD
	GroupID     int    // ZULNR
	GroupCode   string // ZGBEZGR
	TerminalIdx int    // ZUTERMINAL (32123 = all access-enabled terminals)
	FromHHMM    string // ZUVON ("00:00")
	ToHHMM      string // ZUBIS ("23:59")
	DayMask     string // 7-char Mon..Sun '0'/'1'
	SubReader   string // optional sub-reader bitmask
	ValidFrom   string // ZUGUELTIG ("YYYY-MM-DD")
}

// BuildMasterRecordBatches builds native per-address TermProto master-record slices
// (Y0 add/update, Y1 delete, trailing Y9 commit) directly from TimeAccess structs
// with zero LegacyBridge SEND.REC file serialization.
func BuildMasterRecordBatches(employees []Employee, terminals []Terminal) (map[string][]string, error) {
	netTerms := make([]Terminal, 0, len(terminals))
	for _, t := range terminals {
		if !t.Active || strings.EqualFold(strings.TrimSpace(t.Type), "Gruppe") {
			continue
		}
		if _, _, _, ok := t.TermProtoAddress(); !ok {
			continue
		}
		netTerms = append(netTerms, t)
	}
	if len(netTerms) == 0 {
		return nil, errors.New("no active TermProto terminals available for master records")
	}

	byAddr := make(map[string][]string, len(netTerms))
	var line strings.Builder
	for _, t := range netTerms {
		addr, _, _, _ := t.TermProtoAddress()
		recs := make([]string, 0, len(employees)+1)
		for _, emp := range employees {
			badge := strings.TrimSpace(emp.BadgeID)
			if badge == "" {
				continue
			}
			line.Reset()
			line.WriteString(addr)
			if emp.DeletedBadge || !emp.Active {
				line.WriteString(" Y1")
				writeZeroPadded(&line, badge, badgePadWidth)
				recs = append(recs, line.String())
				continue
			}
			// Compact TermProto Y0 master record: <addr> Y0<badge><seq><group>
			line.WriteString(" Y0")
			writeZeroPadded(&line, badge, badgePadWidth)
			writeZeroPadded(&line, strings.TrimSpace(emp.SequenceNo), groupPadWidth)
			writeZeroPadded(&line, strings.TrimSpace(emp.AccessGroup), groupPadWidth)
			recs = append(recs, line.String())
		}
		recs = append(recs, addr+TermProto.MasterCommitCmd)
		byAddr[addr] = recs
	}
	return byAddr, nil
}

// BuildAccessRuleBatches builds native per-address TermProto access-rule slices
// (>3p rules + trailing >9 commit) directly from TimeAccess structs with zero
// LegacyBridge UTF-16LE ZUTRITT.* file serialization.
func BuildAccessRuleBatches(rules []AccessRule, terminals []Terminal) map[string][]string {
	byAddr := make(map[string][]string)
	var line strings.Builder
	for _, t := range terminals {
		if !t.Active || !t.AccessEnabled || strings.EqualFold(strings.TrimSpace(t.Type), "Gruppe") {
			continue
		}
		addr, _, _, ok := t.TermProtoAddress()
		if !ok {
			continue
		}
		var recs []string
		for _, r := range rules {
			if r.TerminalIdx != t.Index && r.TerminalIdx != allTerminalsIndex {
				continue
			}
			from := strings.ReplaceAll(strings.TrimSpace(r.FromHHMM), ":", "")
			to := strings.ReplaceAll(strings.TrimSpace(r.ToHHMM), ":", "")
			if from == "" {
				from = defaultFromHHMM
			}
			if to == "" {
				to = defaultToHHMM
			}
			mask := r.DayMask
			if len(mask) != 7 {
				mask = defaultDayMask
			}
			line.Reset()
			line.WriteString(addr)
			line.WriteString(" >3p")
			writeZeroPadded(&line, strings.TrimSpace(r.GroupCode), groupPadWidth)
			line.WriteString(from)
			line.WriteString(to)
			line.WriteString(mask)
			recs = append(recs, line.String())
		}
		if len(recs) > 0 {
			recs = append(recs, addr+TermProto.ParameterCommitCmd)
			byAddr[addr] = recs
		}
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
	out.Grow(len(TermProtoFileHeader) + 2 + totalLines*24)
	out.WriteString(TermProtoFileHeader + "\r\n")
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
	return charset.EncodeUTF16LEWithBOM(TermProtoFileHeader + "\r\n@@ >9\r\n")
}

// BuildZutrittFiles generates per-terminal ZUTRITT.<TEINDEX> payloads (UTF-16LE with BOM)
// for every active access-enabled network terminal that has matching rules, terminated with "<addr> >9".
func BuildZutrittFiles(rules []AccessRule, terminals []Terminal) map[int][]byte {
	byAddr := BuildAccessRuleBatches(rules, terminals)
	result := make(map[int][]byte, len(byAddr))
	for _, t := range terminals {
		addr, _, _, ok := t.TermProtoAddress()
		if !ok {
			continue
		}
		recs := byAddr[addr]
		if len(recs) == 0 {
			continue
		}
		var b strings.Builder
		b.Grow(len(TermProtoFileHeader) + 2 + len(recs)*28)
		b.WriteString(TermProtoFileHeader + "\r\n")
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
