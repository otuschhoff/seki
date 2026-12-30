package web

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/adapters/timeaccess/engine"
	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/web/auth"
)

const maxQueryEntriesLimit = 5000

func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	resp, err := s.control.Ping(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListTerminals(w http.ResponseWriter, r *http.Request) {
	terms, err := s.control.ListTerminals(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, control.TerminalsResponse{Terminals: terms})
}

func (s *Server) handleGetTerminal(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "terminal id is required")
		return
	}
	term, err := s.control.GetTerminal(r.Context(), id)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, term)
}

func parseProbeBoolParam(raw string, def bool) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return def
	}
	return s == "1" || s == "true" || s == "yes" || s == "on"
}

func (s *Server) handleProbeTerminals(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	want := strings.TrimSpace(q.Get("id"))
	opts := control.ProbeOptions{
		ICMP: parseProbeBoolParam(q.Get("icmp"), true),
		T8:   parseProbeBoolParam(q.Get("t8"), true),
	}
	results, err := s.control.ProbeTerminalsWithOptions(r.Context(), want, opts)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, control.TerminalProbeResponse{Results: results})
}

func (s *Server) handleResetTerminal(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "terminal id is required")
		return
	}
	actor := actorFromRequest(r)
	resp, err := s.control.ResetTerminal(control.WithActor(r.Context(), actor), id)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), "admin triggered terminal reset", "actor", actor, "terminal_id", resp.TerminalID, "addr", resp.Address)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListDoors(w http.ResponseWriter, r *http.Request) {
	doors, err := s.control.ListDoors(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, control.DoorsResponse{Doors: doors})
}

func (s *Server) handleListGroups(w http.ResponseWriter, r *http.Request) {
	groups, err := s.control.ListGroups(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, control.GroupsResponse{Groups: groups})
}

func (s *Server) handleListBadges(w http.ResponseWriter, r *http.Request) {
	badges, err := s.control.ListBadges(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, control.BadgesResponse{Badges: badges})
}

