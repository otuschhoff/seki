package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/otuschhoff/seki/internal/bundle"
	"github.com/otuschhoff/seki/web/auth"
)

const (
	defaultWebBundleAuditLimit = 200
	maxWebBundleAuditLimit     = 1000
)

type webBundleMeta struct {
	GeneratedAt    time.Time         `json:"generated_at"`
	SekiwebVersion string            `json:"sekiweb_version"`
	Actor          string            `json:"actor"`
	OS             string            `json:"os"`
	Arch           string            `json:"arch"`
	RedactPII      bool              `json:"redact_pii"`
	AuditLimit     int               `json:"audit_limit"`
	Errors         map[string]string `json:"errors,omitempty"`
}

func (s *Server) registerBundleRoute(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/debug/bundle", s.requireCSRF(s.requireRole(auth.RoleAdmin, s.handleDebugBundle)))
}

func (s *Server) handleDebugBundle(w http.ResponseWriter, r *http.Request) {
	redactPII := true
	if raw := strings.TrimSpace(r.URL.Query().Get("redact_pii")); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid redact_pii query parameter")
			return
		}
		redactPII = parsed
	}
	limit := defaultWebBundleAuditLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 || parsed > maxWebBundleAuditLimit {
			writeErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("limit must be between 0 and %d", maxWebBundleAuditLimit))
			return
		}
		limit = parsed
	}

	now := time.Now().UTC()
	actor := actorFromRequest(r)
	archive, sectionErrs, err := s.buildDiagnosticBundle(r.Context(), now, actor, limit, redactPII)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "failed to build diagnostic bundle")
		return
	}

	filename := fmt.Sprintf("seki-bundle-%s.tar.gz", now.Format(bundle.TimestampLayout))
	s.logger.InfoContext(r.Context(), "admin downloaded diagnostic bundle",
		"actor", actor, "redact_pii", redactPII, "bytes", len(archive), "section_errors", sectionErrs)

	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(archive)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(archive)
}

func (s *Server) buildDiagnosticBundle(
	ctx context.Context,
	now time.Time,
	actor string,
	limit int,
	redactPII bool,
) ([]byte, int, error) {
	errs := make(map[string]string)
	files := make([]bundle.File, 0, 10)

	ping, err := s.control.Ping(ctx)
	bundle.AppendJSON(&files, errs, "ping.json", ping, err)

	terms, err := s.control.ListTerminals(ctx)
	bundle.AppendJSON(&files, errs, "terminals.json", terms, err)

	ords, err := s.control.ListOrders(ctx)
	bundle.AppendJSON(&files, errs, "orders.json", ords, err)

	dbCfg, err := s.control.DBConfig(ctx)
	bundle.AppendJSON(&files, errs, "db_config.json", dbCfg, err)

	dbHealth, err := s.control.DBHealth(ctx)
	bundle.AppendJSON(&files, errs, "db_health.json", dbHealth, err)

	recStatus, err := s.control.RecordingStatus(ctx)
	bundle.AppendJSON(&files, errs, "recording_status.json", recStatus, err)

	audStatus, err := s.control.AuditStatus(ctx)
	bundle.AppendJSON(&files, errs, "audit_status.json", audStatus, err)

	if limit > 0 {
		cfgEntries, cerr := s.control.AuditConfigEntries(ctx, "", limit, "", "", "")
		if cerr == nil && redactPII {
			cfgEntries = bundle.RedactConfigAuditEntries(cfgEntries)
		}
		bundle.AppendJSON(&files, errs, "audit_changes.json", cfgEntries, cerr)

		termEntries, terr := s.control.AuditTerminalEntries(ctx, "", limit, "", "", "")
		if terr == nil && redactPII {
			termEntries = bundle.RedactTerminalAuditEntries(termEntries)
		}
		bundle.AppendJSON(&files, errs, "audit_bookings.json", termEntries, terr)
	}

	meta := webBundleMeta{
		GeneratedAt:    now,
		SekiwebVersion: s.version,
		Actor:          actor,
		OS:             runtime.GOOS,
		Arch:           runtime.GOARCH,
		RedactPII:      redactPII,
		AuditLimit:     limit,
	}
	if len(errs) > 0 {
		meta.Errors = errs
	}
	metaJSON, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return nil, len(errs), fmt.Errorf("marshal bundle meta: %w", err)
	}

	allFiles := make([]bundle.File, 0, len(files)+1)
	allFiles = append(allFiles, bundle.File{Name: "meta.json", Data: metaJSON})
	allFiles = append(allFiles, files...)

	archive, err := bundle.BuildTarGz(allFiles, now)
	if err != nil {
		return nil, len(errs), fmt.Errorf("build diagnostic tar.gz: %w", err)
	}
	return archive, len(errs), nil
}
