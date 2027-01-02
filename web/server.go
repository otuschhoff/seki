package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/adapters/timeaccess/engine"
	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/recorder"
	"github.com/otuschhoff/seki/web/auth"
)

const (
	maxAPIRequestBytes = 64 * 1024
	maxSSESubscribers  = 32
	csrfHeaderName     = "X-Seki-CSRF"
	csrfHeaderValue    = "1"

	cspHeaderValue = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'"
	hstsHeaderValue = "max-age=31536000; includeSubDomains"
)

// ControlClient abstracts [*control.Client] for the sekiweb BFF and unit tests.
//
//nolint:interfacebloat // cohesive abstraction of control.Client IPC methods consumed by sekiweb BFF handlers
type ControlClient interface {
	Ping(ctx context.Context) (control.PingResponse, error)
	TerminalMode(ctx context.Context) (control.TerminalModeResponse, error)
	SetTerminalMode(ctx context.Context, mode string) (control.TerminalModeResponse, error)
	ListPendingChanges(ctx context.Context, status string) ([]seki.PendingChange, error)
	GetPendingChange(ctx context.Context, id string) (seki.PendingChange, error)
	ApprovePendingChange(ctx context.Context, id, note string) (seki.PendingChange, error)
	RejectPendingChange(ctx context.Context, id, note string) (seki.PendingChange, error)
	AcceptPendingBaseline(ctx context.Context, id, note string) (seki.PendingChange, error)
	ListTerminals(ctx context.Context) ([]control.TerminalInfo, error)
	GetTerminal(ctx context.Context, id string) (control.TerminalInfo, error)
	ProbeTerminals(ctx context.Context, id string) ([]control.TerminalProbeResult, error)
	ProbeTerminalsWithOptions(ctx context.Context, id string, opts control.ProbeOptions) ([]control.TerminalProbeResult, error)
	ResetTerminal(ctx context.Context, id string) (control.TerminalResetResponse, error)
	DBConfig(ctx context.Context) (control.DBConfigResponse, error)
	DBHealth(ctx context.Context) (control.DBHealthResponse, error)
	TriggerDBSync(ctx context.Context) error
	ListBadges(ctx context.Context) ([]timeaccess.BadgeDirectoryEntry, error)
	ListDoors(ctx context.Context) ([]control.DoorInfo, error)
	ListGroups(ctx context.Context) ([]control.AccessGroupInfo, error)
	ListOrders(ctx context.Context) (control.OrdersResponse, error)
	StreamEvents(ctx context.Context, opts control.EventStreamOptions, onEvent func(control.Event) error) error
	RecordingStatus(ctx context.Context) (recorder.Status, error)
	SetRecordingConfig(ctx context.Context, req control.RecordingConfigRequest) (recorder.Status, error)
	RecordingFiles(ctx context.Context) ([]recorder.FileInfo, error)
	RecordingEntries(ctx context.Context, fileName string, limit int, dirFilter string) ([]recorder.Entry, error)
	AuditStatus(ctx context.Context) (audit.Status, error)
	SetAuditConfig(ctx context.Context, req control.AuditConfigRequest) (audit.Status, error)
	AuditFiles(ctx context.Context, stream string) ([]audit.FileInfo, error)
	AuditConfigEntries(ctx context.Context, fileName string, limit int, terminal, badge, changeType string) ([]audit.ConfigEntry, error)
	AuditTerminalEntries(ctx context.Context, fileName string, limit int, terminal, badge, eventType string) ([]audit.TerminalEntry, error)
	AuditSQLEntries(ctx context.Context, fileName string, limit int, opFilter string, errorsOnly bool) ([]audit.SQLEntry, error)
	AuditBridgeEntries(ctx context.Context, fileName string, limit int, channelFilter string, errorsOnly bool) ([]audit.BridgeEntry, error)
	Jobs(ctx context.Context) ([]engine.JobStatus, error)
	JobRuns(ctx context.Context, id string, limit int) ([]engine.JobRun, error)
	SetJobConfig(ctx context.Context, id string, upd engine.JobConfigUpdate) (engine.JobStatus, error)
	TriggerJob(ctx context.Context, id string, dryRun *bool) (engine.JobRun, error)
	CreateTerminal(ctx context.Context, tc config.TerminalConfig) (control.ReloadResponse, error)
	UpdateTerminal(ctx context.Context, id string, tc config.TerminalConfig) (control.ReloadResponse, error)
	DeleteTerminal(ctx context.Context, id string) (control.ReloadResponse, error)
	CreateDoor(ctx context.Context, dc config.DoorConfig) (control.ReloadResponse, error)
	UpdateDoor(ctx context.Context, id string, dc config.DoorConfig) (control.ReloadResponse, error)
	DeleteDoor(ctx context.Context, id string) (control.ReloadResponse, error)
	CreateAccessGroup(ctx context.Context, gc config.AccessGroupConfig) (control.ReloadResponse, error)
	UpdateAccessGroup(ctx context.Context, id int, gc config.AccessGroupConfig) (control.ReloadResponse, error)
	DeleteAccessGroup(ctx context.Context, id int) (control.ReloadResponse, error)
	CreateAccessRule(ctx context.Context, rc config.AccessRuleConfig) (control.ReloadResponse, error)
	UpdateAccessRule(ctx context.Context, id string, rc config.AccessRuleConfig) (control.ReloadResponse, error)
	DeleteAccessRule(ctx context.Context, id string) (control.ReloadResponse, error)
}

