package control

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
)

const (
	wildcardAccessTerminalIdx = 32123
	ruleSourceSQL             = "sql"
	ruleSourceConfig          = "config"
)

// Access group state and day-mask label constants.
const (
	AccessGroupStateActive     = "active"
	AccessGroupStateDisabled   = "disabled"
	AccessGroupStateDeleted    = "deleted"
	AccessGroupStateNoRules    = "no-rules"
	AccessGroupStateNoSchedule = "no-schedule"
	DayMaskNoneLabel           = "None"
)

// FormatDayMask converts a 7-character Mon..Sun '0'/'1' bitmask into a compact
// human-readable day range (e.g. "Mon-Sun", "Mon-Fri", "Sat-Sun", "Mon,Wed,Fri", "None").
func FormatDayMask(mask string) string {
	m := strings.TrimSpace(mask)
	switch m {
	case config.DayMaskAll:
		return "Mon-Sun"
	case config.DayMaskWeekdays:
		return "Mon-Fri"
	case config.DayMaskMonSat:
		return "Mon-Sat"
	case config.DayMaskWeekend:
		return "Sat-Sun"
	case config.DayMaskNone, "":
		return DayMaskNoneLabel
	}
	dayNames := [7]string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}
	var active []string
	for i := 0; i < len(m) && i < 7; i++ {
		if m[i] == '1' {
			active = append(active, dayNames[i])
		}
	}
	if len(active) == 0 {
		return DayMaskNoneLabel
	}
	return strings.Join(active, ",")
}

