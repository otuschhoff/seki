package web

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/web/auth"
)

func TestDebugBundleRBACRedactionAndCredentialScrubbing(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)
	fc := &fakeControlClient{
		dbHealthErr: errors.New("connect sqlserver://svc:SuperSecret99@sql.corp.example.com:1433?password=LeakMe123&token=Tok456 failed; Bearer MyJwt789"),
		auditConfigEntries: []audit.ConfigEntry{
			{
				Timestamp:  now,
				TerminalID: "0000",
				Badge:      "00113",
				Actor:      "admin@corp.example.com (oidc)",
				ChangeType: "config_update",
				Details:    "badge=00113 door=0100",
				AckStatus:  "ok",
			},
		},
		auditTerminalEntries: []audit.TerminalEntry{
			{
				Timestamp:  now.Add(time.Second),
				TerminalID: "0000",
				Badge:      "00113",
				EventType:  "access",
				Raw:        "RAW-SWIPE-00113",
			},
		},
	}

	_, sessions, h := newTestWebServer(t, fc)
	viewerTok, err := sessions.Create(auth.Identity{Subject: "v1", Username: "viewer@corp.example.com", Role: auth.RoleViewer, Provider: "oidc"})
	if err != nil {
		t.Fatal(err)
	}
	adminTok, err := sessions.Create(auth.Identity{Subject: "a1", Username: "admin@corp.example.com", Role: auth.RoleAdmin, Provider: "oidc"})
	if err != nil {
		t.Fatal(err)
	}
	viewerCookie := &http.Cookie{Name: DefaultSecureCookieName, Value: viewerTok}
	adminCookie := &http.Cookie{Name: DefaultSecureCookieName, Value: adminTok}

	doBundle := func(path string, cookie *http.Cookie, withCSRF bool) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, nil)
		req.AddCookie(cookie)
		if withCSRF {
			req.Header.Set("Origin", DefaultExternalURL)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set(csrfHeaderName, csrfHeaderValue)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	// Viewer must be rejected with 403.
	if rec := doBundle("/api/v1/debug/bundle", viewerCookie, true); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer bundle status = %d, want 403", rec.Code)
	}

	// Admin without CSRF must be rejected with 403.
	if rec := doBundle("/api/v1/debug/bundle", adminCookie, false); rec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF bundle status = %d, want 403", rec.Code)
	}

	// Admin with CSRF downloads redacted .tar.gz by default.
	recAdmin := doBundle("/api/v1/debug/bundle", adminCookie, true)
	if recAdmin.Code != http.StatusOK {
		t.Fatalf("admin bundle status = %d, want 200; body=%s", recAdmin.Code, recAdmin.Body.String())
	}
	if ct := recAdmin.Header().Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("Content-Type = %q, want application/gzip", ct)
	}
	if cd := recAdmin.Header().Get("Content-Disposition"); !strings.Contains(cd, "seki-bundle-") || !strings.HasSuffix(cd, `.tar.gz"`) {
		t.Fatalf("unexpected Content-Disposition = %q", cd)
	}

	archiveFiles := readTarGzFiles(t, recAdmin.Body.Bytes())
	metaRaw, ok := archiveFiles["meta.json"]
	if !ok {
		t.Fatalf("meta.json missing from archive")
	}
	for _, secret := range []string{"SuperSecret99", "LeakMe123", "Tok456", "MyJwt789"} {
		if strings.Contains(string(metaRaw), secret) {
			t.Fatalf("secret %q leaked into meta.json: %s", secret, string(metaRaw))
		}
	}
	var meta webBundleMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		t.Fatalf("unmarshal meta.json: %v", err)
	}
	if !meta.RedactPII || !strings.Contains(meta.Actor, "admin@corp.example.com") {
		t.Fatalf("unexpected meta.json: %+v", meta)
	}
	if strings.Contains(string(archiveFiles["audit_changes.json"]), "00113") {
		t.Fatalf("badge PII leaked into redacted audit_changes.json: %s", string(archiveFiles["audit_changes.json"]))
	}
	if strings.Contains(string(archiveFiles["audit_bookings.json"]), "RAW-SWIPE-00113") {
		t.Fatalf("raw swipe PII leaked into redacted audit_bookings.json: %s", string(archiveFiles["audit_bookings.json"]))
	}

	// Admin requesting redact_pii=false preserves audit badge values while STILL scrubbing credentials.
	recUnredacted := doBundle("/api/v1/debug/bundle?redact_pii=false&limit=10", adminCookie, true)
	if recUnredacted.Code != http.StatusOK {
		t.Fatalf("unredacted bundle status = %d, want 200", recUnredacted.Code)
	}
	unredactedFiles := readTarGzFiles(t, recUnredacted.Body.Bytes())
	if !strings.Contains(string(unredactedFiles["audit_changes.json"]), "00113") {
		t.Fatalf("expected unredacted badge in audit_changes.json: %s", string(unredactedFiles["audit_changes.json"]))
	}
	if strings.Contains(string(unredactedFiles["meta.json"]), "SuperSecret99") {
		t.Fatalf("credentials must remain scrubbed even when redact_pii=false")
	}

	// Reject out-of-range limit or bad redact_pii.
	for _, q := range []string{"?redact_pii=maybe", "?limit=-1", "?limit=99999"} {
		if recBad := doBundle("/api/v1/debug/bundle"+q, adminCookie, true); recBad.Code != http.StatusBadRequest {
			t.Fatalf("query %q status = %d, want 400", q, recBad.Code)
		}
	}
}

func readTarGzFiles(t *testing.T, raw []byte) map[string][]byte {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer func() { _ = gr.Close() }()
	tr := tar.NewReader(gr)
	out := make(map[string][]byte)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("tar read %q: %v", hdr.Name, err)
		}
		out[hdr.Name] = data
	}
	return out
}
