package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
)

func TestRecoverMiddlewareRespectsCommittedStreamingHeaders(t *testing.T) {
	t.Parallel()
	srv := NewServer("", "test", &fakeDaemon{}, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	t.Run("panic before header returns 500 JSON", func(t *testing.T) {
		t.Parallel()
		h := srv.recoverMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("boom before header")
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/ping", nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "internal server error") {
			t.Fatalf("body = %q, want internal server error", rec.Body.String())
		}
	})

	t.Run("panic after committed stream header does not inject error JSON", func(t *testing.T) {
		t.Parallel()
		h := srv.recoverMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			rc := http.NewResponseController(w)
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{\"seq\":1}\n"))
			if err := rc.Flush(); err != nil {
				t.Errorf("ResponseController.Flush through trackingResponseWriter failed: %v", err)
			}
			panic("mid-stream boom")
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/events", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if rec.Body.String() != "{\"seq\":1}\n" {
			t.Fatalf("body = %q, want clean NDJSON frame without injected error", rec.Body.String())
		}
	})
}

func TestTerminalInfoFromConfigClonesDSTOverrideAndColor(t *testing.T) {
	t.Parallel()
	forcedLegacy := false
	tc := config.TerminalConfig{
		Name:        "SiteA-0000",
		IP:          "192.0.2.10",
		Port:        config.DefaultUDPPort,
		GID:         0,
		DID:         0,
		Model:       "TimeTerm-9300",
		DSTExtended: &forcedLegacy,
		Color:       "#38bdf8",
	}
	ti := TerminalInfoFromConfig(tc, nil)
	if ti.DSTExtended {
		t.Fatalf("DSTExtended = true, want false (forced legacy override)")
	}
	if ti.DSTExtendedOverride == nil || *ti.DSTExtendedOverride {
		t.Fatalf("DSTExtendedOverride = %v, want &false", ti.DSTExtendedOverride)
	}
	if ti.Color != "#38bdf8" {
		t.Fatalf("Color = %q, want #38bdf8", ti.Color)
	}
	// Mutating the source pointer must not affect the DTO snapshot.
	forcedLegacy = true
	if *ti.DSTExtendedOverride {
		t.Fatal("DSTExtendedOverride aliased caller's *bool pointer")
	}

	autoTC := config.TerminalConfig{Name: "Auto", IP: "192.0.2.11", Model: "TimeTerm-9300"}
	autoTI := TerminalInfoFromConfig(autoTC, nil)
	if autoTI.DSTExtendedOverride != nil {
		t.Fatalf("auto DSTExtendedOverride = %v, want nil", autoTI.DSTExtendedOverride)
	}
	if !autoTI.DSTExtended {
		t.Fatal("auto DSTExtended = false, want true for TimeTerm-9300")
	}
}

