package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	adkrb "github.com/otuschhoff/adkit/kerberos"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/adapters/timeaccess/engine"
	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/recorder"
	"github.com/otuschhoff/seki/web/auth"
)

type fakeControlClient struct {
	panicOnPing          bool
	syncCalls            int
	resetCalls           int
	lastActor            string
	crudErr              error
	dbHealthErr          error
	auditConfigEntries   []audit.ConfigEntry
	auditTerminalEntries []audit.TerminalEntry
	streamEvents         []control.Event
	streamBlock          <-chan struct{}
}

func (f *fakeControlClient) Ping(context.Context) (control.PingResponse, error) {
	if f.panicOnPing {
		panic("simulated control panic")
	}
	return control.PingResponse{Status: "ok", Version: "0.6.0", ClientName: "EXAMPLE", StreamName: "STREAM01"}, nil
}

func (f *fakeControlClient) ListTerminals(context.Context) ([]control.TerminalInfo, error) {
	return []control.TerminalInfo{{TerminalID: "0000", Address: "@@", Name: "SiteA-AC", Online: true}}, nil
}

func (f *fakeControlClient) GetTerminal(_ context.Context, id string) (control.TerminalInfo, error) {
	if id == "missing" {
		return control.TerminalInfo{}, &control.APIError{StatusCode: http.StatusNotFound, Message: "terminal not found"}
	}
	return control.TerminalInfo{TerminalID: id, Address: "@@", Name: "SiteA-AC"}, nil
}

func (f *fakeControlClient) ProbeTerminals(_ context.Context, _ string) ([]control.TerminalProbeResult, error) {
	return []control.TerminalProbeResult{{TerminalID: "0000", Reachable: true}}, nil
}

func (f *fakeControlClient) ProbeTerminalsWithOptions(ctx context.Context, id string, _ control.ProbeOptions) ([]control.TerminalProbeResult, error) {
	return f.ProbeTerminals(ctx, id)
}

func (f *fakeControlClient) ResetTerminal(_ context.Context, id string) (control.TerminalResetResponse, error) {
	f.resetCalls++
	return control.TerminalResetResponse{TerminalID: id, Address: "@@", ResetSent: true}, nil
}

func (f *fakeControlClient) DBConfig(context.Context) (control.DBConfigResponse, error) {
	return control.DBConfigResponse{Configured: true, Database: "TimeAccess"}, nil
}

func (f *fakeControlClient) DBHealth(context.Context) (control.DBHealthResponse, error) {
	if f.dbHealthErr != nil {
		return control.DBHealthResponse{}, f.dbHealthErr
	}
	return control.DBHealthResponse{Configured: true, Reachable: true}, nil
}

func (f *fakeControlClient) TriggerDBSync(context.Context) error {
	f.syncCalls++
	return nil
}

func (f *fakeControlClient) ListBadges(context.Context) ([]timeaccess.BadgeDirectoryEntry, error) {
	return []timeaccess.BadgeDirectoryEntry{{BadgeID: "00113", DisplayName: "Alice"}}, nil
}

func (f *fakeControlClient) ListDoors(context.Context) ([]control.DoorInfo, error) {
	return []control.DoorInfo{{DoorID: "0001", Address: "@A", Name: "Main"}}, nil
}

func (f *fakeControlClient) ListGroups(context.Context) ([]control.AccessGroupInfo, error) {
	return []control.AccessGroupInfo{{ID: 1, Name: "All Doors", Active: true}}, nil
}

func (f *fakeControlClient) ListOrders(context.Context) (control.OrdersResponse, error) {
	return control.OrdersResponse{}, nil
}

