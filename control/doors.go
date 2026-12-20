package control

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/config"
)

const (
	doorSourceSQLAndConfig = "sql+config"
	doorSourceSQLOnly      = "sql-only"
	doorSourceConfigOnly   = "config-only"
)

// BuildDoorMappings merges configured TermProto controllers (cfg.Terminals) with
// optional TimeAccess SQL dbo.TERMINALS rows to produce a sorted bidirectional map
// between individual doors/readers and the physical controllers that drive them.
//
// When sqlTerms is nil/empty (e.g. without --bridge-config), all configured
// RS-485 sub-terminal slots from cfg.Terminals are still emitted as config-only
// entries so door-to-terminal topology remains inspectable offline.
func hasSubTerminalRange(tc config.TerminalConfig) bool {
	return tc.DeviceRangeEnd > tc.DeviceRangeStart || tc.DeviceRangeStart > 0
}

func BuildDoorMappings(cfg config.Config, sqlTerms []TimeAccess.Terminal) []DoorInfo {
	findController := func(gid, did int) *config.TerminalConfig {
		for i := range cfg.Terminals {
			tc := &cfg.Terminals[i]
			if tc.GID != gid {
				continue
			}
			if tc.DID == did || (hasSubTerminalRange(*tc) && did >= tc.DeviceRangeStart && did <= tc.DeviceRangeEnd) {
				return tc
			}
		}
		return nil
	}
	findControllerByRef := func(ref string) *config.TerminalConfig {
		q := strings.TrimSpace(ref)
		if q == "" {
			return nil
		}
		for i := range cfg.Terminals {
			tc := &cfg.Terminals[i]
			if tc.TerminalID() == q || tc.TermProtoAddress() == q || tc.IP == q || strings.EqualFold(tc.Name, q) {
				return tc
			}
		}
		return nil
	}

	doorOverrides := make(map[string]config.DoorConfig, len(cfg.Doors))
	for _, dc := range cfg.Doors {
		doorOverrides[dc.TermProtoAddress()] = dc
	}

	seenAddr := make(map[string]struct{}, len(sqlTerms)+len(cfg.Doors))
	out := make([]DoorInfo, 0, len(sqlTerms)+len(cfg.Doors)+len(cfg.Terminals))

	for _, st := range sqlTerms {
		if strings.EqualFold(strings.TrimSpace(st.Type), "Gruppe") {
			continue
		}
		addr, gid, did, ok := st.TermProtoAddress()
		if !ok {
			continue
		}
		seenAddr[addr] = struct{}{}
		di := DoorInfo{
			Index:         st.Index,
			DoorID:        fmt.Sprintf("%02d%02d", gid, did),
			Address:       addr,
			GID:           gid,
			DID:           did,
			Name:          strings.TrimSpace(st.Name),
			Type:          strings.TrimSpace(st.Type),
			Active:        st.Active,
			AccessEnabled: st.AccessEnabled,
			Source:        doorSourceSQLOnly,
		}
		dc, hasOverride := doorOverrides[addr]
		var ctrl *config.TerminalConfig
		if hasOverride && dc.Controller != "" {
			ctrl = findControllerByRef(dc.Controller)
		}
		if ctrl == nil {
			ctrl = findController(gid, did)
		}
		if ctrl != nil {
			di.Active = st.Active && !ctrl.Disabled
			di.ControllerID = ctrl.TerminalID()
			di.ControllerAddr = ctrl.TermProtoAddress()
			di.ControllerName = ctrl.Name
			di.ControllerIP = ctrl.IP
			di.ControllerModel = ctrl.Model
			di.Source = doorSourceSQLAndConfig
		}
		if hasOverride {
			if strings.TrimSpace(dc.Name) != "" {
				di.Name = strings.TrimSpace(dc.Name)
			}
			if strings.TrimSpace(dc.Type) != "" {
				di.Type = strings.TrimSpace(dc.Type)
			}
			if dc.AccessEnabled != nil {
				di.AccessEnabled = *dc.AccessEnabled
			}
			if dc.Disabled {
				di.Active = false
			}
			di.Source = doorSourceSQLAndConfig
		}
		out = append(out, di)
	}

	// Emit explicit config-defined doors not already covered by SQL.
	for _, dc := range cfg.Doors {
		addr, err := TermProto.FormatAddress(dc.GID, dc.DID)
		if err != nil {
			continue
		}
		if _, exists := seenAddr[addr]; exists {
			continue
		}
		seenAddr[addr] = struct{}{}
		ctrl := findControllerByRef(dc.Controller)
		if ctrl == nil {
			ctrl = findController(dc.GID, dc.DID)
		}
		accessEnabled := true
		if dc.AccessEnabled != nil {
			accessEnabled = *dc.AccessEnabled
		}
		active := !dc.Disabled
		di := DoorInfo{
			Index:         dc.GID*config.TEIndexStride + dc.DID,
			DoorID:        dc.DoorID(),
			Address:       addr,
			GID:           dc.GID,
			DID:           dc.DID,
			Name:          strings.TrimSpace(dc.Name),
			Type:          strings.TrimSpace(dc.Type),
			Active:        active,
			AccessEnabled: accessEnabled,
			Source:        doorSourceConfigOnly,
		}
		if ctrl != nil {
			di.Active = active && !ctrl.Disabled
			di.ControllerID = ctrl.TerminalID()
			di.ControllerAddr = ctrl.TermProtoAddress()
			di.ControllerName = ctrl.Name
			di.ControllerIP = ctrl.IP
			di.ControllerModel = ctrl.Model
			if di.Name == "" {
				di.Name = fmt.Sprintf("%s door %02d", ctrl.Name, dc.DID)
			}
		}
		out = append(out, di)
	}

	// Emit any configured controller/sub-terminal slots not already covered by SQL.
	for _, tc := range cfg.Terminals {
		var dids []int
		if hasSubTerminalRange(tc) {
			dids = make([]int, 0, tc.DeviceRangeEnd-tc.DeviceRangeStart+2)
			hasSelf := false
			for d := tc.DeviceRangeStart; d <= tc.DeviceRangeEnd; d++ {
				if d == tc.DID {
					hasSelf = true
				}
				dids = append(dids, d)
			}
			if !hasSelf {
				dids = append([]int{tc.DID}, dids...)
			}
		} else {
			dids = []int{tc.DID}
		}
		for _, did := range dids {
			addr, err := TermProto.FormatAddress(tc.GID, did)
			if err != nil {
				continue
			}
			if _, exists := seenAddr[addr]; exists {
				continue
			}
			seenAddr[addr] = struct{}{}
			name := tc.Name
			if did != tc.DID {
				name = fmt.Sprintf("%s sub-door %02d", tc.Name, did)
			}
			out = append(out, DoorInfo{
				Index:           tc.GID*config.TEIndexStride + did,
				DoorID:          fmt.Sprintf("%02d%02d", tc.GID, did),
				Address:         addr,
				GID:             tc.GID,
				DID:             did,
				Name:            name,
				Active:          !tc.Disabled,
				AccessEnabled:   did != tc.DID || strings.Contains(strings.ToLower(tc.Model), "ac3") || strings.Contains(strings.ToLower(tc.Model), "accessctrl"),
				ControllerID:    tc.TerminalID(),
				ControllerAddr:  tc.TermProtoAddress(),
				ControllerName:  tc.Name,
				ControllerIP:    tc.IP,
				ControllerModel: tc.Model,
				Source:          doorSourceConfigOnly,
			})
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].GID != out[j].GID {
			return out[i].GID < out[j].GID
		}
		if out[i].DID != out[j].DID {
			return out[i].DID < out[j].DID
		}
		return out[i].Index < out[j].Index
	})
	return out
}

// MatchDoor reports whether d matches a user-supplied door identifier
// (DoorID, TermProto Address, TEINDEX, or case-insensitive Name substring).
func MatchDoor(d DoorInfo, query string) bool {
	want := strings.TrimSpace(query)
	if want == "" {
		return true
	}
	if strings.EqualFold(d.DoorID, want) || d.Address == want || strconv.Itoa(d.Index) == want {
		return true
	}
	return strings.Contains(strings.ToLower(d.Name), strings.ToLower(want))
}

// MatchDoorController reports whether d is controlled by the terminal matching query
// (ControllerID, ControllerAddr, ControllerName, or ControllerIP).
func MatchDoorController(d DoorInfo, query string) bool {
	want := strings.TrimSpace(query)
	if want == "" {
		return true
	}
	return strings.EqualFold(d.ControllerID, want) ||
		d.ControllerAddr == want ||
		strings.EqualFold(d.ControllerIP, want) ||
		strings.Contains(strings.ToLower(d.ControllerName), strings.ToLower(want))
}
