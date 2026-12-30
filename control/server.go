package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ipcReadHeaderTimeout = 5 * time.Second
	ipcReadTimeout       = 10 * time.Second
	ipcWriteTimeout      = 30 * time.Second
	ipcIdleTimeout       = 60 * time.Second
)

type probeFlight struct {
	done    chan struct{}
	results []TerminalProbeResult
	err     error
}

// Server exposes the sekid local management HTTP+JSON API over a Unix socket
// or Windows Named Pipe.
type Server struct {
	endpoint  string
	version   string
	startedAt time.Time
	daemon    DaemonProvider
	db        DBProvider
	events    *EventHub
	logger    *slog.Logger

	probeMu      sync.Mutex
	probeFlights map[string]*probeFlight

	dbReadMu       sync.Mutex
	dbReadFlights  map[string]*dbReadFlight
	dbReadCache    map[string]dbReadCacheEntry
	dbReadCacheGen uint64

	reloadFn        func(ctx context.Context) (TerminalReloadResponse, error)
	doorReloadFn    func(ctx context.Context) (DoorReloadResponse, error)
	groupReloadFn   func(ctx context.Context) (GroupReloadResponse, error)
	configMutator   ConfigMutator
	engine          EngineProvider
	allowedAccounts []string

	mu            sync.Mutex
	ln            net.Listener
	srv           *http.Server
	flightSeq     uint64
	flightCancels map[uint64]context.CancelFunc
	stopCh        chan struct{}
	stopOnce      sync.Once
}

// NewServer constructs a local management IPC server.
func NewServer(endpoint, version string, daemon DaemonProvider, db DBProvider, logger *slog.Logger) *Server {
	if strings.TrimSpace(endpoint) == "" {
		endpoint = DefaultEndpoint()
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Server{
		endpoint:      endpoint,
		version:       version,
		startedAt:     time.Now().UTC(),
		daemon:        daemon,
		db:            db,
		events:        NewEventHub(defaultEventHistoryCap),
		logger:        logger.With("component", "control-ipc"),
		probeFlights:  make(map[string]*probeFlight),
		dbReadFlights: make(map[string]*dbReadFlight),
		dbReadCache:   make(map[string]dbReadCacheEntry),
		flightCancels: make(map[uint64]context.CancelFunc),
		stopCh:        make(chan struct{}),
	}
}

// withStopTimeout derives a timeout context detached from the caller's request
// cancellation (so coalesced flights survive a single client disconnecting)
// while still cancelling immediately when [Server.Stop] is called — without
// spawning a watcher goroutine per flight.
func (s *Server) withStopTimeout(parent context.Context, timeout time.Duration) (context.Context, func()) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), timeout)
	var id uint64
	s.mu.Lock()
	select {
	case <-s.stopCh:
		s.mu.Unlock()
		cancel()
		return ctx, func() {}
	default:
		s.flightSeq++
		id = s.flightSeq
		s.flightCancels[id] = cancel
		s.mu.Unlock()
	}
	return ctx, func() {
		s.mu.Lock()
		delete(s.flightCancels, id)
		s.mu.Unlock()
		cancel()
	}
}

// SetEventHub attaches an external EventHub (e.g. wired into sekid's root [slog.Logger]).
func (s *Server) SetEventHub(hub *EventHub) {
	if hub == nil {
		return
	}
	s.mu.Lock()
	s.events = hub
	s.mu.Unlock()
}

// EventHub returns the server's EventHub for publishing events.
func (s *Server) EventHub() *EventHub {
	s.mu.Lock()
	hub := s.events
	s.mu.Unlock()
	return hub
}

// SetTerminalReloader registers a callback invoked by POST /v1/terminals/reload
// to reload terminal definitions from the daemon's configuration file.
func (s *Server) SetTerminalReloader(fn func(ctx context.Context) (TerminalReloadResponse, error)) {
	s.mu.Lock()
	s.reloadFn = fn
	s.mu.Unlock()
}