func (f *fakeControlClient) StreamEvents(ctx context.Context, _ control.EventStreamOptions, onEvent func(control.Event) error) error {
	for _, ev := range f.streamEvents {
		if err := onEvent(ev); err != nil {
			return err
		}
	}
	if f.streamBlock != nil {
		select {
		case <-f.streamBlock:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (f *fakeControlClient) RecordingStatus(context.Context) (recorder.Status, error) {
	return recorder.Status{Enabled: false}, nil
}

func (f *fakeControlClient) SetRecordingConfig(_ context.Context, req control.RecordingConfigRequest) (recorder.Status, error) {
	en := false
	if req.Enabled != nil {
		en = *req.Enabled
	}
	return recorder.Status{Enabled: en}, nil
}

func (f *fakeControlClient) RecordingFiles(context.Context) ([]recorder.FileInfo, error) {
	return nil, nil
}

func (f *fakeControlClient) RecordingEntries(context.Context, string, int, string) ([]recorder.Entry, error) {
	return nil, nil
}

func (f *fakeControlClient) AuditStatus(context.Context) (audit.Status, error) {
	return audit.Status{ConfigEnabled: true}, nil
}

func (f *fakeControlClient) SetAuditConfig(_ context.Context, req control.AuditConfigRequest) (audit.Status, error) {
	en := false
	if req.ConfigEnabled != nil {
		en = *req.ConfigEnabled
	}
	return audit.Status{ConfigEnabled: en}, nil
}

func (f *fakeControlClient) AuditFiles(context.Context, string) ([]audit.FileInfo, error) {
	return nil, nil
}

func (f *fakeControlClient) AuditConfigEntries(context.Context, string, int, string, string, string) ([]audit.ConfigEntry, error) {
	return f.auditConfigEntries, nil
}

func (f *fakeControlClient) AuditTerminalEntries(context.Context, string, int, string, string, string) ([]audit.TerminalEntry, error) {
	return f.auditTerminalEntries, nil
}

func (f *fakeControlClient) AuditSQLEntries(context.Context, string, int, string, bool) ([]audit.SQLEntry, error) {
	return nil, nil
}

func (f *fakeControlClient) AuditBridgeEntries(context.Context, string, int, string, bool) ([]audit.BridgeEntry, error) {
	return nil, nil
}

func (f *fakeControlClient) Jobs(context.Context) ([]engine.JobStatus, error) {
	return []engine.JobStatus{{ID: engine.ComponentDayCalc, Name: "Daily Time & Break Engine", LastStatus: "idle"}}, nil
}

func (f *fakeControlClient) JobRuns(context.Context, string, int) ([]engine.JobRun, error) {
	return []engine.JobRun{}, nil
}

func (f *fakeControlClient) SetJobConfig(_ context.Context, id string, upd engine.JobConfigUpdate) (engine.JobStatus, error) {
	st := engine.JobStatus{ID: id, LastStatus: "idle"}
	if upd.Enabled != nil {
		st.Enabled = *upd.Enabled
	}
	if upd.DryRun != nil {
		st.DryRun = *upd.DryRun
	}
	return st, nil
}

func (f *fakeControlClient) TriggerJob(_ context.Context, id string, dryRun *bool) (engine.JobRun, error) {
	dr := false
	if dryRun != nil {
		dr = *dryRun
	}
	return engine.JobRun{RunID: "run-1", Component: id, Trigger: "manual", DryRun: dr, Status: "ok"}, nil
}

func (f *fakeControlClient) TerminalMode(context.Context) (control.TerminalModeResponse, error) {
	return control.TerminalModeResponse{TerminalMode: "active"}, nil
}

func (f *fakeControlClient) SetTerminalMode(_ context.Context, mode string) (control.TerminalModeResponse, error) {
	return control.TerminalModeResponse{TerminalMode: mode, ReadOnly: mode == "read-only"}, nil
}

func (f *fakeControlClient) ListPendingChanges(context.Context, string) ([]seki.PendingChange, error) {
	return nil, nil
}

func (f *fakeControlClient) GetPendingChange(_ context.Context, id string) (seki.PendingChange, error) {
	return seki.PendingChange{ID: id, Status: seki.PendingStatusPending}, nil
}

func (f *fakeControlClient) ApprovePendingChange(_ context.Context, id, _ string) (seki.PendingChange, error) {
	return seki.PendingChange{ID: id, Status: seki.PendingStatusApplied}, nil
}

func (f *fakeControlClient) RejectPendingChange(_ context.Context, id, _ string) (seki.PendingChange, error) {
	return seki.PendingChange{ID: id, Status: seki.PendingStatusRejected}, nil
}

func (f *fakeControlClient) AcceptPendingBaseline(_ context.Context, id, _ string) (seki.PendingChange, error) {
	return seki.PendingChange{ID: id, Status: seki.PendingStatusBaselined}, nil
}

func (f *fakeControlClient) recordCRUD(ctx context.Context) (control.ReloadResponse, error) {
	f.lastActor = control.ActorFromContext(ctx)
	if f.crudErr != nil {
		return control.ReloadResponse{}, f.crudErr
	}
	return control.ReloadResponse{Added: 1, Total: 1}, nil
}

func (f *fakeControlClient) CreateTerminal(ctx context.Context, _ config.TerminalConfig) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) UpdateTerminal(ctx context.Context, _ string, _ config.TerminalConfig) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) DeleteTerminal(ctx context.Context, _ string) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) CreateDoor(ctx context.Context, _ config.DoorConfig) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) UpdateDoor(ctx context.Context, _ string, _ config.DoorConfig) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) DeleteDoor(ctx context.Context, _ string) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) CreateAccessGroup(ctx context.Context, _ config.AccessGroupConfig) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) UpdateAccessGroup(ctx context.Context, _ int, _ config.AccessGroupConfig) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) DeleteAccessGroup(ctx context.Context, _ int) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) CreateAccessRule(ctx context.Context, _ config.AccessRuleConfig) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) UpdateAccessRule(ctx context.Context, _ string, _ config.AccessRuleConfig) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func (f *fakeControlClient) DeleteAccessRule(ctx context.Context, _ string) (control.ReloadResponse, error) {
	return f.recordCRUD(ctx)
}

