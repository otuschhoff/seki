package control

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/recorder"
)

const (
	maxConfigReqBytes        = 64 * 1024
	errRecorderNotConfigured = "raw I/O recorder not configured"
	errAuditNotConfigured    = "audit trail not configured"
)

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
		writeErrorJSON(w, http.StatusNotImplemented, errRecorderNotConfigured)
		return
	}
	writeJSON(w, http.StatusOK, rec.Status())
}

// decodeStrictJSONBody decodes exactly one JSON object from r.Body bounded by
// maxConfigReqBytes, rejecting oversized bodies (413), unknown fields (400),
// and trailing garbage or second JSON values (400).
func decodeStrictJSONBody(w http.ResponseWriter, r *http.Request, dst any) (int, error) {
	limited := http.MaxBytesReader(w, r.Body, maxConfigReqBytes)
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d byte limit", maxConfigReqBytes)
		}
		return http.StatusBadRequest, fmt.Errorf("invalid JSON body: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return http.StatusRequestEntityTooLarge, fmt.Errorf("request body exceeds %d byte limit", maxConfigReqBytes)
		}
		return http.StatusBadRequest, errors.New("invalid JSON body: trailing data after JSON object")
	}
	return http.StatusOK, nil
}

func (s *Server) handleRecordingConfig(w http.ResponseWriter, r *http.Request) {
	rec := s.getRecorder()
	if rec == nil {
		writeErrorJSON(w, http.StatusNotImplemented, errRecorderNotConfigured)
		return
	}
	var req RecordingConfigRequest
	if status, err := decodeStrictJSONBody(w, r, &req); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	if req.MaxBytes != nil {
		if err := rec.SetMaxBytes(*req.MaxBytes); err != nil {
			writeErrorJSON(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.Enabled != nil {
		if err := rec.SetEnabled(*req.Enabled); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	st := rec.Status()
	s.auditAdminAction(r, "recording_config", "recorder", fmt.Sprintf("enabled=%t max_bytes=%d", st.Enabled, st.MaxBytes), nil)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleRecordingFiles(w http.ResponseWriter, _ *http.Request) {
	rec := s.getRecorder()
	if rec == nil {
		writeErrorJSON(w, http.StatusNotImplemented, errRecorderNotConfigured)
		return
	}
	files, err := rec.ListFiles()
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, RecordingFilesResponse{Files: files})
}

func (s *Server) handleRecordingEntries(w http.ResponseWriter, r *http.Request) {
	rec := s.getRecorder()
	if rec == nil {
		writeErrorJSON(w, http.StatusNotImplemented, errRecorderNotConfigured)
		return
	}
	q := r.URL.Query()
	limit, err := parseLimitParam(q)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	entries, err := rec.ReadEntries(strings.TrimSpace(q.Get("file")), limit, strings.TrimSpace(q.Get("dir")))
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, RecordingEntriesResponse{Entries: entries})
}

func (s *Server) handleAuditStatus(w http.ResponseWriter, _ *http.Request) {
	tr := s.getAuditTrail()
	if tr == nil {
		writeErrorJSON(w, http.StatusNotImplemented, errAuditNotConfigured)
		return
	}
	writeJSON(w, http.StatusOK, tr.Status())
}

func (s *Server) handleAuditConfig(w http.ResponseWriter, r *http.Request) {
	tr := s.getAuditTrail()
	if tr == nil {
		writeErrorJSON(w, http.StatusNotImplemented, errAuditNotConfigured)
		return
	}
	var req AuditConfigRequest
	if status, err := decodeStrictJSONBody(w, r, &req); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	if req.MaxBytes != nil {
		if err := tr.SetMaxBytes(*req.MaxBytes); err != nil {
			writeErrorJSON(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.ConfigEnabled != nil {
		if err := tr.SetConfigEnabled(*req.ConfigEnabled); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if req.TerminalEnabled != nil {
		if err := tr.SetTerminalEnabled(*req.TerminalEnabled); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if req.SQLEnabled != nil {
		if err := tr.SetSQLEnabled(*req.SQLEnabled); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	if req.BridgeEnabled != nil {
		if err := tr.SetBridgeEnabled(*req.BridgeEnabled); err != nil {
			writeErrorJSON(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	st := tr.Status()
	s.auditAdminAction(r, "audit_config", "audit", fmt.Sprintf("config=%t terminal=%t sql=%t bridge=%t max_bytes=%d", st.ConfigEnabled, st.TerminalEnabled, st.SQLEnabled, st.BridgeEnabled, st.MaxBytes), nil)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleAuditFiles(w http.ResponseWriter, r *http.Request) {
	tr := s.getAuditTrail()
	if tr == nil {
		writeErrorJSON(w, http.StatusNotImplemented, errAuditNotConfigured)
		return
	}
	files, err := tr.ListFiles(strings.TrimSpace(r.URL.Query().Get("stream")))
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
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
		writeErrorJSON(w, http.StatusNotImplemented, errAuditNotConfigured)
		return
	}
	aq, err := parseAuditEntryQuery(r.URL.Query())
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	resp, err := load(tr, aq)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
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

func (s *Server) serveFilteredStreamAudit(
	w http.ResponseWriter,
	r *http.Request,
	filterKey string,
	load func(tr *audit.Trail, file string, limit int, filterVal string, errorsOnly bool) (any, error),
) {
	tr := s.getAuditTrail()
	if tr == nil {
		writeErrorJSON(w, http.StatusNotImplemented, errAuditNotConfigured)
		return
	}
	q := r.URL.Query()
	limit, err := parseLimitParam(q)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	filterVal := strings.TrimSpace(q.Get(filterKey))
	errorsOnly := strings.EqualFold(strings.TrimSpace(q.Get("errors_only")), "true") || strings.TrimSpace(q.Get("errors_only")) == "1"
	resp, err := load(tr, strings.TrimSpace(q.Get("file")), limit, filterVal, errorsOnly)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAuditSQLEntries(w http.ResponseWriter, r *http.Request) {
	s.serveFilteredStreamAudit(w, r, "op", func(tr *audit.Trail, file string, limit int, op string, errorsOnly bool) (any, error) {
		entries, err := tr.ReadSQLEntries(file, limit, op, errorsOnly)
		if err != nil {
			return nil, fmt.Errorf("read sql audit entries: %w", err)
		}
		return AuditSQLEntriesResponse{Entries: entries}, nil
	})
}

func (s *Server) handleAuditBridgeEntries(w http.ResponseWriter, r *http.Request) {
	s.serveFilteredStreamAudit(w, r, "channel", func(tr *audit.Trail, file string, limit int, ch string, errorsOnly bool) (any, error) {
		entries, err := tr.ReadBridgeEntries(file, limit, ch, errorsOnly)
		if err != nil {
			return nil, fmt.Errorf("read bridge audit entries: %w", err)
		}
		return AuditBridgeEntriesResponse{Entries: entries}, nil
	})
}