// SetDoorReloader registers a callback invoked by POST /v1/doors/reload
// to reload door and terminal definitions from the daemon's configuration file.
func (s *Server) SetDoorReloader(fn func(ctx context.Context) (DoorReloadResponse, error)) {
	s.mu.Lock()
	s.doorReloadFn = fn
	s.mu.Unlock()
}

// SetGroupReloader registers a callback invoked by POST /v1/groups/reload
// to reload config-managed access rules from the daemon's configuration file.
func (s *Server) SetGroupReloader(fn func(ctx context.Context) (GroupReloadResponse, error)) {
	s.mu.Lock()
	s.groupReloadFn = fn
	s.mu.Unlock()
}

func (s *Server) handleReload(w http.ResponseWriter, r *http.Request, fn func(context.Context) (ReloadResponse, error), resource string) {
	if fn == nil {
		writeErrorJSON(w, http.StatusNotImplemented, resource+" reload is not configured")
		return
	}
	resp, err := fn(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	s.invalidateDBReadCache()
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleReloadTerminals(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	fn := s.reloadFn
	s.mu.Unlock()
	s.handleReload(w, r, fn, "terminal")
}

func (s *Server) handleReloadDoors(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	fn := s.doorReloadFn
	s.mu.Unlock()
	s.handleReload(w, r, fn, "door")
}

func (s *Server) handleReloadGroups(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	fn := s.groupReloadFn
	s.mu.Unlock()
	s.handleReload(w, r, fn, "group")
}

// Endpoint returns the configured socket or named pipe path.
func (s *Server) Endpoint() string {
	return s.endpoint
}

// Handler builds the HTTP router for the control API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/ping", s.handlePing)
	mux.HandleFunc("GET /v1/mode", s.handleGetMode)
	mux.HandleFunc("POST /v1/mode", s.handleSetMode)
	mux.HandleFunc("GET /v1/pending", s.handleListPending)
	mux.HandleFunc("GET /v1/pending/{id}", s.handleGetPending)
	mux.HandleFunc("POST /v1/pending/{id}/approve", s.handleApprovePending)
	mux.HandleFunc("POST /v1/pending/{id}/reject", s.handleRejectPending)
	mux.HandleFunc("POST /v1/pending/{id}/baseline", s.handleBaselinePending)
	mux.HandleFunc("GET /v1/terminals", s.handleListTerminals)
	mux.HandleFunc("POST /v1/terminals/probe", s.handleProbeTerminals)
	mux.HandleFunc("POST /v1/terminals/{id}/reset", s.handleResetTerminal)
	mux.HandleFunc("GET /v1/terminals/{id}", s.handleGetTerminal)
	mux.HandleFunc("GET /v1/db/config", s.handleDBConfig)
	mux.HandleFunc("GET /v1/db/health", s.handleDBHealth)
	mux.HandleFunc("POST /v1/db/sync", s.handleDBSync)
	mux.HandleFunc("GET /v1/db/badges", s.handleDBBadges)
	mux.HandleFunc("GET /v1/db/doors", s.handleDBDoors)
	mux.HandleFunc("GET /v1/db/groups", s.handleDBGroups)
	mux.HandleFunc("POST /v1/terminals/reload", s.handleReloadTerminals)
	mux.HandleFunc("POST /v1/doors/reload", s.handleReloadDoors)
	mux.HandleFunc("POST /v1/groups/reload", s.handleReloadGroups)
	mux.HandleFunc("POST /v1/config/terminals", s.handleCreateTerminalConfig)
	mux.HandleFunc("PUT /v1/config/terminals/{id}", s.handleUpdateTerminalConfig)
	mux.HandleFunc("DELETE /v1/config/terminals/{id}", s.handleDeleteTerminalConfig)
	mux.HandleFunc("POST /v1/config/doors", s.handleCreateDoorConfig)
	mux.HandleFunc("PUT /v1/config/doors/{id}", s.handleUpdateDoorConfig)
	mux.HandleFunc("DELETE /v1/config/doors/{id}", s.handleDeleteDoorConfig)
	mux.HandleFunc("POST /v1/config/groups", s.handleCreateGroupConfig)
	mux.HandleFunc("PUT /v1/config/groups/{id}", s.handleUpdateGroupConfig)
	mux.HandleFunc("DELETE /v1/config/groups/{id}", s.handleDeleteGroupConfig)
	mux.HandleFunc("POST /v1/config/rules", s.handleCreateRuleConfig)
	mux.HandleFunc("PUT /v1/config/rules/{id}", s.handleUpdateRuleConfig)
	mux.HandleFunc("DELETE /v1/config/rules/{id}", s.handleDeleteRuleConfig)
	mux.HandleFunc("GET /v1/orders", s.handleListOrders)
	mux.HandleFunc("GET /v1/events", s.handleEvents)
	mux.HandleFunc("GET /v1/recording/status", s.handleRecordingStatus)
	mux.HandleFunc("POST /v1/recording/config", s.handleRecordingConfig)
	mux.HandleFunc("GET /v1/recording/files", s.handleRecordingFiles)
	mux.HandleFunc("GET /v1/recording/entries", s.handleRecordingEntries)
	mux.HandleFunc("GET /v1/audit/status", s.handleAuditStatus)
	mux.HandleFunc("POST /v1/audit/config", s.handleAuditConfig)
	mux.HandleFunc("GET /v1/audit/files", s.handleAuditFiles)
	mux.HandleFunc("GET /v1/audit/config-entries", s.handleAuditConfigEntries)
	mux.HandleFunc("GET /v1/audit/terminal-entries", s.handleAuditTerminalEntries)
	mux.HandleFunc("GET /v1/audit/sql-entries", s.handleAuditSQLEntries)
	mux.HandleFunc("GET /v1/audit/bridge-entries", s.handleAuditBridgeEntries)
	mux.HandleFunc("GET /v1/jobs", s.handleListJobs)
	mux.HandleFunc("GET /v1/jobs/{id}/runs", s.handleJobRuns)
	mux.HandleFunc("POST /v1/jobs/{id}/config", s.handleSetJobConfig)
	mux.HandleFunc("POST /v1/jobs/{id}/trigger", s.handleTriggerJob)
	return s.recoverMiddleware(mux)
}

type trackingResponseWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (tw *trackingResponseWriter) WriteHeader(code int) {
	tw.wroteHeader = true
	tw.ResponseWriter.WriteHeader(code)
}

func (tw *trackingResponseWriter) Write(p []byte) (int, error) {
	tw.wroteHeader = true
	n, err := tw.ResponseWriter.Write(p)
	if err != nil {
		return n, fmt.Errorf("write control IPC response: %w", err)
	}
	return n, nil
}

func (tw *trackingResponseWriter) Flush() {
	if fl, ok := tw.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (tw *trackingResponseWriter) Unwrap() http.ResponseWriter {
	return tw.ResponseWriter
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCtx := r.Context()
		tw := &trackingResponseWriter{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.ErrorContext(reqCtx, "panic recovered in control IPC handler",
					"method", r.Method,
					"path", r.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				if !tw.wroteHeader {
					writeErrorJSON(tw, http.StatusInternalServerError, "internal server error")
				}
			}
		}()
		next.ServeHTTP(tw, r)
	})
}

