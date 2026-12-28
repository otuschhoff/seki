package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestYAMLMarshalAndLoadRoundTrip(t *testing.T) {
	t.Parallel()
	orig := DefaultConfig()
	raw, err := MarshalYAML(orig)
	if err != nil {
		t.Fatalf("MarshalYAML: %v", err)
	}
	// Verify notorious fields are double-quoted in generated YAML.
	yamlText := string(raw)
	for _, want := range []string{
		`client_name: "EXAMPLE"`,
		`stream_name: "STREAM01"`,
		`nightly_backup_time: "04:00"`,
		`shutdown_operating_mode: "Offline"`,
		`program_number: "660-00-X-001"`,
		`program_number: "751-00-X-001"`,
	} {
		if !strings.Contains(yamlText, want) {
			t.Fatalf("expected %s in generated YAML:\n%s", want, yamlText)
		}
	}

	// Prepend a YAML comment to verify comments are accepted seamlessly.
	path := filepath.Join(t.TempDir(), "seki.yaml")
	if err := os.WriteFile(path, append([]byte("# Production STREAM01 config\n"), raw...), 0o600); err != nil {
		t.Fatalf("write yaml: %v", err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("Load YAML: %v", err)
	}
	if loaded.ClientName != orig.ClientName || loaded.StreamName != orig.StreamName || len(loaded.Terminals) != len(orig.Terminals) {
		t.Fatalf("round-trip mismatch: got %+v", loaded)
	}
	if loaded.Terminals[0].ProgramNumber != orig.Terminals[0].ProgramNumber {
		t.Fatalf("program_number mismatch: got %q want %q", loaded.Terminals[0].ProgramNumber, orig.Terminals[0].ProgramNumber)
	}
}

func TestYAMLRejectsUnquotedNotoriousFields(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name: "unquoted program_number",
			yaml: `
client_name: "EXAMPLE"
stream_name: "STREAM01"
terminals:
  - name: "SiteA"
    ip: "192.0.2.101"
    program_number: 0894
`,
			wantErr: `"program_number" must be a quoted string`,
		},
		{
			name: "unquoted nightly_backup_time",
			yaml: `
client_name: "EXAMPLE"
stream_name: "STREAM01"
nightly_backup_time: 04:00
terminals:
  - name: "SiteA"
    ip: "192.0.2.101"
`,
			wantErr: `"nightly_backup_time" must be a quoted string`,
		},
		{
			name: "unquoted ip",
			yaml: `
client_name: "EXAMPLE"
stream_name: "STREAM01"
terminals:
  - name: "SiteA"
    ip: 192.0.2.101
`,
			wantErr: `"ip" must be a quoted string`,
		},
		{
			name: "duplicate key",
			yaml: `
client_name: "EXAMPLE"
client_name: "OTHER"
stream_name: "STREAM01"
`,
			wantErr: `duplicate YAML key "client_name"`,
		},
		{
			name: "unknown field",
			yaml: `
client_name: "EXAMPLE"
stream_name: "STREAM01"
typo_field: true
`,
			wantErr: `unknown field "typo_field"`,
		},
		{
			name: "non-scalar key",
			yaml: `
[a, b]: "bad"
`,
			wantErr: `YAML mapping keys must be scalar strings`,
		},
		{
			name: "alias bomb exceeds node budget",
			yaml: `
a: &a ["x", "x", "x", "x", "x", "x", "x", "x", "x", "x"]
b: &b [*a, *a, *a, *a, *a, *a, *a, *a, *a, *a]
c: &c [*b, *b, *b, *b, *b, *b, *b, *b, *b, *b]
d: &d [*c, *c, *c, *c, *c, *c, *c, *c, *c, *c]
e: [*d, *d, *d, *d, *d, *d, *d, *d, *d, *d]
`,
			wantErr: `exceeds maximum node budget`,
		},
		{
			name: "multi-document YAML rejected",
			yaml: `
client_name: "EXAMPLE"
stream_name: "STREAM01"
---
client_name: "SECOND"
stream_name: "STREAM02"
`,
			wantErr: `unexpected trailing YAML document`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "bad.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Load() err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
