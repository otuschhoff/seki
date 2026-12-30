package control

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess/engine"
)

type stubEngineComp struct {
	id string
	fn func(ctx context.Context, dryRun bool) (engine.RunResult, error)
}

func (s *stubEngineComp) ID() string          { return s.id }
func (s *stubEngineComp) Name() string        { return "Test " + s.id }
func (s *stubEngineComp) Description() string { return "test" }
func (s *stubEngineComp) Run(ctx context.Context, dryRun bool, _ *slog.Logger) (engine.RunResult, error) {
	if s.fn != nil {
		return s.fn(ctx, dryRun)
	}
	return engine.RunResult{Items: 2, Summary: "done"}, nil
}

func TestServerJobsEndpointsAndLimitValidation(t *testing.T) {
	t.Parallel()
	eng := engine.NewEngine(time.UTC, slog.Default())
	if err := eng.Register(&stubEngineComp{id: "day_calc"}, engine.ComponentConfig{}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	srv := NewServer("", "test", nil, nil, slog.Default())
	srv.SetEngineProvider(eng)
	handler := srv.Handler()

	// 1. GET /v1/jobs lists registered component.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/jobs", http.NoBody))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"day_calc"`) {
		t.Fatalf("GET /v1/jobs = (%d, %q)", rec.Code, rec.Body.String())
	}

	// 2. POST /v1/jobs/day_calc/config toggles enabled & dry_run.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/jobs/day_calc/config", strings.NewReader(`{"enabled":true,"dry_run":true}`))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"enabled":true`) || !strings.Contains(rec.Body.String(), `"dry_run":true`) {
		t.Fatalf("POST /v1/jobs/day_calc/config = (%d, %q)", rec.Code, rec.Body.String())
	}

	// 3. POST /v1/jobs/day_calc/trigger runs job manually.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/jobs/day_calc/trigger", strings.NewReader(`{"dry_run":true}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"dry_run"`) {
		t.Fatalf("POST /v1/jobs/day_calc/trigger = (%d, %q)", rec.Code, rec.Body.String())
	}

	// 4. GET /v1/jobs/day_calc/runs returns history and strictly rejects invalid limits.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/jobs/day_calc/runs?limit=10", http.NoBody))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"trigger":"manual"`) {
		t.Fatalf("GET /v1/jobs/day_calc/runs = (%d, %q)", rec.Code, rec.Body.String())
	}
	for _, bad := range []string{"0", "-5", "999", "abc"} {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/jobs/day_calc/runs?limit="+bad, http.NoBody))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for limit=%s, got %d", bad, rec.Code)
		}
	}

	// 5. Unknown component returns 404.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/jobs/missing/trigger", http.NoBody))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown job, got %d", rec.Code)
	}
}