// BuildAccessGroups joins TimeAccess access groups, valid-from access rules,
// badge/user assignments, mapped doors, and optional config-managed access
// groups/rules into rich AccessGroupInfo records.
func BuildAccessGroups(
	groups []TimeAccess.AccessGroup,
	rules []TimeAccess.AccessRule,
	badges []TimeAccess.BadgeDirectoryEntry,
	doors []DoorInfo,
	cfgGroups []config.AccessGroupConfig,
	cfgRules []config.AccessRuleConfig,
) []AccessGroupInfo {
	doorByIdx := make(map[int]DoorInfo, len(doors))
	accessDoorsCount := 0
	for _, d := range doors {
		doorByIdx[d.Index] = d
		if d.AccessEnabled && d.Active {
			accessDoorsCount++
		}
	}

	rulesByGroup := make(map[int][]TimeAccess.AccessRule, len(groups))
	for _, r := range rules {
		rulesByGroup[r.GroupID] = append(rulesByGroup[r.GroupID], r)
	}

	cfgGroupsByID := make(map[int]config.AccessGroupConfig, len(cfgGroups))
	for _, cg := range cfgGroups {
		cfgGroupsByID[cg.ID] = cg
	}

	cfgRulesByGroup := make(map[int][]config.AccessRuleConfig, len(cfgRules))
	for _, cr := range cfgRules {
		cfgRulesByGroup[cr.GroupID] = append(cfgRulesByGroup[cr.GroupID], cr)
	}

	membersByGroup := make(map[int][]TimeAccess.BadgeDirectoryEntry, len(groups))
	for _, b := range badges {
		gStr := strings.TrimSpace(b.AccessGroup)
		if gStr == "" || gStr == "0" {
			continue
		}
		if gid, err := strconv.Atoi(gStr); err == nil && gid > 0 {
			membersByGroup[gid] = append(membersByGroup[gid], b)
		}
	}

	// Ensure any group referenced in SQL rules, config groups, or config rules appears.
	byID := make(map[int]TimeAccess.AccessGroup, len(groups)+len(cfgGroups))
	for _, g := range groups {
		byID[g.ID] = g
	}
	for gid, cg := range cfgGroupsByID {
		existing, ok := byID[gid]
		if !ok {
			code := strings.TrimSpace(cg.Code)
			if code == "" {
				code = strconv.Itoa(gid)
			}
			existing = TimeAccess.AccessGroup{
				ID:   gid,
				Code: code,
				Name: strings.TrimSpace(cg.Name),
			}
		} else {
			if code := strings.TrimSpace(cg.Code); code != "" {
				existing.Code = code
			}
			if name := strings.TrimSpace(cg.Name); name != "" {
				existing.Name = name
			}
		}
		byID[gid] = existing
	}
	for gid, rs := range rulesByGroup {
		if _, ok := byID[gid]; !ok {
			code := ""
			if len(rs) > 0 {
				code = rs[0].GroupCode
			}
			byID[gid] = TimeAccess.AccessGroup{ID: gid, Code: code}
		}
	}
	for gid := range cfgRulesByGroup {
		if _, ok := byID[gid]; !ok {
			byID[gid] = TimeAccess.AccessGroup{ID: gid, Name: fmt.Sprintf("Group %d", gid)}
		}
	}

	ids := make([]int, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Ints(ids)

	resolveDoorTarget := func(doorSpec string) (DoorInfo, bool) {
		for _, d := range doors {
			if MatchDoor(d, doorSpec) {
				return d, true
			}
		}
		if idx, err := strconv.Atoi(strings.TrimSpace(doorSpec)); err == nil && idx >= 0 {
			return DoorInfo{Index: idx, DoorID: fmt.Sprintf("%02d%02d", idx/config.TEIndexStride, idx%config.TEIndexStride)}, true
		}
		if len(doorSpec) == 4 {
			if gid, err1 := strconv.Atoi(doorSpec[:2]); err1 == nil {
				if did, err2 := strconv.Atoi(doorSpec[2:]); err2 == nil {
					return DoorInfo{Index: gid*config.TEIndexStride + did, DoorID: doorSpec}, true
				}
			}
		}
		return DoorInfo{}, false
	}

	out := make([]AccessGroupInfo, 0, len(ids))
	for _, id := range ids {
		g := byID[id]
		grules := rulesByGroup[id]
		cgrules := cfgRulesByGroup[id]
		members := membersByGroup[id]

		activeBadges := 0
		for _, m := range members {
			if m.Active {
				activeBadges++
			}
		}

		doorRules := make([]AccessGroupDoorRule, 0, len(grules)+len(cgrules))
		uniqueDoors := make(map[int]struct{}, len(grules)+len(cgrules))
		windows := make(map[string]struct{}, len(grules)+len(cgrules))
		var firstWindow string
		hasEnabledDays := false
		allDoors := false
		latestValid := ""

		for _, r := range grules {
			days := FormatDayMask(r.DayMask)
			if days != DayMaskNoneLabel {
				hasEnabledDays = true
			}
			if r.ValidFrom > latestValid {
				latestValid = r.ValidFrom
			}
			win := fmt.Sprintf("%s-%s %s", r.FromHHMM, r.ToHHMM, days)
			if firstWindow == "" {
				firstWindow = win
			}
			windows[win] = struct{}{}

			baseRuleID := fmt.Sprintf("sql-%d-%d", r.GroupID, r.TerminalIdx)
			if r.RuleID > 0 {
				baseRuleID = fmt.Sprintf("sql-%d-%d", r.GroupID, r.RuleID)
			}

			if r.TerminalIdx == wildcardAccessTerminalIdx {
				allDoors = true
				doorRules = append(doorRules, AccessGroupDoorRule{
					RuleID:      baseRuleID,
					TerminalIdx: r.TerminalIdx,
					DoorName:    "ALL access-enabled doors",
					Wildcard:    true,
					FromHHMM:    r.FromHHMM,
					ToHHMM:      r.ToHHMM,
					DayMask:     r.DayMask,
					Days:        days,
					SubReader:   r.SubReader,
					ValidFrom:   r.ValidFrom,
					Source:      ruleSourceSQL,
				})
				continue
			}

			appendResolvedDoor := func(targetIdx int, subReader string, expanded bool) {
				uniqueDoors[targetIdx] = struct{}{}
				rid := baseRuleID
				if expanded {
					rid = fmt.Sprintf("%s-%02d%02d", baseRuleID, targetIdx/config.TEIndexStride, targetIdx%config.TEIndexStride)
				}
				dr := AccessGroupDoorRule{
					RuleID:      rid,
					TerminalIdx: targetIdx,
					FromHHMM:    r.FromHHMM,
					ToHHMM:      r.ToHHMM,
					DayMask:     r.DayMask,
					Days:        days,
					SubReader:   subReader,
					ValidFrom:   r.ValidFrom,
					Source:      ruleSourceSQL,
				}
				if d, ok := doorByIdx[targetIdx]; ok {
					dr.DoorID = d.DoorID
					dr.Address = d.Address
					dr.DoorName = d.Name
					dr.ControllerID = d.ControllerID
					dr.ControllerName = d.ControllerName
				} else {
					gid := targetIdx / config.TEIndexStride
					did := targetIdx % config.TEIndexStride
					dr.DoorID = fmt.Sprintf("%02d%02d", gid, did)
				}
				doorRules = append(doorRules, dr)
			}

			if r.SubReader != "" {
				// Expand ZUL01..ZUL16 bitmask: bit k (0-based) targets TEINDEX = r.TerminalIdx + (k + 1).
				for i := 0; i < len(r.SubReader); i++ {
					if r.SubReader[i] == '1' {
						appendResolvedDoor(r.TerminalIdx+i+1, r.SubReader, true)
					}
				}
			} else {
				appendResolvedDoor(r.TerminalIdx, "", false)
			}
		}

		for _, cr := range cgrules {
			days := FormatDayMask(cr.DayMask)
			if cr.Disabled {
				days = DayMaskNoneLabel
			}
			if !cr.Disabled && days != DayMaskNoneLabel {
				hasEnabledDays = true
			}
			if cr.ValidFrom > latestValid {
				latestValid = cr.ValidFrom
			}
			win := fmt.Sprintf("%s-%s %s", cr.FromHHMM, cr.ToHHMM, days)
			if firstWindow == "" {
				firstWindow = win
			}
			windows[win] = struct{}{}

			dr := AccessGroupDoorRule{
				RuleID:    cr.EffectiveID(),
				FromHHMM:  cr.FromHHMM,
				ToHHMM:    cr.ToHHMM,
				DayMask:   cr.DayMask,
				Days:      days,
				ValidFrom: cr.ValidFrom,
				Source:    ruleSourceConfig,
				Disabled:  cr.Disabled,
			}
			if strings.TrimSpace(cr.Door) == "*" {
				if !cr.Disabled {
					allDoors = true
				}
				dr.TerminalIdx = wildcardAccessTerminalIdx
				dr.Wildcard = true
				dr.DoorName = "ALL access-enabled doors"
			} else if d, ok := resolveDoorTarget(cr.Door); ok {
				if !cr.Disabled {
					uniqueDoors[d.Index] = struct{}{}
				}
				dr.TerminalIdx = d.Index
				dr.DoorID = d.DoorID
				dr.Address = d.Address
				dr.DoorName = d.Name
				dr.ControllerID = d.ControllerID
				dr.ControllerName = d.ControllerName
			} else {
				dr.DoorID = strings.TrimSpace(cr.Door)
			}
			doorRules = append(doorRules, dr)
		}

		doorCount := len(uniqueDoors)
		if allDoors {
			doorCount = accessDoorsCount
		}

		schedule := ""
		switch len(windows) {
		case 0:
			schedule = "-"
		case 1:
			schedule = firstWindow
		default:
			schedule = fmt.Sprintf("%d windows", len(windows))
		}

		totalRules := len(grules) + len(cgrules)
		cg, hasCfgGroup := cfgGroupsByID[id]
		state := AccessGroupStateActive
		switch {
		case hasCfgGroup && cg.Disabled != nil && *cg.Disabled:
			state = AccessGroupStateDisabled
		case g.Deleted && !(hasCfgGroup && cg.Disabled != nil && !*cg.Disabled):
			state = AccessGroupStateDeleted
		case totalRules == 0:
			state = AccessGroupStateNoRules
		case !hasEnabledDays:
			state = AccessGroupStateNoSchedule
		}

		out = append(out, AccessGroupInfo{
			ID:           g.ID,
			Code:         g.Code,
			Name:         g.Name,
			State:        state,
			Active:       state == AccessGroupStateActive,
			Deleted:      g.Deleted,
			UsersTotal:   len(members),
			ActiveBadges: activeBadges,
			DoorCount:    doorCount,
			AllDoors:     allDoors,
			RuleCount:    totalRules,
			Schedule:     schedule,
			ValidFrom:    latestValid,
			Doors:        doorRules,
			Members:      members,
		})
	}
	return out
}

// MatchAccessGroup reports whether g matches a user-supplied identifier
// (numeric ID, TermProto Code, or case-insensitive Name substring).
func MatchAccessGroup(g AccessGroupInfo, query string) bool {
	q := strings.TrimSpace(query)
	if q == "" {
		return true
	}
	if strconv.Itoa(g.ID) == q || strings.EqualFold(g.Code, q) {
		return true
	}
	return strings.Contains(strings.ToLower(g.Name), strings.ToLower(q))
}

// FindAccessGroup resolves a user-supplied group identifier, preferring exact
// ID, code, or name matches before falling back to case-insensitive name substring.
func FindAccessGroup(groups []AccessGroupInfo, query string) (*AccessGroupInfo, bool) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, false
	}
	for i := range groups {
		if strconv.Itoa(groups[i].ID) == q || strings.EqualFold(groups[i].Code, q) || strings.EqualFold(groups[i].Name, q) {
			return &groups[i], true
		}
	}
	for i := range groups {
		if MatchAccessGroup(groups[i], q) {
			return &groups[i], true
		}
	}
	return nil, false
}

// DoorMatchesRule reports whether door d is governed by access rule r,
// returning the match kind ("direct", "sub-reader", or "wildcard").
func DoorMatchesRule(d DoorInfo, r AccessGroupDoorRule) (bool, string) {
	if r.Wildcard || r.TerminalIdx == wildcardAccessTerminalIdx {
		if d.AccessEnabled {
			return true, "wildcard"
		}
		return false, ""
	}
	if d.Index == r.TerminalIdx {
		return true, "direct"
	}
	// Controller-level rule with ZUL01..ZUL16 sub-reader bitmask targeting TEINDEX = TerminalIdx + (1..16).
	offset := d.Index - r.TerminalIdx
	if offset >= 1 && offset <= len(r.SubReader) && d.GID == r.TerminalIdx/config.TEIndexStride {
		if r.SubReader[offset-1] == '1' {
			return true, "sub-reader"
		}
	}
	return false, ""
}