func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) {
	resp, err := s.control.ListOrders(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDBConfig(w http.ResponseWriter, r *http.Request) {
	resp, err := s.control.DBConfig(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDBHealth(w http.ResponseWriter, r *http.Request) {
	resp, err := s.control.DBHealth(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleDBSync(w http.ResponseWriter, r *http.Request) {
	actor := actorFromRequest(r)
	if err := s.control.TriggerDBSync(control.WithActor(r.Context(), actor)); err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), "admin triggered TimeAccess DB sync", "actor", actor)
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleRecordingStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.control.RecordingStatus(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func handleRuntimeConfigUpdate[Req, Resp any](
	s *Server,
	w http.ResponseWriter,
	r *http.Request,
	action string,
	apply func(context.Context, Req) (Resp, error),
) {
	var req Req
	if status, err := decodeStrictJSON(w, r, &req); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	actor := actorFromRequest(r)
	resp, err := apply(control.WithActor(r.Context(), actor), req)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), action, "actor", actor)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleRecordingConfig(w http.ResponseWriter, r *http.Request) {
	handleRuntimeConfigUpdate(s, w, r, "admin updated recorder config", s.control.SetRecordingConfig)
}

func (s *Server) handleRecordingFiles(w http.ResponseWriter, r *http.Request) {
	files, err := s.control.RecordingFiles(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, control.RecordingFilesResponse{Files: files})
}

func (s *Server) handleRecordingEntries(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := parseQueryLimit(q.Get("limit"))
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid limit parameter")
		return
	}
	entries, err := s.control.RecordingEntries(r.Context(), strings.TrimSpace(q.Get("file")), limit, strings.TrimSpace(q.Get("dir")))
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, control.RecordingEntriesResponse{Entries: entries})
}

func (s *Server) handleAuditStatus(w http.ResponseWriter, r *http.Request) {
	st, err := s.control.AuditStatus(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleAuditConfig(w http.ResponseWriter, r *http.Request) {
	handleRuntimeConfigUpdate(s, w, r, "admin updated audit config", s.control.SetAuditConfig)
}

func (s *Server) handleAuditFiles(w http.ResponseWriter, r *http.Request) {
	files, err := s.control.AuditFiles(r.Context(), strings.TrimSpace(r.URL.Query().Get("stream")))
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, control.AuditFilesResponse{Files: files})
}

type auditQueryParams struct {
	file     string
	limit    int
	terminal string
	badge    string
	kind     string
}

func parseAuditQueryParams(r *http.Request) (auditQueryParams, error) {
	q := r.URL.Query()
	limit, err := parseQueryLimit(q.Get("limit"))
	if err != nil {
		return auditQueryParams{}, err
	}
	return auditQueryParams{
		file:     strings.TrimSpace(q.Get("file")),
		limit:    limit,
		terminal: strings.TrimSpace(q.Get("terminal")),
		badge:    strings.TrimSpace(q.Get("badge")),
		kind:     strings.TrimSpace(q.Get("type")),
	}, nil
}

func handleAuditEntries[T any](
	w http.ResponseWriter,
	r *http.Request,
	fetch func(context.Context, auditQueryParams) ([]T, error),
	wrap func([]T) any,
) {
	p, err := parseAuditQueryParams(r)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid limit parameter")
		return
	}
	entries, err := fetch(r.Context(), p)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, wrap(entries))
}

func (s *Server) handleAuditConfigEntries(w http.ResponseWriter, r *http.Request) {
	handleAuditEntries(w, r,
		func(ctx context.Context, p auditQueryParams) ([]audit.ConfigEntry, error) {
			return s.control.AuditConfigEntries(ctx, p.file, p.limit, p.terminal, p.badge, p.kind)
		},
		func(e []audit.ConfigEntry) any { return control.AuditConfigEntriesResponse{Entries: e} },
	)
}

func (s *Server) handleAuditTerminalEntries(w http.ResponseWriter, r *http.Request) {
	handleAuditEntries(w, r,
		func(ctx context.Context, p auditQueryParams) ([]audit.TerminalEntry, error) {
			return s.control.AuditTerminalEntries(ctx, p.file, p.limit, p.terminal, p.badge, p.kind)
		},
		func(e []audit.TerminalEntry) any { return control.AuditTerminalEntriesResponse{Entries: e} },
	)
}

func handleFilteredStreamAudit[T any](
	w http.ResponseWriter,
	r *http.Request,
	filterKey string,
	fetch func(ctx context.Context, file string, limit int, filterVal string, errorsOnly bool) ([]T, error),
	wrap func([]T) any,
) {
	q := r.URL.Query()
	limit, err := parseQueryLimit(q.Get("limit"))
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid limit parameter")
		return
	}
	filterVal := strings.TrimSpace(q.Get(filterKey))
	errorsOnly := strings.EqualFold(strings.TrimSpace(q.Get("errors_only")), "true") || strings.TrimSpace(q.Get("errors_only")) == "1"
	entries, err := fetch(r.Context(), strings.TrimSpace(q.Get("file")), limit, filterVal, errorsOnly)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, wrap(entries))
}

func (s *Server) handleAuditSQLEntries(w http.ResponseWriter, r *http.Request) {
	handleFilteredStreamAudit(w, r, "op", s.control.AuditSQLEntries,
		func(e []audit.SQLEntry) any { return control.AuditSQLEntriesResponse{Entries: e} },
	)
}

func (s *Server) handleAuditBridgeEntries(w http.ResponseWriter, r *http.Request) {
	handleFilteredStreamAudit(w, r, "channel", s.control.AuditBridgeEntries,
		func(e []audit.BridgeEntry) any { return control.AuditBridgeEntriesResponse{Entries: e} },
	)
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.control.Jobs(r.Context())
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	if jobs == nil {
		jobs = []engine.JobStatus{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

func (s *Server) handleJobRuns(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "job id is required")
		return
	}
	limit, err := parseQueryLimit(r.URL.Query().Get("limit"))
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid limit parameter")
		return
	}
	runs, err := s.control.JobRuns(r.Context(), id, limit)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	if runs == nil {
		runs = []engine.JobRun{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs})
}

