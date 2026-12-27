package config

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseDayMaskConformity(t *testing.T) {
	t.Parallel()
	okCases := []struct {
		spec string
		want string
	}{
		{"", DayMaskAll},
		{"1010101", "1010101"},
		{"all", DayMaskAll},
		{"Mon-Sun", DayMaskAll},
		{"weekdays", DayMaskWeekdays},
		{"Mon-Sat", DayMaskMonSat},
		{"weekend", DayMaskWeekend},
		{"None", DayMaskNone},
		{"off", DayMaskNone},
		{"Mo-Fr", DayMaskWeekdays},
		{"Di,Do,So", "0101001"},
		{"Mon-Wed, Fri", "1110100"},
	}
	for _, tc := range okCases {
		got, err := ParseDayMask(tc.spec)
		if err != nil || got != tc.want {
			t.Errorf("ParseDayMask(%q) = (%q, %v), want (%q, nil)", tc.spec, got, err, tc.want)
		}
	}

	badCases := []string{
		" , , ",
		"Fri-Mon",
		"Funday",
		"1010102",
		"Mon-Bogus",
	}
	for _, spec := range badCases {
		if got, err := ParseDayMask(spec); err == nil {
			t.Errorf("ParseDayMask(%q) unexpectedly succeeded with %q", spec, got)
		}
	}
}

func TestValidateCanonicalIPv4MappedDuplicateAndAccessHelpers(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.Terminals = []TerminalConfig{
		{Name: "T1", IP: "10.0.0.5", Port: DefaultUDPPort, GID: 0, DID: 0},
		{Name: "T2", IP: "::ffff:10.0.0.5", Port: DefaultUDPPort, GID: 1, DID: 0},
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate terminal IP") {
		t.Fatalf("expected duplicate IP error for IPv4-mapped IPv6, got %v", err)
	}

	// DoorConfig, AccessRuleConfig, TerminalConfig, and Config path/timezone helpers.
	dc := DoorConfig{GID: 1, DID: 3}
	if dc.TermProtoAddress() != "AC" || dc.DoorID() != "0103" {
		t.Fatalf("unexpected DoorConfig helpers: addr=%q id=%q", dc.TermProtoAddress(), dc.DoorID())
	}
	r := AccessRuleConfig{GroupID: 4, Door: "0103"}
	if r.EffectiveID() != "cfg-4-0103" {
		t.Fatalf("EffectiveID = %q", r.EffectiveID())
	}
	r.ID = " custom-1 "
	if r.EffectiveID() != "custom-1" {
		t.Fatalf("EffectiveID(explicit) = %q", r.EffectiveID())
	}

	cfg.DataDir = "/var/lib/seki"
	if cfg.RecordingDir() != filepath.Join("/var/lib/seki", "recordings") {
		t.Fatalf("RecordingDir = %q", cfg.RecordingDir())
	}
	if cfg.AuditDir() != filepath.Join("/var/lib/seki", "audit") {
		t.Fatalf("AuditDir = %q", cfg.AuditDir())
	}
	if cfg.OrdersPath() != filepath.Join("/var/lib/seki", "orders.json") {
		t.Fatalf("OrdersPath = %q", cfg.OrdersPath())
	}
	cfg.Timezone = "Europe/Berlin"
	if cfg.Location().String() != "Europe/Berlin" {
		t.Fatalf("Location = %q", cfg.Location().String())
	}
	cfg.Timezone = "Invalid/NoSuchZone"
	if cfg.Location() != time.Local {
		t.Fatalf("invalid timezone should fall back to time.Local")
	}

	// IsDSTExtended heuristic & explicit override.
	if (TerminalConfig{ProgramNumber: "660-00-X-001"}).IsDSTExtended() {
		t.Fatal("660 controller should default to legacy 14-char DST")
	}
	if !(TerminalConfig{ProgramNumber: "666-00-X-001"}).IsDSTExtended() {
		t.Fatal("666 controller should default to extended 23-char DST")
	}
	forceTrue := true
	if !(TerminalConfig{ProgramNumber: "660-00-X-001", DSTExtended: &forceTrue}).IsDSTExtended() {
		t.Fatal("explicit DSTExtended=true must override 660 heuristic")
	}
	if (TerminalConfig{GID: 3, DID: 1}).TerminalID() != "0301" {
		t.Fatal("TerminalID mismatch")
	}
}

func TestYAMLStrictSecurityAndRoundTrip(t *testing.T) {
	t.Parallel()
	// Empty YAML document must fail cleanly (never nil, nil).
	var dst Config
	if err := UnmarshalConfig("test.yaml", []byte("   \n# comment only\n"), &dst); err == nil {
		t.Fatal("expected error for empty YAML document")
	}
	// Duplicate mapping key must fail.
	dupYAML := "client_name: \"A\"\nclient_name: \"B\"\n"
	if err := UnmarshalConfig("test.yaml", []byte(dupYAML), &dst); err == nil || !strings.Contains(err.Error(), "duplicate YAML key") {
		t.Fatalf("expected duplicate YAML key error, got %v", err)
	}
	// Unquoted required key must fail.
	unquotedYAML := "client_name: \"A\"\nstream_name: \"S\"\nhost_ip: 127.0.0.1\n"
	if err := UnmarshalConfig("test.yaml", []byte(unquotedYAML), &dst); err == nil || !strings.Contains(err.Error(), "must be a quoted string") {
		t.Fatalf("expected quoted string error for host_ip, got %v", err)
	}
	// Trailing JSON content must fail.
	if err := UnmarshalConfig("test.json", []byte(`{"client_name":"A"}{"extra":1}`), &dst); err == nil {
		t.Fatal("expected error for trailing JSON content")
	}

	// DefaultConfig YAML round-trip must succeed cleanly.
	orig := DefaultConfig()
	raw, err := MarshalYAML(orig)
	if err != nil {
		t.Fatalf("MarshalYAML: %v", err)
	}
	var round Config
	if err := UnmarshalConfig("round.yaml", raw, &round); err != nil {
		t.Fatalf("UnmarshalConfig round-trip: %v", err)
	}
	if round.ClientName != orig.ClientName || len(round.Terminals) != len(orig.Terminals) {
		t.Fatalf("YAML round-trip mismatch: got %+v", round)
	}
}
