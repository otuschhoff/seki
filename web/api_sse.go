package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/seki/control"
)

const (
	sseHeartbeatInterval = 15 * time.Second
	sseMaxHistory        = 256
	sseConnectedFrame    = ": connected\n\n"
	sseKeepaliveFrame    = ": keepalive\n\n"
)

func (s *Server) handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	select {
	case s.sseSem <- struct{}{}:
		defer func() { <-s.sseSem }()
	default:
		writeErrorJSON(w, http.StatusServiceUnavailable, "max concurrent event stream subscribers reached")
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErrorJSON(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	q := r.URL.Query()
	history, err := parseOptionalNonNegInt(q.Get("history"))
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid history parameter")
		return
	}
	if history > sseMaxHistory {
		history = sseMaxHistory
	}

	// Disable per-request server WriteTimeout for long-lived SSE connections.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, sseConnectedFrame)
	flusher.Flush()

	streamCtx, cancel := context.WithCancel(r.Context())
	defer cancel()

	var writeMu sync.Mutex
	hbDone := startSSEHeartbeat(streamCtx, cancel, s.logger, sseHeartbeatInterval, w, flusher, &writeMu)

	streamErr := s.control.StreamEvents(streamCtx, control.EventStreamOptions{
		History:   history,
		MinLevel:  strings.TrimSpace(q.Get("level")),
		Component: strings.TrimSpace(q.Get("component")),
	}, func(ev control.Event) error {
		return writeSSEEvent(w, flusher, &writeMu, ev)
	})
	cancel()
	<-hbDone

	if streamErr != nil && r.Context().Err() == nil {
		writeSSEError(w, flusher, &writeMu, streamErr)
	}
}

func startSSEHeartbeat(
	ctx context.Context,
	cancel context.CancelFunc,
	logger *slog.Logger,
	interval time.Duration,
	w http.ResponseWriter,
	flusher http.Flusher,
	mu *sync.Mutex,
) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if rec := recover(); rec != nil {
				if logger != nil {
					logger.ErrorContext(ctx, "panic recovered in SSE heartbeat", "panic", rec, "stack", string(debug.Stack()))
				}
				cancel()
			}
		}()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				mu.Lock()
				_, werr := io.WriteString(w, sseKeepaliveFrame)
				if werr == nil {
					flusher.Flush()
				}
				mu.Unlock()
				if werr != nil {
					cancel()
					return
				}
			}
		}
	}()
	return done
}

func writeSSEEvent(w http.ResponseWriter, flusher http.Flusher, mu *sync.Mutex, ev control.Event) error {
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal SSE event: %w", err)
	}
	mu.Lock()
	_, werr := fmt.Fprintf(w, "event: log\nid: %d\ndata: %s\n\n", ev.Seq, payload)
	if werr == nil {
		flusher.Flush()
	}
	mu.Unlock()
	if werr != nil {
		return fmt.Errorf("write SSE event: %w", werr)
	}
	return nil
}

func writeSSEError(w http.ResponseWriter, flusher http.Flusher, mu *sync.Mutex, streamErr error) {
	payload, err := json.Marshal(map[string]string{"error": streamErr.Error()})
	if err != nil {
		payload = []byte(`{"error":"event stream failed"}`)
	}
	mu.Lock()
	_, _ = fmt.Fprintf(w, "event: error\ndata: %s\n\n", payload)
	flusher.Flush()
	mu.Unlock()
}
