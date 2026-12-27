package config

import (
	"fmt"
	"strings"
)

// Access rule and TimeAccess TEINDEX constants.
const (
	TEIndexStride   = 256
	DefaultRuleFrom = "00:00"
	DefaultRuleTo   = "23:59"
	DayMaskAll      = "1111111"
	DayMaskWeekdays = "1111100"
	DayMaskMonSat   = "1111110"
	DayMaskWeekend  = "0000011"
	DayMaskNone     = "0000000"
	DateLayoutISO   = "2006-01-02"

	dayMaskLen = 7
	dayMon     = 0
	dayTue     = 1
	dayWed     = 2
	dayThu     = 3
	dayFri     = 4
	daySat     = 5
	daySun     = 6
)

// DoorConfig describes an explicit door/reader definition or override in seki config.
// When its GID/DID matches a SQL dbo.TERMINALS row, non-empty/non-nil fields override
// the SQL metadata; otherwise it defines a config-managed door mapped to its controller.
type DoorConfig struct {
	Name          string `json:"name,omitempty"`
	GID           int    `json:"gid"`
	DID           int    `json:"did"`
	Controller    string `json:"controller,omitempty"` // optional controller terminal ID, address, name, or IP
	Type          string `json:"type,omitempty"`
	AccessEnabled *bool  `json:"access_enabled,omitempty"`
	Disabled      bool   `json:"disabled,omitempty"`
}

// formatTermProtoAddrBytes formats (gid, did) into the 2-byte TermProto ASCII address
// safely clamping out-of-range values into 0..MaxTermProtoID.
func formatTermProtoAddrBytes(gid, did int) string {
	g := max(0, min(gid, MaxTermProtoID))
	d := max(0, min(did, MaxTermProtoID))
	return string([]byte{byte(TermProtoAddrBase + g), byte(TermProtoAddrBase + d)})
}

// TermProtoAddress returns the 2-byte TermProto ASCII address for this door.
func (d DoorConfig) TermProtoAddress() string {
	return formatTermProtoAddrBytes(d.GID, d.DID)
}

// DoorID returns the 4-digit GID/DID identifier (e.g. "0001", "0102").
func (d DoorConfig) DoorID() string {
	return fmt.Sprintf("%02d%02d", d.GID, d.DID)
}

// AccessGroupConfig describes a config-managed TimeAccess access group definition or override.
type AccessGroupConfig struct {
	ID       int    `json:"id"`                 // TimeAccess ZGLNR (> 0)
	Code     string `json:"code,omitempty"`     // TermProto ZGBEZGR
	Name     string `json:"name,omitempty"`     // Human-readable group name
	Disabled *bool  `json:"disabled,omitempty"` // nil = inherit SQL state; true = disabled; false = enabled
}

// AccessRuleConfig describes a config-managed door access rule for an TimeAccess access group.
type AccessRuleConfig struct {
	ID        string `json:"id,omitempty"`         // stable rule identifier (auto-generated if empty)
	GroupID   int    `json:"group_id"`             // TimeAccess ZGLNR
	Door      string `json:"door"`                 // Door ID ("0103"), TermProto addr ("AC"), TEINDEX, or "*" for all doors
	FromHHMM  string `json:"from"`                 // "HH:MM" (default "00:00")
	ToHHMM    string `json:"to"`                   // "HH:MM" (default "23:59")
	DayMask   string `json:"day_mask"`             // 7-char Mon..Sun '0'/'1' (default "1111111")
	ValidFrom string `json:"valid_from,omitempty"` // "YYYY-MM-DD"
	Disabled  bool   `json:"disabled,omitempty"`
}

// EffectiveID returns the rule's explicit ID or a deterministic fallback.
func (r AccessRuleConfig) EffectiveID() string {
	if id := strings.TrimSpace(r.ID); id != "" {
		return id
	}
	return fmt.Sprintf("cfg-%d-%s", r.GroupID, strings.TrimSpace(r.Door))
}

func isBinaryDayMask(s string) bool {
	if len(s) != dayMaskLen {
		return false
	}
	for i := range dayMaskLen {
		if s[i] != '0' && s[i] != '1' {
			return false
		}
	}
	return true
}

func parseDayName(name string) (int, bool) {
	switch name {
	case "mon", "monday", "mo":
		return dayMon, true
	case "tue", "tuesday", "di":
		return dayTue, true
	case "wed", "wednesday", "mi":
		return dayWed, true
	case "thu", "thursday", "do":
		return dayThu, true
	case "fri", "friday", "fr":
		return dayFri, true
	case "sat", "saturday", "sa":
		return daySat, true
	case "sun", "sunday", "so":
		return daySun, true
	default:
		return 0, false
	}
}

// ParseDayMask parses either a 7-character '0'/'1' Mon..Sun bitmask or a
// human-friendly day specification ("Mon-Sun", "Mon-Fri", "Sat-Sun", "Mon,Wed,Fri", "None", "all").
func ParseDayMask(spec string) (string, error) {
	s := strings.TrimSpace(spec)
	if s == "" {
		return DayMaskAll, nil
	}
	if isBinaryDayMask(s) {
		return s, nil
	}
	switch strings.ToLower(s) {
	case "all", "mon-sun", "daily", "everyday":
		return DayMaskAll, nil
	case "weekdays", "mon-fri":
		return DayMaskWeekdays, nil
	case "mon-sat":
		return DayMaskMonSat, nil
	case "weekend", "sat-sun":
		return DayMaskWeekend, nil
	case "none", "off":
		return DayMaskNone, nil
	}
	bits := []byte(DayMaskNone)
	matched := false
	for part := range strings.SplitSeq(s, ",") {
		p := strings.TrimSpace(strings.ToLower(part))
		if p == "" {
			continue
		}
		if a, b, ok := strings.Cut(p, "-"); ok {
			start, ok1 := parseDayName(strings.TrimSpace(a))
			end, ok2 := parseDayName(strings.TrimSpace(b))
			if !ok1 || !ok2 || start > end {
				return "", fmt.Errorf("invalid day range %q", part)
			}
			for i := start; i <= end; i++ {
				bits[i] = '1'
			}
			matched = true
			continue
		}
		idx, ok := parseDayName(p)
		if !ok {
			return "", fmt.Errorf("invalid day %q (want Mon-Sun, Mon-Fri, Mon,Wed,Fri, None, or 7-bit mask)", part)
		}
		bits[idx] = '1'
		matched = true
	}
	if !matched {
		return "", fmt.Errorf("invalid day mask %q", spec)
	}
	return string(bits), nil
}