// SetAllowedAccounts configures additional OS accounts, groups, or SIDs granted
// access to the control IPC listener (used on Windows Named Pipes alongside
// Administrators, LocalSystem, and Creator Owner). Must be called before Start.
func (s *Server) SetAllowedAccounts(accounts []string) {
	s.mu.Lock()
	s.allowedAccounts = append([]string(nil), accounts...)
	s.mu.Unlock()
}

// Start binds the IPC listener and serves requests in a background goroutine.
func (s *Server) Start(ctx context.Context) error {
	if s.daemon == nil {
		return errors.New("control: DaemonProvider is required")
	}
	s.mu.Lock()
	allowed := append([]string(nil), s.allowedAccounts...)
	s.mu.Unlock()
	ln, err := listenIPC(ctx, s.endpoint, allowed)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: ipcReadHeaderTimeout,
		ReadTimeout:       ipcReadTimeout,
		WriteTimeout:      ipcWriteTimeout,
		IdleTimeout:       ipcIdleTimeout,
	}
	s.mu.Lock()
	s.ln = ln
	s.srv = srv
	s.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				s.logger.ErrorContext(ctx, "panic recovered in control IPC server", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.ErrorContext(ctx, "control IPC server error", "err", err)
		}
	}()
	s.logger.InfoContext(ctx, "control IPC listening", "endpoint", s.endpoint)
	return nil
}

