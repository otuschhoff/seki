package observability

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/otuschhoff/seki/internal/TermProto"
)

type stubHealth struct{ items []TermProto.TerminalHealth }

func (s stubHealth) StreamHealth() []TermProto.TerminalHealth { return s.items }

type stubOrdMetrics struct{ tot, fail uint64 }

func (s stubOrdMetrics) Metrics() (uint64, uint64) { return s.tot, s.fail }

type stubPushMetrics struct{ sp, pu, fi, er uint64 }

func (s stubPushMetrics) Metrics() (uint64, uint64, uint64, uint64) { return s.sp, s.pu, s.fi, s.er }

func TestHealthAndMetricsHandlers(t *testing.T) {
	t.Parallel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewServer(
		"",
		stubHealth{items: []TermProto.TerminalHealth{{Name: "SiteA-AC-0000", TerminalID: "0000", IP: "192.0.2.101", Online: true, PacketsIn: 12}}},
		stubOrdMetrics{tot: 5, fail: 1},
		stubPushMetrics{sp: 10, pu: 9, fi: 2, er: 1},
		logger,
	)

	// /healthz
	rec := httptest.NewRecorder()
	srv.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/healthz status=%d, want 200", rec.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid /healthz JSON: %v", err)
	}
	if payload["status"] != "ok" {
		t.Fatalf("unexpected health status: %v", payload["status"])
	}

	// /metrics
	rec2 := httptest.NewRecorder()
	srv.handleMetrics(rec2, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec2.Body.String()
	for _, want := range []string{
		`seki_terminal_online{terminal="SiteA-AC-0000",tid="0000",ip="192.0.2.101"} 1`,
		`seki_orders_total 5`,
		`seki_orders_failed_total 1`,
		`seki_bookings_spooled_total 10`,
		`seki_bookings_pushed_total 9`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/metrics missing %q in:\n%s", want, body)
		}
	}
}