func newTestWebServer(t *testing.T, ctrl *fakeControlClient) (*Server, *auth.SessionStore, http.Handler) {
	t.Helper()
	cfg := DefaultConfig()
	sessions := auth.NewSessionStore(auth.SessionStoreOptions{
		CookieName:   cfg.Session.CookieName,
		SecureCookie: true,
	})
	srv, err := NewServer(t.Context(), ServerOptions{
		Config:   cfg,
		Control:  ctrl,
		Version:  "0.6.0-test",
		Sessions: sessions,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, sessions, srv.Handler()
}

func TestServerSecurityHeadersRBACCSRFAndLogout(t *testing.T) {
	t.Parallel()

	ctrl := &fakeControlClient{}
	_, sessions, handler := newTestWebServer(t, ctrl)

	viewerTok, err := sessions.Create(auth.Identity{Subject: "v1", Username: "viewer@corp.example.com", Role: auth.RoleViewer, Provider: "oidc"})
	if err != nil {
		t.Fatal(err)
	}
	operatorTok, err := sessions.Create(auth.Identity{Subject: "o1", Username: "operator@corp.example.com", Role: auth.RoleOperator, Provider: "oidc"})
	if err != nil {
		t.Fatal(err)
	}
	adminTok, err := sessions.Create(auth.Identity{Subject: "a1", Username: "admin@corp.example.com", Role: auth.RoleAdmin, Provider: "oidc"})
	if err != nil {
		t.Fatal(err)
	}

	doReq := func(method, path, token, body string, withCSRF bool) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		if token != "" {
			req.AddCookie(&http.Cookie{Name: DefaultSecureCookieName, Value: token})
		}
		if withCSRF {
			req.Header.Set(csrfHeaderName, csrfHeaderValue)
			req.Header.Set("Origin", DefaultExternalURL)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	// 1. Security headers + unauthenticated healthz & auth providers discovery.
	hz := doReq(http.MethodGet, "/healthz", "", "", false)
	if hz.Code != http.StatusOK ||
		hz.Header().Get("X-Frame-Options") != "DENY" ||
		hz.Header().Get("X-Content-Type-Options") != "nosniff" ||
		hz.Header().Get("Strict-Transport-Security") == "" ||
		!strings.Contains(hz.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("missing security headers on /healthz: code=%d hdr=%v", hz.Code, hz.Header())
	}
	prov := doReq(http.MethodGet, "/auth/providers", "", "", false)
	if prov.Code != http.StatusOK || !strings.Contains(prov.Body.String(), `"oidc":true`) {
		t.Fatalf("/auth/providers = (%d, %q)", prov.Code, prov.Body.String())
	}

	// 2. Unauthenticated API call returns 401.
	if rr := doReq(http.MethodGet, "/api/v1/ping", "", "", false); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/v1/ping = %d, want 401", rr.Code)
	}

	// 3. Viewer can read all read-only endpoints + probe, but gets 403 on Admin routes.
	for _, p := range []string{
		"/api/v1/me", "/api/v1/ping", "/api/v1/terminals", "/api/v1/terminals/0000",
		"/api/v1/doors", "/api/v1/groups", "/api/v1/badges", "/api/v1/orders",
		"/api/v1/db/config", "/api/v1/db/health", "/api/v1/recording/status",
		"/api/v1/recording/files", "/api/v1/recording/entries",
		"/api/v1/audit/status", "/api/v1/audit/files", "/api/v1/audit/config-entries", "/api/v1/audit/terminal-entries",
	} {
		if rr := doReq(http.MethodGet, p, viewerTok, "", false); rr.Code != http.StatusOK {
			t.Errorf("viewer GET %s = %d, want 200 (body=%q)", p, rr.Code, rr.Body.String())
		}
	}
	if rr := doReq(http.MethodPost, "/api/v1/terminals/probe", viewerTok, "", true); rr.Code != http.StatusOK {
		t.Fatalf("viewer POST /api/v1/terminals/probe = %d, want 200", rr.Code)
	}
	for _, forbiddenPath := range []string{
		"/api/v1/terminals/0000/reset",
		"/api/v1/db/sync",
		"/api/v1/pending/chg-1/approve",
		"/api/v1/pending/chg-1/reject",
		"/api/v1/pending/chg-1/baseline",
		"/api/v1/jobs/j1/trigger",
		"/api/v1/mode",
		"/api/v1/recording/config",
		"/api/v1/audit/config",
		"/api/v1/jobs/j1/config",
		"/api/v1/debug/bundle",
	} {
		if rr := doReq(http.MethodPost, forbiddenPath, viewerTok, `{}`, true); rr.Code != http.StatusForbidden {
			t.Errorf("viewer POST %s = %d, want 403", forbiddenPath, rr.Code)
		}
	}

	// 3b. Operator can execute operational actions (pending decisions, terminal reset, DB sync, job trigger)
	// but is forbidden (403) on admin-only routes (mode switch, config CRUD, job/audit/recorder config, bundle).
	for _, opAllowed := range []struct {
		path string
		body string
	}{
		{"/api/v1/pending/chg-1/approve", `{"note":"ok"}`},
		{"/api/v1/pending/chg-1/reject", `{"note":"no"}`},
		{"/api/v1/pending/chg-1/baseline", `{"note":"base"}`},
		{"/api/v1/terminals/0000/reset", ``},
		{"/api/v1/db/sync", ``},
		{"/api/v1/jobs/j1/trigger", `{}`},
	} {
		if rr := doReq(http.MethodPost, opAllowed.path, operatorTok, opAllowed.body, true); rr.Code != http.StatusOK {
			t.Errorf("operator POST %s = %d, want 200 (body=%q)", opAllowed.path, rr.Code, rr.Body.String())
		}
	}
	ctrl.syncCalls = 0
	ctrl.resetCalls = 0
	for _, adminOnly := range []string{
		"/api/v1/mode",
		"/api/v1/recording/config",
		"/api/v1/audit/config",
		"/api/v1/jobs/j1/config",
		"/api/v1/config/terminals",
		"/api/v1/debug/bundle",
	} {
		if rr := doReq(http.MethodPost, adminOnly, operatorTok, `{}`, true); rr.Code != http.StatusForbidden {
			t.Errorf("operator POST %s = %d, want 403", adminOnly, rr.Code)
		}
	}

	// 4. CSRF protections reject missing header, cross-site Sec-Fetch-Site, and wrong Origin.
	if rr := doReq(http.MethodPost, "/api/v1/db/sync", adminTok, "", false); rr.Code != http.StatusForbidden {
		t.Fatalf("POST without CSRF header = %d, want 403", rr.Code)
	}
	crossReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/db/sync", nil)
	crossReq.AddCookie(&http.Cookie{Name: DefaultSecureCookieName, Value: adminTok})
	crossReq.Header.Set(csrfHeaderName, csrfHeaderValue)
	crossReq.Header.Set("Origin", "https://evil.example.com")
	crossRR := httptest.NewRecorder()
	handler.ServeHTTP(crossRR, crossReq)
	if crossRR.Code != http.StatusForbidden {
		t.Fatalf("POST with evil Origin = %d, want 403", crossRR.Code)
	}

	// 5. Admin mutations succeed with CSRF + strict JSON decoding rejects garbage/unknown/oversized.
	if rr := doReq(http.MethodPost, "/api/v1/db/sync", adminTok, "", true); rr.Code != http.StatusOK || ctrl.syncCalls != 1 {
		t.Fatalf("admin POST /api/v1/db/sync = (%d, syncCalls=%d)", rr.Code, ctrl.syncCalls)
	}
	if rr := doReq(http.MethodPost, "/api/v1/terminals/0000/reset", adminTok, "", true); rr.Code != http.StatusOK || ctrl.resetCalls != 1 {
		t.Fatalf("admin POST /api/v1/terminals/0000/reset = (%d, resetCalls=%d)", rr.Code, ctrl.resetCalls)
	}
	if rr := doReq(http.MethodPost, "/api/v1/recording/config", adminTok, `{"enabled":true}`, true); rr.Code != http.StatusOK {
		t.Fatalf("admin POST /api/v1/recording/config = %d, want 200", rr.Code)
	}
	if rr := doReq(http.MethodPost, "/api/v1/recording/config", adminTok, `{"enabled":true} trailing`, true); rr.Code != http.StatusBadRequest {
		t.Fatalf("trailing JSON = %d, want 400", rr.Code)
	}
	if rr := doReq(http.MethodPost, "/api/v1/audit/config", adminTok, `{"unknown":1}`, true); rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown JSON field = %d, want 400", rr.Code)
	}
	oversized := `{"config_enabled":true}` + strings.Repeat(" ", maxAPIRequestBytes+64)
	if rr := doReq(http.MethodPost, "/api/v1/audit/config", adminTok, oversized, true); rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON body = %d, want 413", rr.Code)
	}

	// 6. Panic recovery returns sanitized 500 JSON without leaking stack trace.
	ctrl.panicOnPing = true
	panicRR := doReq(http.MethodGet, "/api/v1/ping", viewerTok, "", false)
	if panicRR.Code != http.StatusInternalServerError || strings.Contains(panicRR.Body.String(), "goroutine") {
		t.Fatalf("panic recovery = (%d, %q), want sanitized 500", panicRR.Code, panicRR.Body.String())
	}
	ctrl.panicOnPing = false

	// 7. Upstream 404 propagates cleanly (not flattened to 502) and unbounded limits return 400.
	if rr := doReq(http.MethodGet, "/api/v1/terminals/missing", viewerTok, "", false); rr.Code != http.StatusNotFound {
		t.Fatalf("GET /api/v1/terminals/missing = %d, want 404", rr.Code)
	}
	for _, p := range []string{"/api/v1/recording/entries?limit=999999", "/api/v1/audit/config-entries?limit=999999", "/api/v1/audit/terminal-entries?limit=-5"} {
		if rr := doReq(http.MethodGet, p, viewerTok, "", false); rr.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400", p, rr.Code)
		}
	}

	// 8. Logout revokes session server-side so subsequent /api/v1/me returns 401.
	if rr := doReq(http.MethodPost, "/auth/logout", viewerTok, "", true); rr.Code != http.StatusOK {
		t.Fatalf("POST /auth/logout = %d, want 200", rr.Code)
	}
	if rr := doReq(http.MethodGet, "/api/v1/me", viewerTok, "", false); rr.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/me after logout = %d, want 401", rr.Code)
	}
}