func TestTerminalCRUDCanonicalIPConflictAndColorRoundTrip(t *testing.T) {
	t.Parallel()
	cfg := config.DefaultConfig()
	cfg.Terminals = nil
	d := &fullFakeDaemon{}
	d.cfg = cfg

	var mu sync.Mutex
	srv := NewServer("", "test", d, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.SetConfigMutator(func(_ context.Context, _, _, _ string, mutate func(*config.Config) error) (ReloadResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		next := d.cfg
		next.Terminals = append([]config.TerminalConfig(nil), d.cfg.Terminals...)
		if err := mutate(&next); err != nil {
			return ReloadResponse{}, err
		}
		next.ApplyDefaults()
		if err := next.Validate(); err != nil {
			return ReloadResponse{}, err
		}
		d.cfg = next
		return ReloadResponse{Total: len(next.Terminals)}, nil
	})
	handler := srv.Handler()

	send := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var r io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatalf("marshal request: %v", err)
			}
			r = bytes.NewReader(raw)
		}
		req := httptest.NewRequestWithContext(t.Context(), method, path, r)
		req.Header.Set(HeaderActor, "admin@example.com")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	forcedFalse := false
	if rr := send(http.MethodPost, "/v1/config/terminals", config.TerminalConfig{
		Name:        "T1",
		IP:          "192.0.2.10",
		Port:        config.DefaultUDPPort,
		GID:         0,
		DID:         1,
		DSTExtended: &forcedFalse,
		Color:       "#38BDF8",
	}); rr.Code != http.StatusOK {
		t.Fatalf("CreateTerminal T1 = %d (%s), want 200", rr.Code, rr.Body.String())
	}

	// Verify normalized lowercase color and preserved explicit DST override.
	listRec := send(http.MethodGet, "/v1/terminals", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /v1/terminals = %d", listRec.Code)
	}
	var listResp TerminalsResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("unmarshal terminals: %v", err)
	}
	if len(listResp.Terminals) != 1 || listResp.Terminals[0].Color != "#38bdf8" ||
		listResp.Terminals[0].DSTExtendedOverride == nil || *listResp.Terminals[0].DSTExtendedOverride {
		t.Fatalf("unexpected terminal DTO after create: %+v", listResp.Terminals)
	}

	// Canonical IPv4-mapped IPv6 and whitespace-padded duplicates must return 409 Conflict.
	for _, dupIP := range []string{"::ffff:192.0.2.10", " 192.0.2.10 "} {
		rr := send(http.MethodPost, "/v1/config/terminals", config.TerminalConfig{
			Name: "Dup",
			IP:   dupIP,
			Port: config.DefaultUDPPort,
			GID:  0,
			DID:  2,
		})
		if rr.Code != http.StatusConflict {
			t.Fatalf("CreateTerminal(ip=%q) = %d (%s), want 409 Conflict", dupIP, rr.Code, rr.Body.String())
		}
	}

	// Create second distinct terminal and verify update canonical IP conflict.
	if rr := send(http.MethodPost, "/v1/config/terminals", config.TerminalConfig{
		Name: "T2",
		IP:   "192.0.2.20",
		Port: config.DefaultUDPPort,
		GID:  0,
		DID:  2,
	}); rr.Code != http.StatusOK {
		t.Fatalf("CreateTerminal T2 = %d (%s), want 200", rr.Code, rr.Body.String())
	}
	if rr := send(http.MethodPut, "/v1/config/terminals/0002", config.TerminalConfig{
		Name: "T2",
		IP:   "::ffff:192.0.2.10",
		Port: config.DefaultUDPPort,
		GID:  0,
		DID:  2,
	}); rr.Code != http.StatusConflict {
		t.Fatalf("UpdateTerminal canonical IP collision = %d (%s), want 409 Conflict", rr.Code, rr.Body.String())
	}

	// Update T1 color and clear DST override back to auto (nil).
	if rr := send(http.MethodPut, "/v1/config/terminals/0001", config.TerminalConfig{
		Name:  "T1",
		IP:    "192.0.2.10",
		Port:  config.DefaultUDPPort,
		GID:   0,
		DID:   1,
		Color: "#34d399",
	}); rr.Code != http.StatusOK {
		t.Fatalf("UpdateTerminal T1 = %d (%s), want 200", rr.Code, rr.Body.String())
	}
	mu.Lock()
	terms := d.cfg.Terminals
	mu.Unlock()
	if len(terms) == 0 {
		t.Fatal("expected updated terminal in config")
	}
	got := terms[0]
	if got.Color != "#34d399" || got.DSTExtended != nil {
		t.Fatalf("updated T1 = (color=%q, dst=%v), want (#34d399, nil)", got.Color, got.DSTExtended)
	}
}

type blockingBadgeDB struct {
	started chan struct{}
	ctxErr  chan error
}

func (b *blockingBadgeDB) DBConfig() DBConfigResponse { return DBConfigResponse{Configured: true} }
func (b *blockingBadgeDB) DBHealth(context.Context) DBHealthResponse {
	return DBHealthResponse{Configured: true}
}
func (b *blockingBadgeDB) TriggerSync(context.Context) error { return nil }
func (b *blockingBadgeDB) ListSQLTerminals(context.Context) ([]timeaccess.Terminal, error) {
	return nil, nil
}

func (b *blockingBadgeDB) ListBadges(ctx context.Context) ([]timeaccess.BadgeDirectoryEntry, error) {
	close(b.started)
	<-ctx.Done()
	b.ctxErr <- ctx.Err()
	return nil, ctx.Err()
}

func TestServerStopCancelsCoalescedDBReadViaStopCtx(t *testing.T) {
	t.Parallel()
	db := &blockingBadgeDB{
		started: make(chan struct{}),
		ctxErr:  make(chan error, 1),
	}
	srv := NewServer("", "test", &fakeDaemon{}, db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handler := srv.Handler()

	respDone := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/db/badges", nil))
		var parsed apiError
		_ = json.Unmarshal(rec.Body.Bytes(), &parsed)
		respDone <- rec.Code
	}()

	select {
	case <-db.started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for DB read flight to start")
	}

	if err := srv.Stop(t.Context()); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	select {
	case err := <-db.ctxErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("in-flight DB ctx err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Server.Stop did not cancel in-flight DB read via stopCtx")
	}

	select {
	case code := <-respDone:
		if code != http.StatusInternalServerError {
			t.Fatalf("HTTP status = %d, want 500 after stop cancellation", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP handler did not return after Server.Stop")
	}
}