var _ ControlClient = (*control.Client)(nil)

// ServerOptions configures [NewServer].
type ServerOptions struct {
	Config        Config
	Control       ControlClient
	Assets        fs.FS
	Version       string
	Logger        *slog.Logger
	Sessions      *auth.SessionStore
	OIDC          *auth.OIDCHandler
	SPNEGO        *auth.SPNEGOHandler
	KeytabRotator auth.KeytabRotator
	ReloadKeytab  func() error
}

// Server serves the sekiweb HTTPS BFF API, authentication endpoints, SSE event
// bridge, and embedded Svelte SPA.
type Server struct {
	cfg          Config
	control      ControlClient
	assets       fs.FS
	version      string
	logger       *slog.Logger
	sessions     *auth.SessionStore
	oidc         *auth.OIDCHandler
	spnego       *auth.SPNEGOHandler
	rotator      auth.KeytabRotator
	reloadKeytab func() error
	sseSem       chan struct{}
	closers      []func(context.Context) error
}

// NewServer validates opts and constructs a ready-to-serve [*Server].
func NewServer(ctx context.Context, opts ServerOptions) (*Server, error) {
	cfg := opts.Config
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid sekiweb config: %w", err)
	}
	if opts.Control == nil {
		return nil, errors.New("web: ControlClient is required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	assets := opts.Assets
	if assets == nil {
		assets = Assets()
	}
	sessions := opts.Sessions
	if sessions == nil {
		sessions = auth.NewSessionStore(auth.SessionStoreOptions{
			IdleTimeout:  cfg.Session.IdleTimeout.Std(),
			MaxLifetime:  cfg.Session.MaxLifetime.Std(),
			MaxSessions:  cfg.Session.MaxSessions,
			CookieName:   cfg.Session.CookieName,
			SecureCookie: !cfg.TLS.AllowInsecureHTTP,
		})
	}

	s := &Server{
		cfg:          cfg,
		control:      opts.Control,
		assets:       assets,
		version:      opts.Version,
		logger:       logger.With("component", "sekiweb"),
		sessions:     sessions,
		oidc:         opts.OIDC,
		spnego:       opts.SPNEGO,
		rotator:      opts.KeytabRotator,
		reloadKeytab: opts.ReloadKeytab,
		sseSem:       make(chan struct{}, maxSSESubscribers),
	}
	if err := s.initAuthProviders(ctx); err != nil {
		_ = s.Close(context.WithoutCancel(ctx))
		return nil, err
	}
	return s, nil
}

// BuildKeytabRotationOptions converts a resolved [KeytabRotationConfig] into
// [auth.KeytabRotationOptions].
func BuildKeytabRotationOptions(kr KeytabRotationConfig, background bool) auth.KeytabRotationOptions {
	return auth.KeytabRotationOptions{
		Enabled:             kr.Enabled,
		Principal:           kr.Principal,
		Interval:            kr.Interval.Std(),
		Background:          background,
		Strict:              kr.Strict,
		PasswordLength:      kr.PasswordLength,
		RetainPreviousKVNOs: kr.RetainPreviousKVNOs,
		DropPreviousKVNOs:   kr.DropPreviousKVNOs,
		AdditionalSPNs:      kr.AdditionalSPNs,
	}
}

func (s *Server) initAuthProviders(ctx context.Context) error {
	wantOIDC := s.cfg.Auth.Mode == AuthModeOIDC || s.cfg.Auth.Mode == AuthModeOIDCAndSPNEGO
	wantSPNEGO := s.cfg.Auth.Mode == AuthModeSPNEGO || s.cfg.Auth.Mode == AuthModeOIDCAndSPNEGO

	if wantOIDC && s.oidc == nil {
		if err := s.initOIDCProvider(); err != nil {
			return err
		}
	}

	kr := s.cfg.EffectiveKeytabRotation()
	rotOpts := BuildKeytabRotationOptions(kr, true)
	spnegoSharesRotationKeytab := wantSPNEGO &&
		kr.Enabled &&
		strings.TrimSpace(s.cfg.Auth.SPNEGO.KeytabFile) == kr.KeytabFile

	ownedRotator := false
	if wantSPNEGO && s.spnego == nil {
		attached, err := s.initSPNEGOProvider(kr, rotOpts, spnegoSharesRotationKeytab)
		if err != nil {
			return err
		}
		ownedRotator = attached
	}

	return s.initKeytabRotator(ctx, kr, rotOpts, ownedRotator)
}

func (s *Server) initOIDCProvider() error {
	secret := ""
	if envName := strings.TrimSpace(s.cfg.Auth.OIDC.ClientSecretEnv); envName != "" {
		secret = strings.TrimSpace(os.Getenv(envName))
	}
	h, err := auth.NewOIDCHandler(auth.OIDCOptions{
		IssuerURL:     s.cfg.Auth.OIDC.IssuerURL,
		ClientID:      s.cfg.Auth.OIDC.ClientID,
		ClientSecret:  secret,
		RedirectURL:   s.cfg.ExternalURL + s.cfg.Auth.OIDC.RedirectPath,
		AdminRoles:    s.cfg.Auth.OIDC.AdminRoles,
		OperatorRoles: s.cfg.Auth.OIDC.OperatorRoles,
		ViewerRoles:   s.cfg.Auth.OIDC.ViewerRoles,
		SecureCookie:  !s.cfg.TLS.AllowInsecureHTTP,
	}, s.sessions)
	if err != nil {
		return fmt.Errorf("init OIDC handler: %w", err)
	}
	s.oidc = h
	return nil
}

func (s *Server) initSPNEGOProvider(
	kr KeytabRotationConfig,
	rotOpts auth.KeytabRotationOptions,
	shareRotation bool,
) (bool, error) {
	verifier, err := auth.NewKeytabNegotiateVerifier(s.cfg.Auth.SPNEGO.KeytabFile, s.cfg.Auth.SPNEGO.ServicePrincipal)
	if err != nil {
		return false, fmt.Errorf("init SPNEGO verifier: %w", err)
	}
	s.closers = append(s.closers, func(context.Context) error { return verifier.Close() })
	if s.reloadKeytab == nil {
		s.reloadKeytab = verifier.Reload
	}

	authorizerOpts := auth.ADGroupAuthorizerOptions{
		Domain:         s.cfg.Auth.SPNEGO.Domain,
		KeytabFile:     s.cfg.Auth.SPNEGO.KeytabFile,
		Principal:      kr.Principal,
		AdminGroups:    s.cfg.Auth.SPNEGO.AdminGroups,
		OperatorGroups: s.cfg.Auth.SPNEGO.OperatorGroups,
		ViewerGroups:   s.cfg.Auth.SPNEGO.ViewerGroups,
	}
	if shareRotation {
		authorizerOpts.Rotation = rotOpts
	}
	authorizer, err := auth.NewADGroupAuthorizer(authorizerOpts)
	if err != nil {
		return false, fmt.Errorf("init SPNEGO AD authorizer: %w", err)
	}
	s.closers = append(s.closers, authorizer.Close)

	h, err := auth.NewSPNEGOHandler(verifier, authorizer, s.sessions)
	if err != nil {
		return false, fmt.Errorf("init SPNEGO handler: %w", err)
	}
	s.spnego = h
	if shareRotation && s.rotator == nil {
		s.rotator = authorizer
		return true, nil
	}
	return false, nil
}

func (s *Server) initKeytabRotator(
	ctx context.Context,
	kr KeytabRotationConfig,
	rotOpts auth.KeytabRotationOptions,
	ownedRotator bool,
) error {
	if kr.Enabled && s.rotator == nil {
		standalone, err := auth.NewStandaloneKeytabRotator(kr.Domain, kr.KeytabFile, rotOpts)
		if err != nil {
			return fmt.Errorf("init standalone keytab rotator: %w", err)
		}
		s.closers = append(s.closers, standalone.Close)
		s.rotator = standalone
		ownedRotator = true
	}
	if !ownedRotator || s.rotator == nil {
		return nil
	}
	if err := s.rotator.StartPasswordRotation(); err != nil {
		return fmt.Errorf("start background keytab rotation: %w", err)
	}
	st := s.rotator.RotationStatus()
	s.logger.InfoContext(ctx, "adkit automatic principal password/keytab rotation started",
		"principal", kr.Principal,
		"domain", kr.Domain,
		"keytab_file", kr.KeytabFile,
		"interval", st.Interval.String(),
		"additional_spns", kr.AdditionalSPNs,
	)
	return nil
}

// Close releases auth provider resources (such as loaded keytab material and
// AD LDAP clients).
func (s *Server) Close(ctx context.Context) error {
	var errs []error
	for _, fn := range slices.Backward(s.closers) {
		if err := fn(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	s.closers = nil
	return errors.Join(errs...)
}

// Handler builds the full HTTP router with security headers, panic recovery,
// authentication, CSRF protection, RBAC, SSE, and SPA serving.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /auth/providers", s.handleAuthProviders)
	mux.Handle("POST /auth/logout", s.requireCSRF(http.HandlerFunc(s.handleLogout)))
	if s.oidc != nil {
		mux.HandleFunc("GET /auth/login", s.oidc.HandleLogin)
		mux.HandleFunc("GET "+s.cfg.Auth.OIDC.RedirectPath, s.oidc.HandleCallback)
	}
	if s.spnego != nil {
		mux.HandleFunc("GET /auth/spnego", s.spnego.HandleNegotiate)
	}

	s.registerAPIRoutes(mux)
	mux.Handle("/", NewSPAHandler(s.assets))
	return s.securityHeadersMiddleware(s.recoverMiddleware(mux))
}

func (s *Server) registerAPIRoutes(mux *http.ServeMux) {
	viewer := func(h http.HandlerFunc) http.Handler {
		return s.requireRole(auth.RoleViewer, h)
	}
	viewerMutation := func(h http.HandlerFunc) http.Handler {
		return s.requireCSRF(s.requireRole(auth.RoleViewer, h))
	}
	operatorMutation := func(h http.HandlerFunc) http.Handler {
		return s.requireCSRF(s.requireRole(auth.RoleOperator, h))
	}
	adminMutation := func(h http.HandlerFunc) http.Handler {
		return s.requireCSRF(s.requireRole(auth.RoleAdmin, h))
	}

	mux.Handle("GET /api/v1/me", viewer(s.handleMe))
	mux.Handle("GET /api/v1/auth/keytab-rotation", viewer(s.handleGetKeytabRotation))
	mux.Handle("POST /api/v1/auth/keytab-rotation/rotate", adminMutation(s.handleRotateKeytab))
	mux.Handle("GET /api/v1/ping", viewer(s.handlePing))
	mux.Handle("GET /api/v1/mode", viewer(s.handleGetMode))
	mux.Handle("POST /api/v1/mode", adminMutation(s.handleSetMode))
	mux.Handle("GET /api/v1/pending", viewer(s.handleListPending))
	mux.Handle("GET /api/v1/pending/{id}", viewer(s.handleGetPending))
	mux.Handle("POST /api/v1/pending/{id}/approve", operatorMutation(s.handleApprovePending))
	mux.Handle("POST /api/v1/pending/{id}/reject", operatorMutation(s.handleRejectPending))
	mux.Handle("POST /api/v1/pending/{id}/baseline", operatorMutation(s.handleBaselinePending))
	mux.Handle("GET /api/v1/terminals", viewer(s.handleListTerminals))
	mux.Handle("GET /api/v1/terminals/{id}", viewer(s.handleGetTerminal))
	mux.Handle("POST /api/v1/terminals/probe", viewerMutation(s.handleProbeTerminals))
	mux.Handle("POST /api/v1/terminals/{id}/reset", operatorMutation(s.handleResetTerminal))
	mux.Handle("GET /api/v1/doors", viewer(s.handleListDoors))
	mux.Handle("GET /api/v1/groups", viewer(s.handleListGroups))
	mux.Handle("GET /api/v1/badges", viewer(s.handleListBadges))
	mux.Handle("GET /api/v1/orders", viewer(s.handleListOrders))
	mux.Handle("GET /api/v1/db/config", viewer(s.handleDBConfig))
	mux.Handle("GET /api/v1/db/health", viewer(s.handleDBHealth))
	mux.Handle("POST /api/v1/db/sync", operatorMutation(s.handleDBSync))
	mux.Handle("GET /api/v1/events", viewer(s.handleEventsSSE))
	mux.Handle("GET /api/v1/recording/status", viewer(s.handleRecordingStatus))
	mux.Handle("POST /api/v1/recording/config", adminMutation(s.handleRecordingConfig))
	mux.Handle("GET /api/v1/recording/files", viewer(s.handleRecordingFiles))
	mux.Handle("GET /api/v1/recording/entries", viewer(s.handleRecordingEntries))
	mux.Handle("GET /api/v1/audit/status", viewer(s.handleAuditStatus))
	mux.Handle("POST /api/v1/audit/config", adminMutation(s.handleAuditConfig))
	mux.Handle("GET /api/v1/audit/files", viewer(s.handleAuditFiles))
	mux.Handle("GET /api/v1/audit/config-entries", viewer(s.handleAuditConfigEntries))
	mux.Handle("GET /api/v1/audit/terminal-entries", viewer(s.handleAuditTerminalEntries))
	mux.Handle("GET /api/v1/audit/sql-entries", viewer(s.handleAuditSQLEntries))
	mux.Handle("GET /api/v1/audit/bridge-entries", viewer(s.handleAuditBridgeEntries))
	mux.Handle("GET /api/v1/jobs", viewer(s.handleListJobs))
	mux.Handle("GET /api/v1/jobs/{id}/runs", viewer(s.handleJobRuns))
	mux.Handle("POST /api/v1/jobs/{id}/config", adminMutation(s.handleSetJobConfig))
	mux.Handle("POST /api/v1/jobs/{id}/trigger", operatorMutation(s.handleTriggerJob))
	s.registerConfigCRUDRoutes(mux)
	s.registerBundleRoute(mux)
	s.registerExportRoute(mux)
}

func (s *Server) securityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", cspHeaderValue)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		if !s.cfg.TLS.AllowInsecureHTTP {
			h.Set("Strict-Transport-Security", hstsHeaderValue)
		}
		if isReservedPrefix(r.URL.Path) || r.URL.Path == "/healthz" {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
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
		return n, fmt.Errorf("write HTTP response: %w", err)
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
				s.logger.ErrorContext(reqCtx, "panic recovered in sekiweb HTTP handler",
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

func (s *Server) requireCSRF(next http.Handler) http.Handler {
	expectedOrigin := strings.ToLower(strings.TrimRight(s.cfg.ExternalURL, "/"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(csrfHeaderName) != csrfHeaderValue {
			writeErrorJSON(w, http.StatusForbidden, "missing required CSRF header")
			return
		}
		sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
		origin := strings.ToLower(strings.TrimRight(strings.TrimSpace(r.Header.Get("Origin")), "/"))
		if sfs != "" && sfs != "same-origin" {
			writeErrorJSON(w, http.StatusForbidden, "cross-site request blocked")
			return
		}
		if origin != "" && origin != expectedOrigin {
			writeErrorJSON(w, http.StatusForbidden, "origin mismatch")
			return
		}
		if sfs == "" && origin == "" {
			writeErrorJSON(w, http.StatusForbidden, "missing Origin or Sec-Fetch-Site header")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireRole(minRole auth.Role, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := s.sessions.ReadCookie(r)
		if !ok {
			writeErrorJSON(w, http.StatusUnauthorized, auth.ErrUnauthenticated.Error())
			return
		}
		id, valid := s.sessions.Get(token)
		if !valid {
			s.sessions.ClearCookie(w)
			writeErrorJSON(w, http.StatusUnauthorized, auth.ErrSessionExpired.Error())
			return
		}
		if !id.Role.Satisfies(minRole) {
			writeErrorJSON(w, http.StatusForbidden, auth.ErrForbidden.Error())
			return
		}
		next(w, r.WithContext(auth.WithIdentity(r.Context(), id)))
	})
}

type healthzResponse struct {
	Status      string `json:"status"`
	Version     string `json:"version"`
	AssetsBuilt bool   `json:"assets_built"`
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, healthzResponse{
		Status:      "ok",
		Version:     s.version,
		AssetsBuilt: assetsBuiltIn(s.assets),
	})
}

type authProvidersResponse struct {
	Mode   AuthMode `json:"mode"`
	OIDC   bool     `json:"oidc"`
	SPNEGO bool     `json:"spnego"`
}

func (s *Server) handleAuthProviders(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, authProvidersResponse{
		Mode:   s.cfg.Auth.Mode,
		OIDC:   s.oidc != nil,
		SPNEGO: s.spnego != nil,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if token, ok := s.sessions.ReadCookie(r); ok {
		s.sessions.Delete(token)
	}
	s.sessions.ClearCookie(w)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	id, ok := auth.IdentityFromContext(r.Context())
	if !ok {
		writeErrorJSON(w, http.StatusUnauthorized, auth.ErrUnauthenticated.Error())
		return
	}
	writeJSON(w, http.StatusOK, id)
}

type keytabRotationSummaryResponse struct {
	Enabled        bool     `json:"enabled"`
	Configured     bool     `json:"configured"`
	Background     bool     `json:"background"`
	Principal      string   `json:"principal,omitempty"`
	Realm          string   `json:"realm,omitempty"`
	CurrentKVNO    uint32   `json:"current_kvno,omitempty"`
	Interval       string   `json:"interval,omitempty"`
	KeyTimestamp   string   `json:"key_timestamp,omitempty"`
	NextRotationAt string   `json:"next_rotation_at,omitempty"`
	LastRotatedAt  string   `json:"last_rotated_at,omitempty"`
	LastAttemptAt  string   `json:"last_attempt_at,omitempty"`
	LastError      string   `json:"last_error,omitempty"`
	AdditionalSPNs []string `json:"additional_spns,omitempty"`
}

func (s *Server) keytabRotationSummary() keytabRotationSummaryResponse {
	kr := s.cfg.EffectiveKeytabRotation()
	out := keytabRotationSummaryResponse{
		Enabled:        kr.Enabled && s.rotator != nil,
		Configured:     kr.Enabled,
		Principal:      kr.Principal,
		AdditionalSPNs: kr.AdditionalSPNs,
	}
	if s.rotator == nil {
		return out
	}
	st := s.rotator.RotationStatus()
	out.Enabled = st.Enabled
	out.Background = st.Background
	if st.Principal != "" {
		out.Principal = st.Principal
	}
	if st.Realm != "" {
		out.Realm = st.Realm
	}
	out.CurrentKVNO = st.CurrentKVNO
	if st.Interval > 0 {
		out.Interval = st.Interval.String()
	}
	if !st.KeyTimestamp.IsZero() {
		out.KeyTimestamp = st.KeyTimestamp.UTC().Format(time.RFC3339)
		if st.Interval > 0 {
			out.NextRotationAt = st.KeyTimestamp.Add(st.Interval).UTC().Format(time.RFC3339)
		}
	}
	if !st.LastRotatedAt.IsZero() {
		out.LastRotatedAt = st.LastRotatedAt.UTC().Format(time.RFC3339)
	}
	if !st.LastAttemptAt.IsZero() {
		out.LastAttemptAt = st.LastAttemptAt.UTC().Format(time.RFC3339)
	}
	if st.LastError != nil {
		out.LastError = st.LastError.Error()
	}
	return out
}

func (s *Server) handleGetKeytabRotation(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.keytabRotationSummary())
}

func (s *Server) handleRotateKeytab(w http.ResponseWriter, r *http.Request) {
	if s.rotator == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "keytab password rotation is not enabled")
		return
	}
	actor := actorFromRequest(r)
	res, err := s.rotator.RotatePassword(r.Context())
	if err != nil {
		s.logger.WarnContext(r.Context(), "admin keytab password rotation failed", "actor", actor, "err", err)
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	reloadWarning := ""
	if s.reloadKeytab != nil {
		if rErr := s.reloadKeytab(); rErr != nil {
			reloadWarning = rErr.Error()
			s.logger.WarnContext(r.Context(), "post-rotation SPNEGO acceptor reload failed", "actor", actor, "err", reloadWarning)
		}
	}
	s.logger.InfoContext(r.Context(), "admin rotated principal password and keytab",
		"actor", actor,
		"principal", res.Principal,
		"realm", res.Realm,
		"previous_kvno", res.PreviousKVNO,
		"new_kvno", res.NewKVNO,
		"kpasswd_server", res.KPasswdServer,
	)
	writeJSON(w, http.StatusOK, map[string]any{
		"rotated":         res.Rotated,
		"principal":       res.Principal,
		"realm":           res.Realm,
		"previous_kvno":   res.PreviousKVNO,
		"new_kvno":        res.NewKVNO,
		"rotated_at":      res.RotatedAt.UTC().Format(time.RFC3339),
		"kpasswd_server":  res.KPasswdServer,
		"reload_warning":  reloadWarning,
		"keytab_rotation": s.keytabRotationSummary(),
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	raw, err := json.Marshal(v)
	if err != nil {
		http.Error(w, `{"error":"json encode failed"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(append(raw, '\n'))
}

type apiError struct {
	Error string `json:"error"`
}

func writeErrorJSON(w http.ResponseWriter, status int, msg string) {
	clean := strings.TrimSpace(msg)
	if strings.ContainsAny(clean, "\r\n") {
		clean = strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' {
				return ' '
			}
			return r
		}, clean)
	}
	writeJSON(w, status, apiError{Error: clean})
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any) (int, error) {
	limited := http.MaxBytesReader(w, r.Body, maxAPIRequestBytes)
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d byte limit", maxAPIRequestBytes)
		}
		return http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d byte limit", maxAPIRequestBytes)
		}
		return http.StatusBadRequest, errors.New("invalid JSON body: trailing data after JSON object")
	}
	return http.StatusOK, nil
}