func TestServerEventsSSEAndCapacityLimit(t *testing.T) {
	t.Parallel()

	ctrl := &fakeControlClient{
		streamEvents: []control.Event{
			{Seq: 42, Timestamp: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC), Level: "INFO", Component: "termproto", Message: "terminal online\nline2"},
		},
	}
	srv, sessions, handler := newTestWebServer(t, ctrl)
	tok, err := sessions.Create(auth.Identity{Subject: "v1", Username: "viewer", Role: auth.RoleViewer, Provider: "oidc"})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/events?history=10&level=info", nil)
	req.AddCookie(&http.Cookie{Name: DefaultSecureCookieName, Value: tok})
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK || !strings.HasPrefix(rr.Header().Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE status=%d content-type=%q", rr.Code, rr.Header().Get("Content-Type"))
	}
	body := rr.Body.String()
	if !strings.Contains(body, "event: log\nid: 42\ndata: ") || !strings.Contains(body, "terminal online") {
		t.Fatalf("unexpected SSE payload:\n%s", body)
	}
	// Verify JSON data payload inside SSE line is valid.
	for line := range strings.SplitSeq(body, "\n") {
		if raw, ok := strings.CutPrefix(line, "data: "); ok {
			var ev control.Event
			if err := json.Unmarshal([]byte(raw), &ev); err != nil || ev.Seq != 42 {
				t.Fatalf("invalid SSE JSON event %q: %v", raw, err)
			}
		}
	}

	// Exhaust SSE semaphore and confirm 503 fail-closed.
	for range maxSSESubscribers {
		srv.sseSem <- struct{}{}
	}
	defer func() {
		for range maxSSESubscribers {
			<-srv.sseSem
		}
	}()
	fullReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/events", nil)
	fullReq.AddCookie(&http.Cookie{Name: DefaultSecureCookieName, Value: tok})
	fullRR := httptest.NewRecorder()
	handler.ServeHTTP(fullRR, fullReq)
	if fullRR.Code != http.StatusServiceUnavailable {
		t.Fatalf("SSE at max capacity = %d, want 503", fullRR.Code)
	}
}

