package web

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/web/auth"
)

const (
	defaultWebBundleAuditLimit = 200
	maxWebBundleAuditLimit     = 1000
	webBundleFilePerm          = 0o600
	webBundleTimestampLayout   = "20060102-150405Z"
	webRedactedPlaceholder     = "[REDACTED]"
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

type webBundleFile struct {
	name string
	data []byte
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

	filename := fmt.Sprintf("seki-bundle-%s.tar.gz", now.Format(webBundleTimestampLayout))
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
	files := make([]webBundleFile, 0, 10)

	ping, err := s.control.Ping(ctx)
	appendBundleJSON(&files, errs, "ping.json", ping, err)

	terms, err := s.control.ListTerminals(ctx)
	appendBundleJSON(&files, errs, "terminals.json", terms, err)

	ords, err := s.control.ListOrders(ctx)
	appendBundleJSON(&files, errs, "orders.json", ords, err)

	dbCfg, err := s.control.DBConfig(ctx)
	appendBundleJSON(&files, errs, "db_config.json", dbCfg, err)

	dbHealth, err := s.control.DBHealth(ctx)
	appendBundleJSON(&files, errs, "db_health.json", dbHealth, err)

	recStatus, err := s.control.RecordingStatus(ctx)
	appendBundleJSON(&files, errs, "recording_status.json", recStatus, err)

	audStatus, err := s.control.AuditStatus(ctx)
	appendBundleJSON(&files, errs, "audit_status.json", audStatus, err)

	if limit > 0 {
		cfgEntries, cerr := s.control.AuditConfigEntries(ctx, "", limit, "", "", "")
		if cerr == nil && redactPII {
			cfgEntries = redactWebConfigAudit(cfgEntries)
		}
		appendBundleJSON(&files, errs, "audit_changes.json", cfgEntries, cerr)

		termEntries, terr := s.control.AuditTerminalEntries(ctx, "", limit, "", "", "")
		if terr == nil && redactPII {
			termEntries = redactWebTerminalAudit(termEntries)
		}
		appendBundleJSON(&files, errs, "audit_bookings.json", termEntries, terr)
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

	allFiles := make([]webBundleFile, 0, len(files)+1)
	allFiles = append(allFiles, webBundleFile{name: "meta.json", data: metaJSON})
	allFiles = append(allFiles, files...)

	archive, err := writeTarGzArchive(allFiles, now)
	if err != nil {
		return nil, len(errs), err
	}
	return archive, len(errs), nil
}

func appendBundleJSON(files *[]webBundleFile, errs map[string]string, name string, val any, err error) {
	if err != nil {
		errs[name] = scrubBundleError(err.Error())
		return
	}
	raw, merr := json.MarshalIndent(val, "", "  ")
	if merr != nil {
		errs[name] = scrubBundleError(merr.Error())
		return
	}
	*files = append(*files, webBundleFile{name: name, data: raw})
}

func writeTarGzArchive(files []webBundleFile, modTime time.Time) ([]byte, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, f := range files {
		hdr := &tar.Header{
			Name:    f.name,
			Mode:    webBundleFilePerm,
			Size:    int64(len(f.data)),
			ModTime: modTime,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("write tar header %q: %w", f.name, err)
		}
		if _, err := tw.Write(f.data); err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("write tar body %q: %w", f.name, err)
		}
	}
	if err := tw.Close(); err != nil {
		_ = gw.Close()
		return nil, fmt.Errorf("close tar writer: %w", err)
	}
	if err := gw.Close(); err != nil {
		return nil, fmt.Errorf("close gzip writer: %w", err)
	}
	return buf.Bytes(), nil
}

func redactWebConfigAudit(entries []audit.ConfigEntry) []audit.ConfigEntry {
	out := make([]audit.ConfigEntry, len(entries))
	for i, e := range entries {
		if e.Badge != "" {
			e.Badge = webRedactedPlaceholder
		}
		if e.Details != "" {
			e.Details = webRedactedPlaceholder
		}
		out[i] = e
	}
	return out
}

func redactWebTerminalAudit(entries []audit.TerminalEntry) []audit.TerminalEntry {
	out := make([]audit.TerminalEntry, len(entries))
	for i, e := range entries {
		if e.Badge != "" {
			e.Badge = webRedactedPlaceholder
		}
		if e.Raw != "" {
			e.Raw = webRedactedPlaceholder
		}
		out[i] = e
	}
	return out
}

// scrubBundleError removes credentials that may appear inside wrapped errors
// (URL userinfo passwords, key=value password/pwd/token/secret/apikey pairs,
// and Bearer tokens) before embedding them in meta.json.
func scrubBundleError(raw string) string {
	return scrubKVSecrets(scrubURLUserinfo(raw))
}

func scrubURLUserinfo(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		rel := strings.Index(s[i:], "://")
		if rel < 0 {
			out.WriteString(s[i:])
			break
		}
		schemeEnd := i + rel + len("://")
		out.WriteString(s[i:schemeEnd])
		authEnd := schemeEnd
		for authEnd < len(s) && !isBundleURLDelim(s[authEnd]) {
			authEnd++
		}
		authority := s[schemeEnd:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			if colon := strings.IndexByte(authority[:at], ':'); colon >= 0 {
				out.WriteString(authority[:colon+1])
				out.WriteString(webRedactedPlaceholder)
				out.WriteString(authority[at:])
			} else {
				out.WriteString(authority)
			}
		} else {
			out.WriteString(authority)
		}
		i = authEnd
	}
	return out.String()
}

func isBundleURLDelim(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '/', '?', '#', '"', '\'', ';', ',', ')', ']':
		return true
	default:
		return false
	}
}

func scrubKVSecrets(s string) string {
	lower := strings.ToLower(s)
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		if matchLen := matchBundleSecretPrefix(lower, i); matchLen > 0 {
			out.WriteString(s[i : i+matchLen])
			valStart := i + matchLen
			valEnd := valStart
			for valEnd < len(s) && !isBundleValDelim(s[valEnd]) {
				valEnd++
			}
			if valEnd > valStart {
				out.WriteString(webRedactedPlaceholder)
			}
			i = valEnd
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func matchBundleSecretPrefix(lower string, idx int) int {
	if idx > 0 && !isBundleKeyBoundary(lower[idx-1]) {
		return 0
	}
	for _, prefix := range []string{
		"password=", "passwd=", "pwd=", "secret=", "token=", "apikey=", "api_key=", "bearer ",
	} {
		if strings.HasPrefix(lower[idx:], prefix) {
			return len(prefix)
		}
	}
	return 0
}

func isBundleKeyBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', ';', '&', '?', ',', '"', '\'', '(', '[', ':':
		return true
	default:
		return false
	}
}

func isBundleValDelim(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', ';', '&', ',', '"', '\'', ')', ']':
		return true
	default:
		return false
	}
}
