package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultConfigValidates(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("DefaultConfig invalid: %v", err)
	}
	if len(cfg.Terminals) != 5 {
		t.Fatalf("len(Terminals)=%d, want 5", len(cfg.Terminals))
	}
	if got := cfg.Terminals[0].TerminalAddress(); got != "@@" {
		t.Fatalf("Terminals[0].TerminalAddress()=%q, want @@", got)
	}
	if got := cfg.Terminals[2].TerminalAddress(); got != "CA" {
		t.Fatalf("Terminals[2].TerminalAddress()=%q, want CA", got)
	}
}

func TestValidateRejectsDuplicatesAndBadValues(t *testing.T) {
	t.Parallel()
	cfg := DefaultConfig()
	cfg.Terminals[1].IP = cfg.Terminals[0].IP
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected duplicate IP validation error")
	}

	cfg2 := DefaultConfig()
	cfg2.BackupTime = "25:99"
	if err := cfg2.Validate(); err == nil {
		t.Fatal("expected invalid backup time error")
	}

	cfg3 := DefaultConfig()
	cfg3.HelperListen = "not-a-host-port"
	if err := cfg3.Validate(); err == nil {
		t.Fatal("expected invalid helper_listen error")
	}

	cfg4 := DefaultConfig()
	cfg4.Terminals[0].DeviceRangeStart = 9
	cfg4.Terminals[0].DeviceRangeEnd = 4
	if err := cfg4.Validate(); err == nil {
		t.Fatal("expected invalid device_range start > end error")
	}

	cfg5 := DefaultConfig()
	// Terminal 2 (GID=3, DID=1) overlapping Terminal 3 (GID=3, DID=2)
	cfg5.Terminals[2].DeviceRangeEnd = 2
	if err := cfg5.Validate(); err == nil {
		t.Fatal("expected overlapping sub-terminal range error")
	}
}

func TestImportStreamINIStripsPasswords(t *testing.T) {
	t.Parallel()
	ini := `
[GLOBAL]
HostIPAddress=192.0.2.10
Blacklist=X;S;Y;
FTPPassword=supersecret

[TERM_0000]
IPAddress=192.0.2.101
GID=0
DID=0
Port=30464
Type=AccessCtrl-9290
FTPUser=root
FTPPassword=plaintext_secret
TemporarilyDisabled=N

[TERM_OLD]
IPAddress=203.0.113.10
GID=2
DID=0
TemporarilyDisabled=Y
`
	p := filepath.Join(t.TempDir(), "stream01.ini")
	if err := os.WriteFile(p, []byte(ini), 0o600); err != nil {
		t.Fatalf("write ini: %v", err)
	}
	cfg, err := ImportStreamINI(p, "EXAMPLE", "STREAM01")
	if err != nil {
		t.Fatalf("ImportStreamINI failed: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("imported config invalid: %v", err)
	}
	if len(cfg.Terminals) != 2 {
		t.Fatalf("len(Terminals)=%d, want 2", len(cfg.Terminals))
	}
	if cfg.HostIP != "192.0.2.10" {
		t.Fatalf("HostIP=%q, want 192.0.2.10", cfg.HostIP)
	}
	if len(cfg.AppPush.Blacklist) != 3 {
		t.Fatalf("Blacklist=%v, want 3 entries", cfg.AppPush.Blacklist)
	}
}

func TestImportStreamINISerialAndFlags(t *testing.T) {
	t.Parallel()
	ini := `[HOST]
HostIPAddress=192.0.2.10
UDPPort=30464

[NETWORKADAPTER_0100]
AdapterIPAddress=192.0.2.102
BPS=9600
Databits=7
Parity=Even
Stopbits=1
SerialInterfaceType=1
SubterminalSupportEnabled=Y
SubterminalsRange=16

[TERMINAL_0100]
Name=SiteA-AC-0100
NetworkAdapter=NETWORKADAPTER_0100
GID=1
DID=0
ProgramNumber=666-00-X-001
`
	p := filepath.Join(t.TempDir(), "stream01.ini")
	if err := os.WriteFile(p, []byte(ini), 0o600); err != nil {
		t.Fatalf("write ini: %v", err)
	}
	cfg, err := ImportStreamINI(p, "EXAMPLE", "STREAM01")
	if err != nil {
		t.Fatalf("ImportStreamINI: %v", err)
	}
	if len(cfg.Terminals) != 1 {
		t.Fatalf("len(Terminals)=%d, want 1", len(cfg.Terminals))
	}
	term := cfg.Terminals[0]
	if term.BPS != 9600 || term.Mode != Mode7E1 || term.Type != TypeRS485FourWire || term.Flags != FlagSubtermSupport || term.DeviceRangeEnd != 16 {
		t.Fatalf("unexpected imported serial/flags config: %+v", term)
	}
}

func TestImportStreamINILongLineExceeding64KiB(t *testing.T) {
	t.Parallel()
	longComment := "; " + strings.Repeat("A", 80*1024) + "\n"
	ini := longComment + "[HOST]\nHostIPAddress=192.0.2.10\nUDPPort=30464\n\n[TERMINAL_0000]\nName=LongLineTerm\nIPAddress=192.0.2.101\nGID=0\nDID=0\n"
	p := filepath.Join(t.TempDir(), "longline.ini")
	if err := os.WriteFile(p, []byte(ini), 0o600); err != nil {
		t.Fatalf("write longline.ini: %v", err)
	}
	cfg, err := ImportStreamINI(p, "EXAMPLE", "STREAM01")
	if err != nil {
		t.Fatalf("ImportStreamINI(80KiB line): %v", err)
	}
	if len(cfg.Terminals) != 1 || cfg.Terminals[0].Name != "LongLineTerm" {
		t.Fatalf("unexpected terminals: %+v", cfg.Terminals)
	}
}

func TestTerminalColorValidationAndNormalization(t *testing.T) {
	t.Parallel()
	base := func(color string, disabled bool) Config {
		c := Config{
			ClientName: "EXAMPLE",
			StreamName: "STREAM01",
			Terminals: []TerminalConfig{{
				Name:     "Gate-01",
				IP:       "192.0.2.10",
				Port:     DefaultUDPPort,
				GID:      0,
				DID:      0,
				Color:    color,
				Disabled: disabled,
			}},
		}
		c.ApplyDefaults()
		return c
	}

	c := base("  #38BDF8  ", false)
	if c.Terminals[0].Color != "#38bdf8" {
		t.Fatalf("normalized color = %q, want #38bdf8", c.Terminals[0].Color)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate(valid color): %v", err)
	}

	if err := base("", false).Validate(); err != nil {
		t.Fatalf("Validate(empty color): %v", err)
	}

	for _, bad := range []string{"red", "#fff", "38bdf8", "#38bdfg", "#38bdf800"} {
		for _, disabled := range []bool{false, true} {
			if err := base(bad, disabled).Validate(); err == nil {
				t.Fatalf("Validate(color=%q, disabled=%v) succeeded, want error", bad, disabled)
			}
		}
	}
}
