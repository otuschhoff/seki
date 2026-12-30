package control

import (
	"errors"
	"net/http"
	"strings"

	"github.com/otuschhoff/seki"
	"github.com/otuschhoff/seki/config"
)

const (
	defaultIPCActor           = "ipc"
	errModeProviderMissing    = "terminal mode switching is not supported by daemon"
	errPendingProviderMissing = "pending change queue is not supported by daemon"
)

func requestIPCActor(r *http.Request) string {
	if actor := SanitizeActor(r.Header.Get(HeaderActor)); actor != "" {
		return actor
	}
	return defaultIPCActor
}

func (s *Server) currentTerminalMode() string {
	if mp, ok := s.daemon.(TerminalModeProvider); ok {
		return mp.TerminalMode()
	}
	return s.daemon.Config().EffectiveTerminalMode()
}

func (s *Server) pendingChangesCount() int {
	if pp, ok := s.daemon.(PendingChangeProvider); ok {
		return pp.PendingChangesCount()
	}
	return 0
}

func (s *Server) handleGetMode(w http.ResponseWriter, _ *http.Request) {
	mode := s.currentTerminalMode()
	writeJSON(w, http.StatusOK, TerminalModeResponse{
		TerminalMode:   mode,
		ReadOnly:       mode == config.TerminalModeReadOnly,
		PendingChanges: s.pendingChangesCount(),
	})
}

func (s *Server) handleSetMode(w http.ResponseWriter, r *http.Request) {
	mp, ok := s.daemon.(TerminalModeProvider)
	if !ok {
		writeErrorJSON(w, http.StatusNotImplemented, errModeProviderMissing)
		return
	}
	var req TerminalModeRequest
	if status, err := decodeStrictJSONBody(w, r, &req); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	mode, err := mp.SetTerminalMode(req.TerminalMode, requestIPCActor(r))
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, TerminalModeResponse{
		TerminalMode:   mode,
		ReadOnly:       mode == config.TerminalModeReadOnly,
		PendingChanges: s.pendingChangesCount(),
	})
}

func (s *Server) handleListPending(w http.ResponseWriter, r *http.Request) {
	pp, ok := s.daemon.(PendingChangeProvider)
	if !ok {
		writeErrorJSON(w, http.StatusNotImplemented, errPendingProviderMissing)
		return
	}
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	writeJSON(w, http.StatusOK, PendingChangesResponse{
		Changes: pp.ListPendingChanges(statusFilter),
	})
}

func (s *Server) handleGetPending(w http.ResponseWriter, r *http.Request) {
	pp, ok := s.daemon.(PendingChangeProvider)
	if !ok {
		writeErrorJSON(w, http.StatusNotImplemented, errPendingProviderMissing)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "pending change id is required")
		return
	}
	ch, found := pp.GetPendingChange(id)
	if !found {
		writeErrorJSON(w, http.StatusNotFound, "pending change not found")
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (s *Server) handleApprovePending(w http.ResponseWriter, r *http.Request) {
	pp, ok := s.daemon.(PendingChangeProvider)
	if !ok {
		writeErrorJSON(w, http.StatusNotImplemented, errPendingProviderMissing)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "pending change id is required")
		return
	}
	var req PendingDecisionRequest
	if r.Body != nil && r.ContentLength != 0 {
		if status, err := decodeStrictJSONBody(w, r, &req); err != nil {
			writeErrorJSON(w, status, err.Error())
			return
		}
	}
	ch, err := pp.ApprovePendingChange(r.Context(), id, requestIPCActor(r), req.Note)
	if err != nil {
		switch {
		case errors.Is(err, seki.ErrPendingNotFound):
			writeErrorJSON(w, http.StatusNotFound, err.Error())
		case errors.Is(err, seki.ErrPendingNotActionable), errors.Is(err, seki.ErrReadOnlyMode):
			writeErrorJSON(w, http.StatusConflict, err.Error())
		default:
			writeErrorJSON(w, http.StatusBadGateway, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (s *Server) handlePendingSimpleDecision(
	w http.ResponseWriter,
	r *http.Request,
	decide func(id, actor, note string) (seki.PendingChange, error),
) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeErrorJSON(w, http.StatusBadRequest, "pending change id is required")
		return
	}
	var req PendingDecisionRequest
	if r.Body != nil && r.ContentLength != 0 {
		if status, err := decodeStrictJSONBody(w, r, &req); err != nil {
			writeErrorJSON(w, status, err.Error())
			return
		}
	}
	ch, err := decide(id, requestIPCActor(r), req.Note)
	if err != nil {
		switch {
		case errors.Is(err, seki.ErrPendingNotFound):
			writeErrorJSON(w, http.StatusNotFound, err.Error())
		case errors.Is(err, seki.ErrPendingNotActionable):
			writeErrorJSON(w, http.StatusConflict, err.Error())
		default:
			writeErrorJSON(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusOK, ch)
}

func (s *Server) handleRejectPending(w http.ResponseWriter, r *http.Request) {
	pp, ok := s.daemon.(PendingChangeProvider)
	if !ok {
		writeErrorJSON(w, http.StatusNotImplemented, errPendingProviderMissing)
		return
	}
	s.handlePendingSimpleDecision(w, r, pp.RejectPendingChange)
}

func (s *Server) handleBaselinePending(w http.ResponseWriter, r *http.Request) {
	bp, ok := s.daemon.(PendingBaselineProvider)
	if !ok {
		writeErrorJSON(w, http.StatusNotImplemented, errPendingProviderMissing)
		return
	}
	s.handlePendingSimpleDecision(w, r, bp.AcceptPendingBaseline)
}
