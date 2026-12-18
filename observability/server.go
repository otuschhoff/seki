// Package observability exposes Prometheus-format /metrics and JSON /healthz
// HTTP endpoints using only the Go standard library.
package observability

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/otuschhoff/seki/termproto"
)

const (
	httpReadHeaderTimeout = 5 * time.Second
	httpReadTimeout       = 5 * time.Second
	httpWriteTimeout      = 10 * time.Second
	httpIdleTimeout       = 60 * time.Second
	metricsInitBufSize    = 1024
)

// HealthSource supplies per-terminal runtime health snapshots.
type HealthSource interface {
	StreamHealth() []TermProto.TerminalHealth
}

// OrderMetrics supplies order queue counters.
type OrderMetrics interface {
	Metrics() (total, failed uint64)
}

// PushMetrics supplies live booking push counters.
type PushMetrics interface {
	Metrics() (spooled, pushed, filtered, pushErrors uint64)
}

// Server serves /metrics and /healthz on a dedicated management address.
type Server struct {
	addr   string
	health HealthSource
	orders OrderMetrics
	push   PushMetrics
	logger *slog.Logger
	srv    *http.Server
}

// NewServer creates an observability HTTP server backed by minimal metric interfaces.
func NewServer(addr string, health HealthSource, ord OrderMetrics, push PushMetrics, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		addr:   addr,
		health: health,
		orders: ord,
		push:   push,
		logger: logger.With("component", "observability"),
	}
}

// Handler returns an http.Handler serving GET /healthz and GET /metrics so
// embedding applications can mount seki observability onto an existing HTTP router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	return mux
}

// Start begins serving HTTP in a background goroutine using ctx as BaseContext.
func (s *Server) Start(ctx context.Context) error {
	if s.addr == "" {
		return nil
	}

	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("listen observability %q: %w", s.addr, err)
	}
	s.srv = &http.Server{
		Handler:           s.Handler(),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				s.logger.Error("panic recovered in observability server", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error("observability server error", "err", err)
		}
	}()
	s.logger.Info("observability listening", "addr", ln.Addr().String())
	return nil
}

// Stop gracefully shuts down the HTTP server.
func (s *Server) Stop(ctx context.Context) error {
	if s.srv == nil {
		return nil
	}
	return s.srv.Shutdown(ctx)
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	var health []TermProto.TerminalHealth
	if s.health != nil {
		health = s.health.StreamHealth()
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{
		"status":    "ok",
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"terminals": health,
	}); err != nil {
		s.logger.Debug("write /healthz response failed", "err", err)
	}
}

func (s *Server) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	var b strings.Builder
	b.Grow(metricsInitBufSize)
	b.WriteString("# HELP seki_terminal_online 1 if terminal seen within alive_timeout\n")
	b.WriteString("# TYPE seki_terminal_online gauge\n")
	if s.health != nil {
		for _, h := range s.health.StreamHealth() {
			v := 0
			if h.Online {
				v = 1
			}
			fmt.Fprintf(&b, "seki_terminal_online{terminal=%q,tid=%q,ip=%q} %d\n", h.Name, h.TerminalID, h.IP, v)
			fmt.Fprintf(&b, "seki_terminal_packets_in_total{terminal=%q,tid=%q} %d\n", h.Name, h.TerminalID, h.PacketsIn)
			fmt.Fprintf(&b, "seki_terminal_packets_out_total{terminal=%q,tid=%q} %d\n", h.Name, h.TerminalID, h.PacketsOut)
			fmt.Fprintf(&b, "seki_terminal_retransmits_total{terminal=%q,tid=%q} %d\n", h.Name, h.TerminalID, h.Retransmits)
			fmt.Fprintf(&b, "seki_terminal_bookings_total{terminal=%q,tid=%q} %d\n", h.Name, h.TerminalID, h.BookingsTotal)
		}
		if ds, ok := s.health.(interface{ DroppedPackets() uint64 }); ok {
			fmt.Fprintf(&b, "seki_udp_dropped_packets_total %d\n", ds.DroppedPackets())
		}
	}
	if s.orders != nil {
		tot, failed := s.orders.Metrics()
		fmt.Fprintf(&b, "seki_orders_total %d\n", tot)
		fmt.Fprintf(&b, "seki_orders_failed_total %d\n", failed)
	}
	if s.push != nil {
		spooled, pushed, filtered, errs := s.push.Metrics()
		fmt.Fprintf(&b, "seki_bookings_spooled_total %d\n", spooled)
		fmt.Fprintf(&b, "seki_bookings_pushed_total %d\n", pushed)
		fmt.Fprintf(&b, "seki_bookings_filtered_total %d\n", filtered)
		fmt.Fprintf(&b, "seki_bookings_push_errors_total %d\n", errs)
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if _, err := io.WriteString(w, b.String()); err != nil {
		s.logger.Debug("write /metrics response failed", "err", err)
	}
}
