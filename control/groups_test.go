package control

import (
	"testing"

	"github.com/otuschhoff/seki/adapters/timeaccess"
)

func TestFormatDayMask(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in   string
		want string
	}{
		{"1111111", "Mon-Sun"},
		{"1111100", "Mon-Fri"},
		{"1111110", "Mon-Sat"},
		{"0000011", "Sat-Sun"},
		{"0000000", "None"},
		{"", "None"},
		{"1010100", "Mon,Wed,Fri"},
	}
	for _, tc := range cases {
		if got := FormatDayMask(tc.in); got != tc.want {
			t.Errorf("FormatDayMask(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestBuildAccessGroups(t *testing.T) {
	t.Parallel()
	groups := []TimeAccess.AccessGroup{
		{ID: 1, Code: "1", Name: "All Access"},
		{ID: 12, Code: "12", Name: "IT Server Room"},
		{ID: 13, Code: "22", Name: "XDisabled"},
		{ID: 66, Code: "89", Name: "Deleted Group", Deleted: true},
		{ID: 99, Code: "99", Name: "Empty Group"},
	}
	rules := []TimeAccess.AccessRule{
		{GroupID: 1, GroupCode: "1", TerminalIdx: 32123, FromHHMM: "00:00", ToHHMM: "23:59", DayMask: "1111111", ValidFrom: "2020-01-01"},
		{GroupID: 12, GroupCode: "12", TerminalIdx: 1, FromHHMM: "00:00", ToHHMM: "23:59", DayMask: "1111111", ValidFrom: "2025-03-13"},
		{GroupID: 12, GroupCode: "12", TerminalIdx: 256, FromHHMM: "06:00", ToHHMM: "20:00", DayMask: "1111100", ValidFrom: "2025-03-13"},
		{GroupID: 13, GroupCode: "22", TerminalIdx: 1, FromHHMM: "10:00", ToHHMM: "10:01", DayMask: "0000000", ValidFrom: "2018-07-17"},
	}
	badges := []TimeAccess.BadgeDirectoryEntry{
		{BadgeID: "00113", DisplayName: "Mustermann", AccessGroup: "12", Active: true},
		{BadgeID: "0", DisplayName: "Inactive", AccessGroup: "12", Active: false},
	}
	doors := []DoorInfo{
		{Index: 1, DoorID: "0001", Address: "@A", Name: "Haupteingang", Active: true, AccessEnabled: true, ControllerID: "0000", ControllerName: "SiteA-AC"},
		{Index: 256, DoorID: "0100", Address: "A@", Name: "Serverraum", Active: true, AccessEnabled: true, ControllerID: "0100", ControllerName: "SiteA-SR"},
	}

	got := BuildAccessGroups(groups, rules, badges, doors, nil, nil)
	if len(got) != 5 {
		t.Fatalf("len(got) = %d, want 5", len(got))
	}

	byID := make(map[int]AccessGroupInfo, len(got))
	for _, g := range got {
		byID[g.ID] = g
	}

	if g := byID[1]; !g.AllDoors || g.DoorCount != 2 || g.State != AccessGroupStateActive || !g.Active {
		t.Fatalf("group 1 = %+v", g)
	}
	if g := byID[12]; g.ActiveBadges != 1 || g.UsersTotal != 2 || g.DoorCount != 2 || g.Schedule != "2 windows" || g.State != AccessGroupStateActive {
		t.Fatalf("group 12 = %+v", g)
	}
	if g := byID[13]; g.State != AccessGroupStateNoSchedule || g.Active {
		t.Fatalf("group 13 = %+v", g)
	}
	if g := byID[66]; g.State != AccessGroupStateDeleted || g.Active {
		t.Fatalf("group 66 = %+v", g)
	}
	if g := byID[99]; g.State != AccessGroupStateNoRules || g.Active {
		t.Fatalf("group 99 = %+v", g)
	}
}

func TestDoorMatchesRule(t *testing.T) {
	t.Parallel()
	subDoor := DoorInfo{Index: 257, GID: 1, DID: 1, AccessEnabled: true}
	otherSub := DoorInfo{Index: 258, GID: 1, DID: 2, AccessEnabled: true}
	noAccess := DoorInfo{Index: 512, GID: 2, DID: 0, AccessEnabled: false}

	ctrlRule := AccessGroupDoorRule{TerminalIdx: 256, SubReader: "1000000000000000"}
	if ok, via := DoorMatchesRule(subDoor, ctrlRule); !ok || via != "sub-reader" {
		t.Fatalf("subDoor match = (%v, %q), want (true, sub-reader)", ok, via)
	}
	if ok, _ := DoorMatchesRule(otherSub, ctrlRule); ok {
		t.Fatal("otherSub should not match bitmask 1000...")
	}

	directRule := AccessGroupDoorRule{TerminalIdx: 257}
	if ok, via := DoorMatchesRule(subDoor, directRule); !ok || via != "direct" {
		t.Fatalf("direct match = (%v, %q), want (true, direct)", ok, via)
	}

	wildRule := AccessGroupDoorRule{TerminalIdx: 32123, Wildcard: true}
	if ok, via := DoorMatchesRule(subDoor, wildRule); !ok || via != "wildcard" {
		t.Fatalf("wildcard match = (%v, %q), want (true, wildcard)", ok, via)
	}
	if ok, _ := DoorMatchesRule(noAccess, wildRule); ok {
		t.Fatal("door with AccessEnabled=false should not match wildcard rule")
	}

	// Non-zero-DID controller (e.g. TEINDEX=1290, GID=5 DID=10) with ZUL04=1 -> TEINDEX=1294.
	mhdDoor := DoorInfo{Index: 1294, GID: 5, DID: 14, AccessEnabled: true}
	mhdRule := AccessGroupDoorRule{TerminalIdx: 1290, SubReader: "1111100000000000"}
	if ok, via := DoorMatchesRule(mhdDoor, mhdRule); !ok || via != "sub-reader" {
		t.Fatalf("mhdDoor match = (%v, %q), want (true, sub-reader)", ok, via)
	}
}

func TestBuildAccessGroupsExpandsSubReaderMask(t *testing.T) {
	t.Parallel()
	groups := []TimeAccess.AccessGroup{{ID: 7, Code: "20", Name: "Guests"}}
	rules := []TimeAccess.AccessRule{
		{GroupID: 7, GroupCode: "20", TerminalIdx: 256, FromHHMM: "06:00", ToHHMM: "21:00", DayMask: "1111100", SubReader: "0011000000000000", ValidFrom: "2026-12-10"},
		{GroupID: 7, GroupCode: "20", TerminalIdx: 1290, FromHHMM: "06:00", ToHHMM: "21:00", DayMask: "1111100", SubReader: "0001000000000000", ValidFrom: "2026-12-10"},
	}
	doors := []DoorInfo{
		{Index: 259, DoorID: "0103", Address: "AC", Name: "Haupteingang", Active: true, AccessEnabled: true, ControllerID: "0100", ControllerName: "TERMINAL_0100"},
		{Index: 260, DoorID: "0104", Address: "AD", Name: "Konferenzraeume", Active: true, AccessEnabled: true, ControllerID: "0100", ControllerName: "TERMINAL_0100"},
		{Index: 1294, DoorID: "0514", Address: "EN", Name: "Comms Room", Active: true, AccessEnabled: true},
	}

	got := BuildAccessGroups(groups, rules, nil, doors, nil, nil)
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	g := got[0]
	if g.DoorCount != 3 || g.RuleCount != 2 || len(g.Doors) != 3 {
		t.Fatalf("DoorCount=%d RuleCount=%d len(Doors)=%d, want 3/2/3", g.DoorCount, g.RuleCount, len(g.Doors))
	}
	if g.Doors[0].DoorID != "0103" || g.Doors[1].DoorID != "0104" || g.Doors[2].DoorID != "0514" {
		t.Fatalf("unexpected expanded doors: %+v", g.Doors)
	}
}
