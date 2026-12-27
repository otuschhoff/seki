package control

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/recorder"
)

const maxConfigReqBytes = 64 * 1024

func parseLimitParam(q url.Values) (int, error) {
	raw := strings.TrimSpace(q.Get("limit"))
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid limit %q (want non-negative integer)", raw)
	}
	return n, nil
}

func (s *Server) getRecorder() *recorder.Recorder {
	if rp, ok := s.daemon.(RecorderProvider); ok {
		return rp.Recorder()
	}
	return nil
}

func (s *Server) getAuditTrail() *audit.Trail {
	if ap, ok := s.daemon.(AuditProvider); ok {
		return ap.AuditTrail()
	}
	return nil
}

func (s *Server) handleRecordingStatus(w http.ResponseWriter, _ *http.Request) {
	rec := s.getRecorder()
	if rec == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "raw I/O recorder not configured"})
		return
	}
	writeJSON(w, http.StatusOK, rec.Status())
}

func (s *Server) handleRecordingConfig(w http.ResponseWriter, r *http.Request) {
	rec := s.getRecorder()
	if rec == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "raw I/O recorder not configured"})
		return
	}
	var req RecordingConfigRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxConfigReqBytes)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body: " + err.Error()})
		return
	}
	if req.MaxBytes != nil {
		if err := rec.SetMaxBytes(*req.MaxBytes); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.Enabled != nil {
		if err := rec.SetEnabled(*req.Enabled); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, rec.Status())
}

func (s *Server) handleRecordingFiles(w http.ResponseWriter, _ *http.Request) {
	rec := s.getRecorder()
	if rec == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "raw I/O recorder not configured"})
		return
	}
	files, err := rec.ListFiles()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, RecordingFilesResponse{Files: files})
}

func (s *Server) handleRecordingEntries(w http.ResponseWriter, r *http.Request) {
	rec := s.getRecorder()
	if rec == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "raw I/O recorder not configured"})
		return
	}
	q := r.URL.Query()
	limit, err := parseLimitParam(q)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	entries, err := rec.ReadEntries(strings.TrimSpace(q.Get("file")), limit, strings.TrimSpace(q.Get("dir")))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, RecordingEntriesResponse{Entries: entries})
}

func (s *Server) handleAuditStatus(w http.ResponseWriter, _ *http.Request) {
	tr := s.getAuditTrail()
	if tr == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "audit trail not configured"})
		return
	}
	writeJSON(w, http.StatusOK, tr.Status())
}

func (s *Server) handleAuditConfig(w http.ResponseWriter, r *http.Request) {
	tr := s.getAuditTrail()
	if tr == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "audit trail not configured"})
		return
	}
	var req AuditConfigRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxConfigReqBytes)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body: " + err.Error()})
		return
	}
	if req.MaxBytes != nil {
		if err := tr.SetMaxBytes(*req.MaxBytes); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.ConfigEnabled != nil {
		if err := tr.SetConfigEnabled(*req.ConfigEnabled); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.TerminalEnabled != nil {
		if err := tr.SetTerminalEnabled(*req.TerminalEnabled); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, tr.Status())
}

func (s *Server) handleAuditFiles(w http.ResponseWriter, r *http.Request) {
	tr := s.getAuditTrail()
	if tr == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "audit trail not configured"})
		return
	}
	files, err := tr.ListFiles(strings.TrimSpace(r.URL.Query().Get("stream")))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, AuditFilesResponse{Files: files})
}

type auditEntryQuery struct {
	file      string
	limit     int
	terminal  string
	badge     string
	eventType string
}

func parseAuditEntryQuery(q url.Values) (auditEntryQuery, error) {
	limit, err := parseLimitParam(q)
	if err != nil {
		return auditEntryQuery{}, err
	}
	return auditEntryQuery{
		file:      strings.TrimSpace(q.Get("file")),
		limit:     limit,
		terminal:  strings.TrimSpace(q.Get("terminal")),
		badge:     strings.TrimSpace(q.Get("badge")),
		eventType: strings.TrimSpace(q.Get("type")),
	}, nil
}

func (s *Server) serveAuditEntries(w http.ResponseWriter, r *http.Request, load func(*audit.Trail, auditEntryQuery) (any, error)) {
	tr := s.getAuditTrail()
	if tr == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "audit trail not configured"})
		return
	}
	aq, err := parseAuditEntryQuery(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	resp, err := load(tr, aq)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAuditConfigEntries(w http.ResponseWriter, r *http.Request) {
	s.serveAuditEntries(w, r, func(tr *audit.Trail, aq auditEntryQuery) (any, error) {
		entries, err := tr.ReadConfigEntries(aq.file, aq.limit, aq.terminal, aq.badge, aq.eventType)
		if err != nil {
			return nil, fmt.Errorf("read config audit entries: %w", err)
		}
		return AuditConfigEntriesResponse{Entries: entries}, nil
	})
}

func (s *Server) handleAuditTerminalEntries(w http.ResponseWriter, r *http.Request) {
	s.serveAuditEntries(w, r, func(tr *audit.Trail, aq auditEntryQuery) (any, error) {
		entries, err := tr.ReadTerminalEntries(aq.file, aq.limit, aq.terminal, aq.badge, aq.eventType)
		if err != nil {
			return nil, fmt.Errorf("read terminal audit entries: %w", err)
		}
		return AuditTerminalEntriesResponse{Entries: entries}, nil
	})
}