// Stop shuts down the IPC server, terminates any open monitor streams, and
// removes any Unix socket file.
func (s *Server) Stop(ctx context.Context) error {
	s.stopOnce.Do(func() {
		s.mu.Lock()
		close(s.stopCh)
		cancels := s.flightCancels
		s.flightCancels = nil
		s.mu.Unlock()
		for _, cancel := range cancels {
			cancel()
		}
	})
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.ln = nil
	s.mu.Unlock()

	var err error
	if srv != nil {
		if shutErr := srv.Shutdown(ctx); shutErr != nil {
			err = fmt.Errorf("shutdown control IPC server: %w", shutErr)
		}
	}
	cleanupIPC(s.endpoint)
	return err
}

func (s *Server) handlePing(w http.ResponseWriter, _ *http.Request) {
	cfg := s.daemon.Config()
	mode := s.currentTerminalMode()
	resp := PingResponse{
		Status:         "ok",
		Version:        s.version,
		PID:            os.Getpid(),
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		StartedAt:      s.startedAt,
		UptimeSeconds:  int64(time.Since(s.startedAt).Seconds()),
		ClientName:     cfg.ClientName,
		StreamName:     cfg.StreamName,
		TerminalMode:   mode,
		ReadOnly:       mode == "read-only",
		PendingChanges: s.pendingChangesCount(),
		DroppedPackets: s.daemon.DroppedPackets(),
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListOrders(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, OrdersResponse{Orders: s.daemon.ListOrders()})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	history := 0
	if hStr := strings.TrimSpace(q.Get("history")); hStr != "" {
		if parsed, err := strconv.Atoi(hStr); err == nil && parsed > 0 {
			history = min(parsed, defaultEventHistoryCap)
		}
	}
	minRank := eventLevelRank(q.Get("level"))
	component := strings.TrimSpace(q.Get("component"))

	hub := s.EventHub()
	replay, ch, unsub, err := hub.Subscribe(history)
	if err != nil {
		writeErrorJSON(w, http.StatusTooManyRequests, err.Error())
		return
	}
	defer unsub()

	// Clear per-request write deadline so long-lived `sekictl monitor` streams stay open.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	enc := json.NewEncoder(w)
	sendEvent := func(ev Event) bool {
		if !matchesEventFilter(ev, minRank, component) {
			return true
		}
		if err := enc.Encode(ev); err != nil {
			return false
		}
		_ = rc.Flush()
		return true
	}

	for _, ev := range replay {
		if !sendEvent(ev) {
			return
		}
	}

	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.stopCh:
			return
		case ev := <-ch:
			if !sendEvent(ev) {
				return
			}
		}
	}
}

type apiError struct {
	Error string `json:"error"`
}

func writeErrorJSON(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, apiError{Error: msg})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"internal json encode error"}` + "\n"))
		return
	}
	raw = append(raw, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