func TestServerConfigCRUDRBACActorAndStatusPropagation(t *testing.T) {
	t.Parallel()

	ctrl := &fakeControlClient{}
	_, sessions, handler := newTestWebServer(t, ctrl)
	viewerTok, _ := sessions.Create(auth.Identity{Subject: "v1", Username: "viewer@corp.example.com", Role: auth.RoleViewer, Provider: "oidc"})
	adminTok, _ := sessions.Create(auth.Identity{Subject: "a1", Username: "admin@corp.example.com", Role: auth.RoleAdmin, Provider: "oidc"})

	send := func(method, path, tok, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: DefaultSecureCookieName, Value: tok})
		req.Header.Set(csrfHeaderName, csrfHeaderValue)
		req.Header.Set("Origin", DefaultExternalURL)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	// 1. Viewer is forbidden from all config CRUD routes.
	if rr := send(http.MethodPost, "/api/v1/config/terminals", viewerTok, `{"name":"T1","ip":"192.0.2.101"}`); rr.Code != http.StatusForbidden {
		t.Fatalf("viewer POST /api/v1/config/terminals = %d, want 403", rr.Code)
	}

	// 2. Admin succeeds across all 4 resource CRUD families and forwards X-Seki-Actor.
	crudCalls := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/api/v1/config/terminals", `{"name":"T2","ip":"192.0.2.102","gid":1,"did":0}`},
		{http.MethodPut, "/api/v1/config/terminals/0100", `{"name":"T2b","ip":"192.0.2.102","gid":1,"did":0}`},
		{http.MethodDelete, "/api/v1/config/terminals/0100", ``},
		{http.MethodPost, "/api/v1/config/doors", `{"name":"Lab","gid":0,"did":2}`},
		{http.MethodPut, "/api/v1/config/doors/0002", `{"name":"Lab2","gid":0,"did":2}`},
		{http.MethodDelete, "/api/v1/config/doors/0002", ``},
		{http.MethodPost, "/api/v1/config/groups", `{"id":10,"code":"10","name":"Ops"}`},
		{http.MethodPut, "/api/v1/config/groups/10", `{"id":10,"code":"10","name":"SecOps"}`},
		{http.MethodDelete, "/api/v1/config/groups/10", ``},
		{http.MethodPost, "/api/v1/config/rules", `{"id":"r1","group_id":10,"door":"*","from":"00:00","to":"23:59","day_mask":"1111111"}`},
		{http.MethodPut, "/api/v1/config/rules/r1", `{"id":"r1","group_id":10,"door":"*","from":"06:00","to":"20:00","day_mask":"1111100"}`},
		{http.MethodDelete, "/api/v1/config/rules/r1", ``},
	}
	for _, tc := range crudCalls {
		ctrl.lastActor = ""
		rr := send(tc.method, tc.path, adminTok, tc.body)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s %s = %d, want 200 (body=%q)", tc.method, tc.path, rr.Code, rr.Body.String())
		}
		if ctrl.lastActor != "admin@corp.example.com (oidc)" {
			t.Fatalf("%s %s actor = %q, want %q", tc.method, tc.path, ctrl.lastActor, "admin@corp.example.com (oidc)")
		}
	}

	// 3. Upstream APIError status codes (409 Conflict, 404 Not Found, 400 Bad Request) propagate cleanly.
	for _, code := range []int{http.StatusConflict, http.StatusNotFound, http.StatusBadRequest} {
		ctrl.crudErr = &control.APIError{StatusCode: code, Message: "upstream error"}
		if rr := send(http.MethodPost, "/api/v1/config/terminals", adminTok, `{"name":"Dup","ip":"192.0.2.101"}`); rr.Code != code {
			t.Fatalf("expected propagated status %d, got %d", code, rr.Code)
		}
	}
	ctrl.crudErr = nil
	if rr := send(http.MethodDelete, "/api/v1/config/groups/notanumber", adminTok, ``); rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid group id status = %d, want 400", rr.Code)
	}
}

