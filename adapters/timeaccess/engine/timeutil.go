package engine

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	zeroHHMM       = "00:00"
	minutesPerHour = 60
	hoursPerDay    = 24
	minutesPerDay  = hoursPerDay * minutesPerHour
	maxClockHours  = 47
	hhmmParts      = 2
	weekdaySun     = 7
	weekdayMon     = 1
	maxMonthWeeks  = 6
)

// ParseHHMM parses an unsigned "HH:MM" clock time (00:00..47:59, supporting
// next-day tariff windows such as "24:00" or "28:00") into total minutes.
func ParseHHMM(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	parts := strings.Split(s, ":")
	if len(parts) != hhmmParts {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > maxClockHours || m < 0 || m >= minutesPerHour {
		return 0, false
	}
	return h*minutesPerHour + m, true
}

// ParseSignedHHMM parses a signed duration string like "08:00", "-00:33",
// "999:00", or "-999:00" into signed minutes.
func ParseSignedHHMM(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	neg := false
	switch {
	case strings.HasPrefix(s, "-"):
		neg = true
		s = strings.TrimSpace(s[1:])
	case strings.HasPrefix(s, "+"):
		s = strings.TrimSpace(s[1:])
	}
	parts := strings.Split(s, ":")
	if len(parts) != hhmmParts {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || m < 0 || m >= minutesPerHour {
		return 0, false
	}
	total := h*minutesPerHour + m
	if neg {
		return -total, true
	}
	return total, true
}

// FormatHHMM formats non-negative minutes as "HH:MM" (clamping negative values to "00:00").
func FormatHHMM(mins int) string {
	if mins < 0 {
		mins = 0
	}
	return fmt.Sprintf("%02d:%02d", mins/minutesPerHour, mins%minutesPerHour)
}

// FormatSignedHHMM formats signed minutes as "HH:MM" or "-HH:MM" matching
// dbo.BUCHUNGEN (BUSALDO) and dbo.ZEITKONTENWERTE (ZWT01..31, ZWM).
func FormatSignedHHMM(mins int) string {
	if mins < 0 {
		abs := -mins
		return fmt.Sprintf("-%02d:%02d", abs/minutesPerHour, abs%minutesPerHour)
	}
	return fmt.Sprintf("%02d:%02d", mins/minutesPerHour, mins%minutesPerHour)
}

// ParseTariffValue parses a ZEITKONTENWERTE varchar cell ("HH:MM", "-HH:MM",
// or decimal hours) into floating-point hours (1.0 == 60 minutes == 1 day unit).
func ParseTariffValue(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	if mins, ok := ParseSignedHHMM(s); ok {
		return float64(mins) / float64(minutesPerHour)
	}
	normalized := strings.ReplaceAll(s, ",", ".")
	v, err := strconv.ParseFloat(normalized, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// FormatTariffValue converts floating-point hours back to signed "HH:MM"
// rounded to the nearest minute, matching dbo.ZEITKONTENWERTE formatting.
func FormatTariffValue(hours float64) string {
	if math.IsNaN(hours) || math.IsInf(hours, 0) {
		return zeroHHMM
	}
	mins := int(math.Round(hours * float64(minutesPerHour)))
	return FormatSignedHHMM(mins)
}

// OverlapMinutes computes the overlap in minutes between [aStart, aEnd) and
// [bStart, bEnd). Returns 0 when either interval is empty or disjoint.
func OverlapMinutes(aStart, aEnd, bStart, bEnd int) int {
	if aEnd <= aStart || bEnd <= bStart {
		return 0
	}
	lo := max(aStart, bStart)
	hi := min(aEnd, bEnd)
	if hi <= lo {
		return 0
	}
	return hi - lo
}

// ISOWeekday returns 1 for Monday through 7 for Sunday, matching SQL/VB
// weekday(date, 2) used in dbo.TARIFLOGIK formulas.
func ISOWeekday(t time.Time) int {
	wd := t.Weekday()
	if wd == time.Sunday {
		return weekdaySun
	}
	return int(wd)
}

func parseWeekday(s string) (time.Weekday, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "sun", "sunday", "so", "0", "7":
		return time.Sunday, true
	case "mon", "monday", "mo", "1":
		return time.Monday, true
	case "tue", "tuesday", "di", "2":
		return time.Tuesday, true
	case "wed", "wednesday", "mi", "3":
		return time.Wednesday, true
	case "thu", "thursday", "do", "4":
		return time.Thursday, true
	case "fri", "friday", "fr", "5":
		return time.Friday, true
	case "sat", "saturday", "sa", "6":
		return time.Saturday, true
	default:
		return time.Sunday, false
	}
}

func weekdayAllowed(t time.Time, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	target := t.Weekday()
	for _, s := range allowed {
		if wd, ok := parseWeekday(s); ok && wd == target {
			return true
		}
	}
	return false
}

func withinTimeWindow(t time.Time, startStr, endStr string) bool {
	cur := t.Hour()*minutesPerHour + t.Minute()
	if startStr != "" {
		if startMin, ok := ParseHHMM(startStr); ok && cur < startMin {
			return false
		}
	}
	if endStr != "" {
		if endMin, ok := ParseHHMM(endStr); ok && cur > endMin {
			return false
		}
	}
	return true
}

// MonthWeekSlot returns the 1-based weekly summary column index (1..6) for a
// date within its calendar month, matching dbo.ZEITKONTENWERTE ZWW1..ZWW6.
func MonthWeekSlot(t time.Time) int {
	first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
	firstISO := ISOWeekday(first)
	offset := (firstISO - weekdayMon) + (t.Day() - 1)
	slot := offset/weekdaySun + 1
	return min(max(slot, 1), maxMonthWeeks)
}
