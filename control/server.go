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

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/config"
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

	reloadFn      func(ctx context.Context) (TerminalReloadResponse, error)
	doorReloadFn  func(ctx context.Context) (DoorReloadResponse, error)
	groupReloadFn func(ctx context.Context) (GroupReloadResponse, error)

	mu       sync.Mutex
	ln       net.Listener
	srv      *http.Server
	stopCh   chan struct{}
	stopOnce sync.Once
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
		endpoint:     endpoint,
		version:      version,
		startedAt:    time.Now().UTC(),
		daemon:       daemon,
		db:           db,
		events:       NewEventHub(defaultEventHistoryCap),
		logger:       logger.With("component", "control-ipc"),
		probeFlights: make(map[string]*probeFlight),
		stopCh:       make(chan struct{}),
	}
}

// SetEventHub attaches an external EventHub (e.g. wired into sekid's root slog.Logger).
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

func (s *Server) handleReloadTerminals(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	fn := s.reloadFn
	s.mu.Unlock()
	if fn == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "terminal reload is not configured"})
		return
	}
	resp, err := fn(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// SetDoorReloader registers a callback invoked by POST /v1/doors/reload
// to reload door and terminal definitions from the daemon's configuration file.
func (s *Server) SetDoorReloader(fn func(ctx context.Context) (DoorReloadResponse, error)) {
	s.mu.Lock()
	s.doorReloadFn = fn
	s.mu.Unlock()
}

func (s *Server) handleReloadDoors(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	fn := s.doorReloadFn
	s.mu.Unlock()
	if fn == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "door reload is not configured"})
		return
	}
	resp, err := fn(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// SetGroupReloader registers a callback invoked by POST /v1/groups/reload
// to reload config-managed access rules from the daemon's configuration file.
func (s *Server) SetGroupReloader(fn func(ctx context.Context) (GroupReloadResponse, error)) {
	s.mu.Lock()
	s.groupReloadFn = fn
	s.mu.Unlock()
}

func (s *Server) handleReloadGroups(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	fn := s.groupReloadFn
	s.mu.Unlock()
	if fn == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "group reload is not configured"})
		return
	}
	resp, err := fn(r.Context())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// Endpoint returns the configured socket or named pipe path.
func (s *Server) Endpoint() string {
	return s.endpoint
}

// Handler builds the HTTP router for the control API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/ping", s.handlePing)
	mux.HandleFunc("GET /v1/terminals", s.handleListTerminals)
	mux.HandleFunc("POST /v1/terminals/probe", s.handleProbeTerminals)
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
	return s.recoverMiddleware(mux)
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("panic recovered in control IPC handler",
					"method", r.Method,
					"path", r.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal server error"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// Start binds the IPC listener and serves requests in a background goroutine.
func (s *Server) Start(ctx context.Context) error {
	if s.daemon == nil {
		return errors.New("control: DaemonProvider is required")
	}
	ln, err := listenIPC(s.endpoint)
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
				s.logger.Error("panic recovered in control IPC server", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error("control IPC server error", "err", err)
		}
	}()
	s.logger.Info("control IPC listening", "endpoint", s.endpoint)
	return nil
}

// Stop shuts down the IPC server, terminates any open monitor streams, and
// removes any Unix socket file.
func (s *Server) Stop(ctx context.Context) error {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
	s.mu.Lock()
	srv := s.srv
	s.srv = nil
	s.ln = nil
	s.mu.Unlock()

	var err error
	if srv != nil {
		err = srv.Shutdown(ctx)
	}
	cleanupIPC(s.endpoint)
	return err
}

func (s *Server) handlePing(w http.ResponseWriter, _ *http.Request) {
	cfg := s.daemon.Config()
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
		ReadOnly:       cfg.ReadOnly,
		DroppedPackets: s.daemon.DroppedPackets(),
	}
	writeJSON(w, http.StatusOK, resp)
}

