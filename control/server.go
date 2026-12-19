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
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/seki/termproto"
)

const (
	ipcReadHeaderTimeout = 5 * time.Second
	ipcReadTimeout       = 10 * time.Second
	ipcWriteTimeout      = 30 * time.Second
	ipcIdleTimeout       = 60 * time.Second
)

// Server exposes the sekid local management HTTP+JSON API over a Unix socket
// or Windows Named Pipe.
type Server struct {
	endpoint  string
	version   string
	startedAt time.Time
	daemon    DaemonProvider
	db        DBProvider
	logger    *slog.Logger

	mu  sync.Mutex
	ln  net.Listener
	srv *http.Server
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
		endpoint:  endpoint,
		version:   version,
		startedAt: time.Now().UTC(),
		daemon:    daemon,
		db:        db,
		logger:    logger.With("component", "control-ipc"),
	}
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
	mux.HandleFunc("GET /v1/terminals/{id}", s.handleGetTerminal)
	mux.HandleFunc("GET /v1/db/config", s.handleDBConfig)
	mux.HandleFunc("GET /v1/db/health", s.handleDBHealth)
	mux.HandleFunc("POST /v1/db/sync", s.handleDBSync)
	mux.HandleFunc("GET /v1/orders", s.handleListOrders)
	return mux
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

// Stop shuts down the IPC server and removes any Unix socket file.
func (s *Server) Stop(ctx context.Context) error {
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

func (s *Server) collectTerminals() []TerminalInfo {
	cfg := s.daemon.Config()
	healthByTID := make(map[string]TermProto.TerminalHealth, len(cfg.Terminals))
	for _, h := range s.daemon.Health() {
		healthByTID[h.TerminalID] = h
	}
	out := make([]TerminalInfo, 0, len(cfg.Terminals))
	for _, tc := range cfg.Terminals {
		tid := tc.TerminalID()
		h := healthByTID[tid]
		out = append(out, TerminalInfo{
			Name:             tc.Name,
			TerminalID:       tid,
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
			Configured:       h.Configured,
			Online:           h.Online,
			LastSeen:         h.LastSeen,
			LastRecvSeq:      h.LastRecvSeq,
			LastSentSeq:      h.LastSentSeq,
			PacketsIn:        h.PacketsIn,
			PacketsOut:       h.PacketsOut,
			Retransmits:      h.Retransmits,
			BookingsTotal:    h.BookingsTotal,
		})
	}
	return out
}

func (s *Server) handleListTerminals(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, TerminalsResponse{Terminals: s.collectTerminals()})
}

func (s *Server) handleGetTerminal(w http.ResponseWriter, r *http.Request) {
	want := strings.TrimSpace(r.PathValue("id"))
	for _, ti := range s.collectTerminals() {
		if strings.EqualFold(ti.TerminalID, want) ||
			strings.EqualFold(ti.Name, want) ||
			ti.Address == want ||
			strings.EqualFold(ti.IP, want) {
			writeJSON(w, http.StatusOK, ti)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": fmt.Sprintf("terminal %q not found", want)})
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

func (s *Server) handleListOrders(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, OrdersResponse{Orders: s.daemon.ListOrders()})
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
