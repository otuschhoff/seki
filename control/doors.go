package control

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/termproto"
)

const (
	doorSourceSQLAndConfig = "sql+config"
	doorSourceSQLOnly      = "sql-only"
	doorSourceConfigOnly   = "config-only"
)

func hasSubTerminalRange(tc config.TerminalConfig) bool {
	return tc.DeviceRangeEnd > tc.DeviceRangeStart || tc.DeviceRangeStart > 0
}

func findDoorController(terminals []config.TerminalConfig, ref string, gid, did int) *config.TerminalConfig {
	if q := strings.TrimSpace(ref); q != "" {
		for i := range terminals {
			tc := &terminals[i]
			if tc.TerminalID() == q || tc.TerminalAddress() == q || tc.IP == q || strings.EqualFold(tc.Name, q) {
				return tc
			}
		}
	}
	for i := range terminals {
		tc := &terminals[i]
		if tc.GID != gid {
			continue
		}
		if tc.DID == did || (hasSubTerminalRange(*tc) && did >= tc.DeviceRangeStart && did <= tc.DeviceRangeEnd) {
			return tc
		}
	}
	return nil
}

func applyControllerMeta(di *DoorInfo, ctrl *config.TerminalConfig) {
	di.Active = di.Active && !ctrl.Disabled
	di.ControllerID = ctrl.TerminalID()
	di.ControllerAddr = ctrl.TerminalAddress()
	di.ControllerName = ctrl.Name
	di.ControllerIP = ctrl.IP
	di.ControllerModel = ctrl.Model
}

func applyDoorOverride(di *DoorInfo, dc config.DoorConfig) {
	if name := strings.TrimSpace(dc.Name); name != "" {
		di.Name = name
	}
	if typ := strings.TrimSpace(dc.Type); typ != "" {
		di.Type = typ
	}
	if dc.AccessEnabled != nil {
		di.AccessEnabled = *dc.AccessEnabled
	}
	if dc.Disabled {
		di.Active = false
	}
	di.Source = doorSourceSQLAndConfig
}

func appendSQLDoorMappings(
	out []DoorInfo,
	sqlTerms []timeaccess.Terminal,
	doorOverrides map[string]config.DoorConfig,
	terminals []config.TerminalConfig,
	seenAddr map[string]struct{},
) []DoorInfo {
	for _, st := range sqlTerms {
		if strings.EqualFold(strings.TrimSpace(st.Type), "Gruppe") {
			continue
		}
		addr, gid, did, ok := st.TerminalAddress()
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
		ctrlRef := ""
		if hasOverride {
			ctrlRef = dc.Controller
		}
		if ctrl := findDoorController(terminals, ctrlRef, gid, did); ctrl != nil {
			applyControllerMeta(&di, ctrl)
			di.Source = doorSourceSQLAndConfig
		}
		if hasOverride {
			applyDoorOverride(&di, dc)
		}
		out = append(out, di)
	}
	return out
}

func appendConfigDoorMappings(
	out []DoorInfo,
	doors []config.DoorConfig,
	terminals []config.TerminalConfig,
	seenAddr map[string]struct{},
) []DoorInfo {
	for _, dc := range doors {
		addr, err := termproto.FormatAddress(dc.GID, dc.DID)
		if err != nil {
			continue
		}
		if _, exists := seenAddr[addr]; exists {
			continue
		}
		seenAddr[addr] = struct{}{}
		accessEnabled := true
		if dc.AccessEnabled != nil {
			accessEnabled = *dc.AccessEnabled
		}
		di := DoorInfo{
			Index:         dc.GID*config.TEIndexStride + dc.DID,
			DoorID:        dc.DoorID(),
			Address:       addr,
			GID:           dc.GID,
			DID:           dc.DID,
			Name:          strings.TrimSpace(dc.Name),
			Type:          strings.TrimSpace(dc.Type),
			Active:        !dc.Disabled,
			AccessEnabled: accessEnabled,
			Source:        doorSourceConfigOnly,
		}
		if ctrl := findDoorController(terminals, dc.Controller, dc.GID, dc.DID); ctrl != nil {
			applyControllerMeta(&di, ctrl)
			if di.Name == "" {
				di.Name = fmt.Sprintf("%s door %02d", ctrl.Name, dc.DID)
			}
		}
		out = append(out, di)
	}
	return out
}

func controllerDoorDIDs(tc config.TerminalConfig) []int {
	if !hasSubTerminalRange(tc) {
		return []int{tc.DID}
	}
	dids := make([]int, 0, tc.DeviceRangeEnd-tc.DeviceRangeStart+2)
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
	return dids
}

func appendControllerSlotDoors(
	out []DoorInfo,
	terminals []config.TerminalConfig,
	seenAddr map[string]struct{},
) []DoorInfo {
	for _, tc := range terminals {
		modelLow := strings.ToLower(tc.Model)
		modelAccess := strings.Contains(modelLow, "ac3") || strings.Contains(modelLow, "accessctrl") ||
			strings.Contains(modelLow, "92 90") || strings.Contains(modelLow, "9290")
		for _, did := range controllerDoorDIDs(tc) {
			addr, err := termproto.FormatAddress(tc.GID, did)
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
			di := DoorInfo{
				Index:         tc.GID*config.TEIndexStride + did,
				DoorID:        fmt.Sprintf("%02d%02d", tc.GID, did),
				Address:       addr,
				GID:           tc.GID,
				DID:           did,
				Name:          name,
				Active:        true,
				AccessEnabled: did != tc.DID || modelAccess,
				Source:        doorSourceConfigOnly,
			}
			applyControllerMeta(&di, &tc)
			out = append(out, di)
		}
	}
	return out
}

// BuildDoorMappings merges configured TermProto controllers (cfg.Terminals) with
// optional TimeAccess SQL dbo.TERMINALS rows to produce a sorted bidirectional map
// between individual doors/readers and the physical controllers that drive them.
//
// When sqlTerms is nil/empty (e.g. without --bridge-config), all configured
// RS-485 sub-terminal slots from cfg.Terminals are still emitted as config-only
// entries so door-to-terminal topology remains inspectable offline.
func BuildDoorMappings(cfg config.Config, sqlTerms []timeaccess.Terminal) []DoorInfo {
	doorOverrides := make(map[string]config.DoorConfig, len(cfg.Doors))
	for _, dc := range cfg.Doors {
		doorOverrides[dc.TerminalAddress()] = dc
	}

	seenAddr := make(map[string]struct{}, len(sqlTerms)+len(cfg.Doors))
	out := make([]DoorInfo, 0, len(sqlTerms)+len(cfg.Doors)+len(cfg.Terminals))
	out = appendSQLDoorMappings(out, sqlTerms, doorOverrides, cfg.Terminals, seenAddr)
	out = appendConfigDoorMappings(out, cfg.Doors, cfg.Terminals, seenAddr)
	out = appendControllerSlotDoors(out, cfg.Terminals, seenAddr)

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