// TerminalInfoFromConfig maps a static TerminalConfig and optional live
// TerminalHealth snapshot into a TerminalInfo DTO.
func TerminalInfoFromConfig(tc config.TerminalConfig, h *TermProto.TerminalHealth) TerminalInfo {
	ti := TerminalInfo{
		Name:             tc.Name,
		TerminalID:       tc.TerminalID(),
		Address:          tc.TermProtoAddress(),
		IP:               tc.IP,
		Port:             tc.Port,
		GID:              tc.GID,
		DID:              tc.DID,
		DeviceRangeStart: tc.DeviceRangeStart,
		DeviceRangeEnd:   tc.DeviceRangeEnd,
		Model:            tc.Model,
		ProgramNumber:    tc.ProgramNumber,
		DSTExtended:      tc.IsDSTExtended(),
		BPS:              tc.BPS,
		Mode:             tc.Mode,
		Type:             tc.Type,
		Flags:            tc.Flags,
		Encoding:         string(tc.Encoding),
		Disabled:         tc.Disabled,
	}
	if h != nil {
		ti.Configured = h.Configured
		ti.Online = h.Online
		if h.ObservedProgram != "" {
			ti.ProgramNumber = h.ObservedProgram
		}
		ti.LastSeen = h.LastSeen
		ti.LastRecvSeq = h.LastRecvSeq
		ti.LastSentSeq = h.LastSentSeq
		ti.PacketsIn = h.PacketsIn
		ti.PacketsOut = h.PacketsOut
		ti.Retransmits = h.Retransmits
		ti.BookingsTotal = h.BookingsTotal
	}
	return ti
}

// MatchTerminal reports whether ti matches a user-supplied terminal identifier
// (TerminalID, Name, TermProto Address, or IP address).
func MatchTerminal(ti TerminalInfo, query string) bool {
	want := strings.TrimSpace(query)
	return strings.EqualFold(ti.TerminalID, want) ||
		strings.EqualFold(ti.Name, want) ||
		ti.Address == want ||
		strings.EqualFold(ti.IP, want)
}

func (s *Server) collectTerminals() []TerminalInfo {
	cfg := s.daemon.Config()
	healthByTID := make(map[string]TermProto.TerminalHealth, len(cfg.Terminals))
	for _, h := range s.daemon.Health() {
		healthByTID[h.TerminalID] = h
	}
	out := make([]TerminalInfo, 0, len(cfg.Terminals))
	for _, tc := range cfg.Terminals {
		var hp *TermProto.TerminalHealth
		if h, ok := healthByTID[tc.TerminalID()]; ok {
			hp = &h
		}
		out = append(out, TerminalInfoFromConfig(tc, hp))
	}
	return out
}

func (s *Server) handleListTerminals(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, TerminalsResponse{Terminals: s.collectTerminals()})
}