func (s *Server) handleSetJobConfig(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "job id is required")
		return
	}
	var upd engine.JobConfigUpdate
	if status, err := decodeStrictJSON(w, r, &upd); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	actor := actorFromRequest(r)
	st, err := s.control.SetJobConfig(control.WithActor(r.Context(), actor), id, upd)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), "admin updated time engine job config", "actor", actor, "job", id, "enabled", st.Enabled, "dry_run", st.DryRun)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleTriggerJob(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "job id is required")
		return
	}
	var req control.JobTriggerRequest
	if r.Body != nil && r.ContentLength != 0 {
		if status, err := decodeStrictJSON(w, r, &req); err != nil {
			writeErrorJSON(w, status, err.Error())
			return
		}
	}
	actor := actorFromRequest(r)
	run, err := s.control.TriggerJob(control.WithActor(r.Context(), actor), id, req.DryRun)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), "admin triggered time engine job", "actor", actor, "job", id, "status", run.Status, "items", run.Items)
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleGetMode(w http.ResponseWriter, r *http.Request) {
	resp, err := s.control.TerminalMode(r.Context())
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSetMode(w http.ResponseWriter, r *http.Request) {
	var req control.TerminalModeRequest
	if status, err := decodeStrictJSON(w, r, &req); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	actor := actorFromRequest(r)
	resp, err := s.control.SetTerminalMode(control.WithActor(r.Context(), actor), req.TerminalMode)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), "admin updated terminal mode", "actor", actor, "terminal_mode", resp.TerminalMode)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleListPending(w http.ResponseWriter, r *http.Request) {
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	changes, err := s.control.ListPendingChanges(r.Context(), status)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, control.PendingChangesResponse{Changes: changes})
}

func (s *Server) handleGetPending(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "pending change id is required")
		return
	}
	ch, err := s.control.GetPendingChange(r.Context(), id)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (s *Server) handlePendingDecision(
	w http.ResponseWriter,
	r *http.Request,
	logMsg string,
	decide func(context.Context, string, string) (seki.PendingChange, error),
) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "pending change id is required")
		return
	}
	var req control.PendingDecisionRequest
	if r.Body != nil && r.ContentLength != 0 {
		if status, err := decodeStrictJSON(w, r, &req); err != nil {
			writeErrorJSON(w, status, err.Error())
			return
		}
	}
	actor := actorFromRequest(r)
	ch, err := decide(control.WithActor(r.Context(), actor), id, req.Note)
	if err != nil {
		writeUpstreamError(w, err)
		return
	}
	s.logger.InfoContext(r.Context(), logMsg, "actor", actor, "change_id", id, "records", ch.RecordCount)
	writeJSON(w, http.StatusOK, ch)
}

func (s *Server) handleApprovePending(w http.ResponseWriter, r *http.Request) {
	s.handlePendingDecision(w, r, "admin approved pending terminal change", s.control.ApprovePendingChange)
}

func (s *Server) handleRejectPending(w http.ResponseWriter, r *http.Request) {
	s.handlePendingDecision(w, r, "admin rejected pending terminal change", s.control.RejectPendingChange)
}

func (s *Server) handleBaselinePending(w http.ResponseWriter, r *http.Request) {
	s.handlePendingDecision(w, r, "admin accepted pending terminal change as baseline", s.control.AcceptPendingBaseline)
}

func actorFromRequest(r *http.Request) string {
	if id, ok := auth.IdentityFromContext(r.Context()); ok {
		return id.ActorLabel()
	}
	return "unknown"
}

func parseOptionalNonNegInt(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 {
		return 0, auth.ErrInvalidToken
	}
	return n, nil
}

func parseQueryLimit(raw string) (int, error) {
	n, err := parseOptionalNonNegInt(raw)
	if err != nil || n > maxQueryEntriesLimit {
		return 0, auth.ErrInvalidToken
	}
	return n, nil
}
