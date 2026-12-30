package control

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/adapters/timeaccess/engine"
	"github.com/otuschhoff/seki/audit"
)

const (
	defaultJobRunsLimit = 25
	maxJobRunsLimit     = 200
)

// EngineProvider exposes modular TimeEngine component status, configuration,
// manual triggering, and per-component run history to the Control IPC server.
type EngineProvider interface {
	ListStatus() []engine.JobStatus
	GetStatus(id string) (engine.JobStatus, bool)
	ListRuns(id string, limit int) ([]engine.JobRun, bool)
	UpdateConfig(id string, upd engine.JobConfigUpdate) (engine.JobStatus, error)
	Trigger(ctx context.Context, id string, dryRunOverride *bool) (engine.JobRun, error)
}

// JobTriggerRequest is the optional payload for POST /v1/jobs/{id}/trigger.
type JobTriggerRequest struct {
	DryRun *bool `json:"dry_run,omitempty"`
}

// SetEngineProvider attaches a TimeEngine provider to the Control IPC server.
func (s *Server) SetEngineProvider(ep EngineProvider) {
	s.mu.Lock()
	s.engine = ep
	s.mu.Unlock()
}

//nolint:ireturn // EngineProvider is an interface intentionally injected by the daemon
func (s *Server) engineProvider() EngineProvider {
	s.mu.Lock()
	ep := s.engine
	s.mu.Unlock()
	return ep
}

func (s *Server) handleListJobs(w http.ResponseWriter, _ *http.Request) {
	ep := s.engineProvider()
	if ep == nil {
		writeJSON(w, http.StatusOK, []engine.JobStatus{})
		return
	}
	list := ep.ListStatus()
	if list == nil {
		list = []engine.JobStatus{}
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleJobRuns(w http.ResponseWriter, r *http.Request) {
	ep := s.engineProvider()
	if ep == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "time engine is not configured")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	limit := defaultJobRunsLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 || n > maxJobRunsLimit {
			writeErrorJSON(w, http.StatusBadRequest, "limit must be an integer between 1 and 200")
			return
		}
		limit = n
	}
	runs, ok := ep.ListRuns(id, limit)
	if !ok {
		writeErrorJSON(w, http.StatusNotFound, "job component not found: "+id)
		return
	}
	if runs == nil {
		runs = []engine.JobRun{}
	}
	writeJSON(w, http.StatusOK, runs)
}

func (s *Server) recordJobAudit(r *http.Request, action, id, detail string, err error) {
	if ap, ok := s.daemon.(interface{ AuditTrail() *audit.Trail }); ok {
		if tr := ap.AuditTrail(); tr != nil {
			tr.RecordAdminAction(requestIPCActor(r), action, id, detail, err)
		}
	}
}

func (s *Server) handleSetJobConfig(w http.ResponseWriter, r *http.Request) {
	ep := s.engineProvider()
	if ep == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "time engine is not configured")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var upd engine.JobConfigUpdate
	if status, err := decodeStrictJSONBody(w, r, &upd); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	st, err := ep.UpdateConfig(id, upd)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, engine.ErrComponentNotFound) {
			code = http.StatusNotFound
		}
		writeErrorJSON(w, code, err.Error())
		return
	}
	s.recordJobAudit(r, "job_config", id, st.ScheduleDesc, nil)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleTriggerJob(w http.ResponseWriter, r *http.Request) {
	ep := s.engineProvider()
	if ep == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "time engine is not configured")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var req JobTriggerRequest
	if r.Body != nil && r.ContentLength != 0 {
		if status, err := decodeStrictJSONBody(w, r, &req); err != nil {
			writeErrorJSON(w, status, err.Error())
			return
		}
	}
	run, err := ep.Trigger(r.Context(), id, req.DryRun)
	s.recordJobAudit(r, "job_trigger", id, run.Summary, err)
	if err != nil {
		code := http.StatusInternalServerError
		switch {
		case errors.Is(err, engine.ErrComponentNotFound):
			code = http.StatusNotFound
		case errors.Is(err, engine.ErrComponentBusy):
			code = http.StatusConflict
		}
		writeErrorJSON(w, code, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, run)
}