func (s *Server) handleGetTerminal(w http.ResponseWriter, r *http.Request) {
	want := strings.TrimSpace(r.PathValue("id"))
	cfg := s.daemon.Config()
	for _, tc := range cfg.Terminals {
		ti := TerminalInfoFromConfig(tc, nil)
		if !MatchTerminal(ti, want) {
			continue
		}
		for _, h := range s.daemon.Health() {
			if h.TerminalID == ti.TerminalID {
				ti = TerminalInfoFromConfig(tc, &h)
				break
			}
		}
		writeJSON(w, http.StatusOK, ti)
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": fmt.Sprintf("terminal %q not found", want)})
}

const (
	terminalProbeTimeout = 5 * time.Second
	probeWaveTimeout     = 25 * time.Second // below ipcWriteTimeout (30s) so >32-terminal batches do not starve
	maxProbeConcurrency  = 32
)

func probeFlightKey(want string, targets []config.TerminalConfig) string {
	if want == "" {
		return "*"
	}
	if len(targets) == 1 {
		return targets[0].TerminalID()
	}
	var b strings.Builder
	for i, tc := range targets {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(tc.TerminalID())
	}
	return b.String()
}

func (s *Server) handleProbeTerminals(w http.ResponseWriter, r *http.Request) {
	want := strings.TrimSpace(r.URL.Query().Get("id"))
	cfg := s.daemon.Config()

	var targets []config.TerminalConfig
	for _, tc := range cfg.Terminals {
		if want != "" && !MatchTerminal(TerminalInfoFromConfig(tc, nil), want) {
			continue
		}
		targets = append(targets, tc)
	}
	if want != "" && len(targets) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": fmt.Sprintf("terminal %q not found", want)})
		return
	}

	// Coalesce concurrent probe waves by canonical target TerminalID(s) so
	// case-sensitive TermProto addresses ('A@' vs 'a@') never collide and
	// different aliases for the same terminal share one wire probe.
	key := probeFlightKey(want, targets)
	s.probeMu.Lock()
	flight, joined := s.probeFlights[key]
	if !joined {
		flight = &probeFlight{done: make(chan struct{})}
		s.probeFlights[key] = flight
	}
	s.probeMu.Unlock()

	if !joined {
		go func() {
			waveCtx, waveCancel := context.WithTimeout(context.Background(), probeWaveTimeout)
			stopCancel := make(chan struct{})
			go func() {
				select {
				case <-s.stopCh:
					waveCancel()
				case <-stopCancel:
				}
			}()
			defer func() {
				close(stopCancel)
				waveCancel()
				if rec := recover(); rec != nil {
					s.logger.Error("panic recovered in terminal probe wave", "key", key, "panic", rec, "stack", string(debug.Stack()))
				}
				s.probeMu.Lock()
				delete(s.probeFlights, key)
				s.probeMu.Unlock()
				close(flight.done)
			}()
			flight.results = s.executeProbeWave(waveCtx, cfg, targets)
		}()
	}

	select {
	case <-flight.done:
		cp := append([]TerminalProbeResult(nil), flight.results...)
		writeJSON(w, http.StatusOK, TerminalProbeResponse{Results: cp})
	case <-r.Context().Done():
		writeJSON(w, http.StatusRequestTimeout, map[string]string{"error": r.Context().Err().Error()})
	}
}

func (s *Server) executeProbeWave(ctx context.Context, cfg config.Config, targets []config.TerminalConfig) []TerminalProbeResult {
	healthByTID := make(map[string]TermProto.TerminalHealth, len(cfg.Terminals))
	for _, h := range s.daemon.Health() {
		healthByTID[h.TerminalID] = h
	}
	prober, canProbe := s.daemon.(TerminalProber)

	results := make([]TerminalProbeResult, len(targets))
	sem := make(chan struct{}, maxProbeConcurrency)
	var wg sync.WaitGroup
	for i, tc := range targets {
		i, tc := i, tc
		h := healthByTID[tc.TerminalID()]
		prog := tc.ProgramNumber
		if h.ObservedProgram != "" {
			prog = h.ObservedProgram
		}
		res := TerminalProbeResult{
			TerminalID:    tc.TerminalID(),
			Address:       tc.TermProtoAddress(),
			Name:          tc.Name,
			IP:            tc.IP,
			Disabled:      tc.Disabled,
			ReadOnly:      cfg.ReadOnly,
			Online:        h.Online,
			ProgramNumber: prog,
			LastSeen:      h.LastSeen,
		}
		if tc.Disabled {
			results[i] = res
			continue
		}
		if cfg.ReadOnly || !canProbe {
			res.Reachable = h.Online
			if !h.Online {
				res.Error = "offline (passive check; read-only mode)"
			}
			results[i] = res
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			res.Error = ctx.Err().Error()
			results[i] = res
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if rec := recover(); rec != nil {
					s.logger.Error("panic recovered during terminal probe",
						"terminal", tc.Name,
						"addr", tc.TermProtoAddress(),
						"panic", rec,
						"stack", string(debug.Stack()),
					)
					res.Error = fmt.Sprintf("internal probe panic: %v", rec)
					results[i] = res
				}
			}()
			pCtx, cancel := context.WithTimeout(ctx, terminalProbeTimeout)
			defer cancel()
			start := time.Now()
			ack, err := prober.ProbeTerminal(pCtx, tc.TermProtoAddress())
			res.LatencyMS = float64(time.Since(start).Microseconds()) / float64(time.Millisecond/time.Microsecond)
			res.AckStatus = ack
			if err != nil {
				res.Error = err.Error()
			} else if !TermProto.IsAckOK(ack) {
				res.Error = fmt.Sprintf("terminal NACK (0x%04x)", ack)
			} else {
				res.Reachable = true
			}
			results[i] = res
		}()
	}
	wg.Wait()
	return results
}

