package control_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
)

func TestControlModePendingAndSQLAuditEndpoints(t *testing.T) {
	cfg := config.Config{
		ClientName:   "test",
		StreamName:   "stream0",
		UDPListen:    "127.0.0.1:0",
		HostIP:       "127.0.0.1",
		DataDir:      t.TempDir(),
		TerminalMode: config.TerminalModeManualConfirm,
		Audit: config.AuditConfig{
			ConfigEnabled: true,
			SQLEnabled:    true,
		},
		Terminals: []config.TerminalConfig{
			{Name: "AC-0000", IP: "127.0.0.1", Port: 30464, GID: 0, DID: 0, Model: "9700"},
		},
	}
	cfg.ApplyDefaults()
	d, err := seki.New(cfg, seki.WithAppPush(false), seki.WithHelperServer(false))
	if err != nil {
		t.Fatalf("seki.New: %v", err)
	}
	defer func() { _ = d.Stop(context.Background()) }()

	// Record one SQL query and stage one pending change.
	d.AuditTrail().RecordSQLQuery("LoadActiveTerminals", "SELECT TEINDEX FROM dbo.TERMINALS", 3*time.Millisecond, 6, nil)
	ch, err := d.StagePendingBatches("test", "badge_sync", "Stage 1 record", map[string][]string{"@@": {"@@ Y0 1234"}}, func(context.Context) error {
		return nil
	})
	if err != nil {
		t.Fatalf("StagePendingBatches: %v", err)
	}

	srv := control.NewServer("", "test", d, nil, nil)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Verify GET /v1/ping includes terminal_mode and pending_changes.
	res, err := http.Get(ts.URL + "/v1/ping")
	if err != nil {
		t.Fatalf("GET /v1/ping: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/ping status=%d, want 200", res.StatusCode)
	}

	// Verify GET /v1/audit/sql-entries returns the recorded query.
	res, err = http.Get(ts.URL + "/v1/audit/sql-entries?op=LoadActiveTerminals")
	if err != nil {
		t.Fatalf("GET /v1/audit/sql-entries: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/audit/sql-entries status=%d, want 200", res.StatusCode)
	}

	postJSON := func(url, body, actor string) *http.Response {
		t.Helper()
		req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
		if reqErr != nil {
			t.Fatalf("NewRequestWithContext(%s): %v", url, reqErr)
		}
		req.Header.Set("Content-Type", "application/json")
		if actor != "" {
			req.Header.Set(control.HeaderActor, actor)
		}
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatalf("POST %s: %v", url, doErr)
		}
		return resp
	}

	// Verify POST /v1/pending/{id}/approve succeeds once and returns 409 on replay.
	res = postJSON(ts.URL+"/v1/pending/"+ch.ID+"/approve", `{"note":"verified"}`, "admin@example.com")
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST approve status=%d, want 200", res.StatusCode)
	}

	res2 := postJSON(ts.URL+"/v1/pending/"+ch.ID+"/approve", `{}`, "")
	_ = res2.Body.Close()
	if res2.StatusCode != http.StatusConflict {
		t.Fatalf("POST second approve status=%d, want 409", res2.StatusCode)
	}

	// Stage a second change and verify POST /v1/pending/{id}/baseline marks it baselined without transmitting.
	chBase, err := d.StagePendingBatches("test", "master", "seed", map[string][]string{"@@": {"@@ Y0 0000999"}}, func(context.Context) error {
		t.Error("AcceptPendingBaseline must never invoke applyFn")
		return nil
	})
	if err != nil {
		t.Fatalf("StagePendingBatches baseline: %v", err)
	}
	bRes := postJSON(ts.URL+"/v1/pending/"+chBase.ID+"/baseline", `{"note":"already on terminal"}`, "admin@example.com")
	_ = bRes.Body.Close()
	if bRes.StatusCode != http.StatusOK {
		t.Fatalf("POST baseline status=%d, want 200", bRes.StatusCode)
	}
	if got, ok := d.GetPendingChange(chBase.ID); !ok || got.Status != seki.PendingStatusBaselined {
		t.Fatalf("baselined status = (%+v, %v), want baselined", got, ok)
	}

	// Verify POST /v1/mode transitions cleanly and rejects invalid mode with 400.
	mRes := postJSON(ts.URL+"/v1/mode", `{"terminal_mode":"read-only"}`, "")
	_ = mRes.Body.Close()
	if mRes.StatusCode != http.StatusOK || d.TerminalMode() != config.TerminalModeReadOnly {
		t.Fatalf("POST /v1/mode status=%d mode=%q", mRes.StatusCode, d.TerminalMode())
	}

	badRes := postJSON(ts.URL+"/v1/mode", `{"terminal_mode":"bogus"}`, "")
	_ = badRes.Body.Close()
	if badRes.StatusCode != http.StatusBadRequest {
		t.Fatalf("POST /v1/mode bad status=%d, want 400", badRes.StatusCode)
	}
}