type stubKeytabRotator struct {
	status adkrb.RotationStatus
	result adkrb.RotationResult
	err    error
	calls  int
}

func (s *stubKeytabRotator) StartPasswordRotation() error { return nil }
func (s *stubKeytabRotator) RotatePassword(context.Context) (adkrb.RotationResult, error) {
	s.calls++
	if s.err != nil {
		return adkrb.RotationResult{}, s.err
	}
	s.status.CurrentKVNO = s.result.NewKVNO
	s.status.LastRotatedAt = s.result.RotatedAt
	return s.result, nil
}

func (s *stubKeytabRotator) RotatePasswordIfDue(ctx context.Context) (adkrb.RotationResult, error) {
	return s.RotatePassword(ctx)
}
func (s *stubKeytabRotator) RotationStatus() adkrb.RotationStatus { return s.status }
func (s *stubKeytabRotator) Close(context.Context) error          { return nil }

func TestServerKeytabRotationEndpointsRBACAndReload(t *testing.T) {
	t.Parallel()

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	rot := &stubKeytabRotator{
		status: adkrb.RotationStatus{
			Enabled:      true,
			Background:   true,
			Interval:     30 * 24 * time.Hour,
			Principal:    "svc_sekiweb",
			Realm:        "CORP.EXAMPLE.COM",
			CurrentKVNO:  3,
			KeyTimestamp: now.Add(-48 * time.Hour),
		},
		result: adkrb.RotationResult{
			Rotated:       true,
			Principal:     "svc_sekiweb",
			Realm:         "CORP.EXAMPLE.COM",
			PreviousKVNO:  3,
			NewKVNO:       4,
			RotatedAt:     now,
			KPasswdServer: "dc01.corp.example.com:464",
		},
	}
	reloads := 0
	cfg := DefaultConfig()
	cfg.Auth.KeytabRotation = KeytabRotationConfig{
		Enabled:    true,
		Domain:     "corp.example.com",
		KeytabFile: "/etc/seki/sekiweb.keytab",
		Principal:  "svc_sekiweb",
	}
	sessions := auth.NewSessionStore(auth.SessionStoreOptions{
		CookieName:   cfg.Session.CookieName,
		SecureCookie: true,
	})
	srv, err := NewServer(t.Context(), ServerOptions{
		Config:        cfg,
		Control:       &fakeControlClient{},
		Version:       "0.7.0-test",
		Sessions:      sessions,
		KeytabRotator: rot,
		ReloadKeytab: func() error {
			reloads++
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	handler := srv.Handler()

	viewerTok, _ := sessions.Create(auth.Identity{Subject: "v1", Username: "viewer@corp.example.com", Role: auth.RoleViewer, Provider: "oidc"})
	opTok, _ := sessions.Create(auth.Identity{Subject: "o1", Username: "op@corp.example.com", Role: auth.RoleOperator, Provider: "oidc"})
	adminTok, _ := sessions.Create(auth.Identity{Subject: "a1", Username: "admin@corp.example.com", Role: auth.RoleAdmin, Provider: "oidc"})

	send := func(method, path, tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		req.AddCookie(&http.Cookie{Name: DefaultSecureCookieName, Value: tok})
		if method == http.MethodPost {
			req.Header.Set(csrfHeaderName, csrfHeaderValue)
			req.Header.Set("Origin", DefaultExternalURL)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		rr := httptest.NewRecorder()
		handler.ServeHTTP(rr, req)
		return rr
	}

	// 1. Viewer can inspect redacted rotation status.
	stRR := send(http.MethodGet, "/api/v1/auth/keytab-rotation", viewerTok)
	if stRR.Code != http.StatusOK || !strings.Contains(stRR.Body.String(), `"current_kvno":3`) || !strings.Contains(stRR.Body.String(), `"svc_sekiweb"`) {
		t.Fatalf("GET keytab-rotation = (%d, %q)", stRR.Code, stRR.Body.String())
	}

	// 2. Viewer and Operator are forbidden (403) from forcing keytab rotation.
	for _, tok := range []string{viewerTok, opTok} {
		if rr := send(http.MethodPost, "/api/v1/auth/keytab-rotation/rotate", tok); rr.Code != http.StatusForbidden {
			t.Fatalf("non-admin POST rotate = %d, want 403", rr.Code)
		}
	}

	// 3. Admin rotates keytab and triggers acceptor Reload().
	rotRR := send(http.MethodPost, "/api/v1/auth/keytab-rotation/rotate", adminTok)
	if rotRR.Code != http.StatusOK || !strings.Contains(rotRR.Body.String(), `"new_kvno":4`) || reloads != 1 || rot.calls != 1 {
		t.Fatalf("admin POST rotate = (%d, reloads=%d, calls=%d, body=%q)", rotRR.Code, reloads, rot.calls, rotRR.Body.String())
	}

	// 4. Rotation failure returns 502 Bad Gateway.
	rot.err = errors.New("kpasswd unreachable")
	if failRR := send(http.MethodPost, "/api/v1/auth/keytab-rotation/rotate", adminTok); failRR.Code != http.StatusBadGateway {
		t.Fatalf("failed POST rotate = %d, want 502", failRR.Code)
	}

	// 5. Server without rotator returns 503 Service Unavailable on rotate.
	_, disabledSessions, disabledHandler := newTestWebServer(t, &fakeControlClient{})
	disAdminTok, _ := disabledSessions.Create(auth.Identity{Subject: "a2", Username: "admin@corp.example.com", Role: auth.RoleAdmin, Provider: "oidc"})
	disReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/auth/keytab-rotation/rotate", nil)
	disReq.AddCookie(&http.Cookie{Name: DefaultSecureCookieName, Value: disAdminTok})
	disReq.Header.Set(csrfHeaderName, csrfHeaderValue)
	disReq.Header.Set("Origin", DefaultExternalURL)
	disReq.Header.Set("Sec-Fetch-Site", "same-origin")
	disRR := httptest.NewRecorder()
	disabledHandler.ServeHTTP(disRR, disReq)
	if disRR.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled POST rotate = %d, want 503", disRR.Code)
	}
}

type panickingSSEWriter struct {
	http.ResponseWriter
}

func (p panickingSSEWriter) Write([]byte) (int, error) { panic("broken SSE pipe") }
func (p panickingSSEWriter) Flush()                    {}

func TestWriteErrorJSONSanitizesControlChars(t *testing.T) {
	t.Parallel()
	rr := httptest.NewRecorder()
	writeErrorJSON(rr, http.StatusBadRequest, "  line1\r\nline2\nline3  ")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rr.Code)
	}
	var got apiError
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal error body: %v", err)
	}
	if got.Error != "line1  line2 line3" {
		t.Fatalf("sanitized error = %q, want %q", got.Error, "line1  line2 line3")
	}

	rrClean := httptest.NewRecorder()
	writeErrorJSON(rrClean, http.StatusNotFound, "not found")
	var gotClean apiError
	if err := json.Unmarshal(rrClean.Body.Bytes(), &gotClean); err != nil || gotClean.Error != "not found" {
		t.Fatalf("clean error = (%+v, %v), want not found", gotClean, err)
	}
}

func TestSSEHeartbeatRecoversAndLogsPanic(t *testing.T) {
	t.Parallel()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var mu sync.Mutex
	pw := panickingSSEWriter{ResponseWriter: httptest.NewRecorder()}
	done := startSSEHeartbeat(ctx, cancel, logger, 5*time.Millisecond, pw, pw, &mu)

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("startSSEHeartbeat did not exit after panic")
	}
	if ctx.Err() == nil {
		t.Fatal("expected stream context to be cancelled on heartbeat panic")
	}
	if !strings.Contains(logBuf.String(), "panic recovered in SSE heartbeat") || !strings.Contains(logBuf.String(), "broken SSE pipe") {
		t.Fatalf("expected logged heartbeat panic, got: %q", logBuf.String())
	}
}