func (s *Server) handleDBConfig(w http.ResponseWriter, _ *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusOK, DBConfigResponse{Configured: false})
		return
	}
	writeJSON(w, http.StatusOK, s.db.DBConfig())
}

func (s *Server) handleDBHealth(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusOK, DBHealthResponse{Configured: false, CheckedAt: time.Now().UTC()})
		return
	}
	writeJSON(w, http.StatusOK, s.db.DBHealth(r.Context()))
}

func (s *Server) handleDBSync(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "TimeAccess DB bridge is not configured"})
		return
	}
	if err := s.db.TriggerSync(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleDBBadges(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.db.(DBInventoryProvider)
	if !ok || s.db == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "TimeAccess DB bridge is not configured"})
		return
	}
	badges, err := inv.ListBadges(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, BadgesResponse{Badges: badges})
}

func (s *Server) handleDBDoors(w http.ResponseWriter, r *http.Request) {
	cfg := s.daemon.Config()
	if inv, ok := s.db.(DBInventoryProvider); ok && s.db != nil {
		sqlTerms, err := inv.ListSQLTerminals(r.Context())
		if err != nil {
			s.logger.Warn("failed loading SQL terminals for door mapping; falling back to config-only", "err", err)
		} else {
			writeJSON(w, http.StatusOK, DoorsResponse{Doors: BuildDoorMappings(cfg, sqlTerms)})
			return
		}
	}
	writeJSON(w, http.StatusOK, DoorsResponse{Doors: BuildDoorMappings(cfg, nil)})
}

func (s *Server) handleDBGroups(w http.ResponseWriter, r *http.Request) {
	cfg := s.daemon.Config()
	grpProv, ok := s.db.(DBAccessGroupProvider)
	if !ok || s.db == nil {
		if len(cfg.AccessGroups) > 0 || len(cfg.AccessRules) > 0 {
			doors := BuildDoorMappings(cfg, nil)
			writeJSON(w, http.StatusOK, GroupsResponse{Groups: BuildAccessGroups(nil, nil, nil, doors, cfg.AccessGroups, cfg.AccessRules)})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "TimeAccess DB bridge is not configured"})
		return
	}
	ctx := r.Context()
	groups, err := grpProv.ListAccessGroups(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	rules, err := grpProv.ListAccessRules(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var badges []TimeAccess.BadgeDirectoryEntry
	var sqlTerms []TimeAccess.Terminal
	if inv, ok := s.db.(DBInventoryProvider); ok {
		if b, bErr := inv.ListBadges(ctx); bErr != nil {
			s.logger.Warn("failed loading SQL badges for group summary", "err", bErr)
		} else {
			badges = b
		}
		if t, tErr := inv.ListSQLTerminals(ctx); tErr != nil {
			s.logger.Warn("failed loading SQL terminals for group summary", "err", tErr)
		} else {
			sqlTerms = t
		}
	}
	doors := BuildDoorMappings(cfg, sqlTerms)
	writeJSON(w, http.StatusOK, GroupsResponse{Groups: BuildAccessGroups(groups, rules, badges, doors, cfg.AccessGroups, cfg.AccessRules)})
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
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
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

	sendEvent := func(ev Event) bool {
		if !matchesEventFilter(ev, minRank, component) {
			return true
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			raw = []byte(`{"level":"ERROR","component":"control-ipc","message":"failed marshaling event"}`)
		}
		raw = append(raw, '\n')
		if _, err := w.Write(raw); err != nil {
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
