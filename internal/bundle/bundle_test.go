package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/audit"
)

func TestSanitizeErrorConformity(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		in      string
		secrets []string
		keep    []string
	}{
		{
			name:    "URL userinfo password",
			in:      "dial sqlserver://svc:TopSecret!1@sql.corp.example.com:1433?database=db",
			secrets: []string{"TopSecret!1"},
			keep:    []string{"sqlserver://svc:[REDACTED]@sql.corp.example.com:1433"},
		},
		{
			name:    "ODBC + query + Bearer + Basic",
			in:      "pwd=Secret1;password=Secret2&token=Tok3&api_key=Key4 Authorization: Bearer Jwt5 Basic QWRtaW46UGFzcw==",
			secrets: []string{"Secret1", "Secret2", "Tok3", "Key4", "Jwt5", "QWRtaW46UGFzcw=="},
			keep:    []string{"pwd=[REDACTED]", "password=[REDACTED]", "token=[REDACTED]", "api_key=[REDACTED]", "Bearer [REDACTED]", "Basic [REDACTED]"},
		},
		{
			name:    "URL without password preserved",
			in:      "dial sqlserver://svc@sql.corp.example.com:1433?authenticator=krb5",
			secrets: nil,
			keep:    []string{"sqlserver://svc@sql.corp.example.com:1433?authenticator=krb5"},
		},
	}
	for _, tc := range cases {
		got := SanitizeError(tc.in)
		for _, sec := range tc.secrets {
			if strings.Contains(got, sec) {
				t.Errorf("%s: secret %q leaked into %q", tc.name, sec, got)
			}
		}
		for _, want := range tc.keep {
			if !strings.Contains(got, want) {
				t.Errorf("%s: expected %q in %q", tc.name, want, got)
			}
		}
	}
}

func TestBuildTarGzAndPIIRedaction(t *testing.T) {
	t.Parallel()

	cfgIn := []audit.ConfigEntry{{TerminalID: "0000", Badge: "00113", Details: "badge=00113"}}
	cfgOut := RedactConfigAuditEntries(cfgIn)
	if cfgIn[0].Badge != "00113" || cfgOut[0].Badge != RedactedPlaceholder || cfgOut[0].Details != RedactedPlaceholder {
		t.Fatalf("config redaction mutated input or missed field: in=%+v out=%+v", cfgIn, cfgOut)
	}

	termIn := []audit.TerminalEntry{{TerminalID: "0000", Badge: "00113", Raw: "RAW-00113"}}
	termOut := RedactTerminalAuditEntries(termIn)
	if termIn[0].Badge != "00113" || termOut[0].Badge != RedactedPlaceholder || termOut[0].Raw != RedactedPlaceholder {
		t.Fatalf("terminal redaction mutated input or missed field: in=%+v out=%+v", termIn, termOut)
	}

	var files []File
	errs := make(map[string]string)
	AppendJSON(&files, errs, "ok.json", map[string]int{"n": 1}, nil)
	AppendJSON(&files, errs, "fail.json", nil, errors.New("token=SecretToken99"))
	if len(files) != 1 || strings.Contains(errs["fail.json"], "SecretToken99") {
		t.Fatalf("AppendJSON unexpected result: files=%d errs=%v", len(files), errs)
	}

	raw, err := BuildTarGz(files, time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("BuildTarGz: %v", err)
	}
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = gr.Close() }()
	tr := tar.NewReader(gr)
	hdr, err := tr.Next()
	if err != nil {
		t.Fatalf("tar next: %v", err)
	}
	if hdr.Name != "ok.json" || hdr.Mode != FilePerm {
		t.Fatalf("unexpected tar header: name=%q mode=%o", hdr.Name, hdr.Mode)
	}
	body, err := io.ReadAll(tr)
	if err != nil || !strings.Contains(string(body), `"n": 1`) {
		t.Fatalf("unexpected tar body: %q err=%v", string(body), err)
	}
}
