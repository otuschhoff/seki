package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/otuschhoff/tblx"
	"github.com/spf13/cobra"

	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/internal/fsutil"
)

const (
	defaultBundleAuditLimit = 200
	bundleFilePerm          = 0o600
	bundleTimestampLayout   = "20060102-150405Z"
	redactedPlaceholder     = "[REDACTED]"
)

type bundleMeta struct {
	GeneratedAt time.Time         `json:"generated_at"`
	Version     string            `json:"sekictl_version"`
	OS          string            `json:"os"`
	Arch        string            `json:"arch"`
	OfflineMode bool              `json:"offline_mode"`
	RedactPII   bool              `json:"redact_pii"`
	AuditLimit  int               `json:"audit_limit"`
	Errors      map[string]string `json:"errors,omitempty"`
}

type bundleFile struct {
	name string
	data []byte
}

func newDebugBundleCmd(opts *rootOpts) *cobra.Command {
	var (
		outPath   string
		limit     int
		redactPII bool
	)
	cmd := &cobra.Command{
		Use:     "bundle",
		Aliases: []string{"support-bundle"},
		Short:   "Collect a redacted diagnostic .tar.gz support bundle (live IPC or --offline)",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			now := time.Now().UTC()
			target := strings.TrimSpace(outPath)
			if target == "" {
				target = fmt.Sprintf("seki-bundle-%s.tar.gz", now.Format(bundleTimestampLayout))
			}
			if limit < 0 {
				limit = 0
			}
			var (
				files   []bundleFile
				meta    bundleMeta
				offline bool
			)
			_, offline, err := queryState(opts, cmd.ErrOrStderr(), func(r stateReader) (struct{}, error) {
				files, meta = collectDiagnosticBundle(cmd.Context(), r, now, limit, redactPII)
				return struct{}{}, nil
			})
			if err != nil {
				return err
			}
			meta.OfflineMode = offline
			metaJSON, err := json.MarshalIndent(meta, "", "  ")
			if err != nil {
				return fmt.Errorf("marshal bundle metadata: %w", err)
			}
			allFiles := make([]bundleFile, 0, len(files)+1)
			allFiles = append(allFiles, bundleFile{name: "meta.json", data: metaJSON})
			allFiles = append(allFiles, files...)

			archive, err := buildTarGzBundle(allFiles, now)
			if err != nil {
				return fmt.Errorf("build bundle archive: %w", err)
			}
			if err := fsutil.AtomicWriteFile(target, archive, bundleFilePerm); err != nil {
				return fmt.Errorf("write diagnostic bundle %q: %w", target, err)
			}

			rows := make([]tblx.Row, 0, len(allFiles))
			for _, f := range allFiles {
				rows = append(rows, tblx.Row{f.name, len(f.data)})
			}
			model := tblx.Table{
				Title:   fmt.Sprintf("Diagnostic Bundle Written: %s (%d bytes, %d section errors)", target, len(archive), len(meta.Errors)),
				Columns: []tblx.Column{tblx.LeftColumn("File"), tblx.RightColumn("Bytes")},
				Rows:    rows,
			}
			return renderAndExport(cmd, model, tableFlags{})
		},
	}
	cmd.Flags().StringVarP(&outPath, "out", "o", "", "Output .tar.gz file path (default seki-bundle-YYYYMMDD-HHMMSSZ.tar.gz)")
	cmd.Flags().IntVar(&limit, "limit", defaultBundleAuditLimit, "Maximum recent audit entries included per stream (0 = skip)")
	cmd.Flags().BoolVar(&redactPII, "redact-pii", true, "Redact badge numbers and raw swipe payloads in audit excerpts")
	return cmd
}

func addBundleJSON(files *[]bundleFile, errs map[string]string, name string, val any, err error) {
	if err != nil {
		errs[name] = sanitizeBundleError(err.Error())
		return
	}
	raw, merr := json.MarshalIndent(val, "", "  ")
	if merr != nil {
		errs[name] = sanitizeBundleError(merr.Error())
		return
	}
	*files = append(*files, bundleFile{name: name, data: raw})
}

// sanitizeBundleError scrubs credentials that may appear inside wrapped
// driver/config errors (URL userinfo passwords, ODBC/query password/pwd/token/
// secret/apikey parameters, and Bearer tokens) before writing meta.json into a
// shareable support bundle. Always applied regardless of --redact-pii.
func sanitizeBundleError(raw string) string {
	return redactKVSecrets(redactURLCredentials(raw))
}

func redactURLCredentials(s string) string {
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
		for authEnd < len(s) && !isURLAuthDelim(s[authEnd]) {
			authEnd++
		}
		auth := s[schemeEnd:authEnd]
		if at := strings.LastIndexByte(auth, '@'); at >= 0 {
			userInfo := auth[:at]
			if colon := strings.IndexByte(userInfo, ':'); colon >= 0 {
				out.WriteString(userInfo[:colon+1])
				out.WriteString(redactedPlaceholder)
				out.WriteString(auth[at:])
			} else {
				out.WriteString(auth)
			}
		} else {
			out.WriteString(auth)
		}
		i = authEnd
	}
	return out.String()
}

func isURLAuthDelim(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '/', '?', '#', '"', '\'', ';', ',', ')', ']':
		return true
	default:
		return false
	}
}

func redactKVSecrets(s string) string {
	lower := strings.ToLower(s)
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		if matchLen := matchSecretPrefixAt(lower, i); matchLen > 0 {
			out.WriteString(s[i : i+matchLen])
			valStart := i + matchLen
			valEnd := valStart
			for valEnd < len(s) && !isSecretValDelim(s[valEnd]) {
				valEnd++
			}
			if valEnd > valStart {
				out.WriteString(redactedPlaceholder)
			}
			i = valEnd
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func matchSecretPrefixAt(lower string, idx int) int {
	if idx > 0 && !isSecretKeyBoundary(lower[idx-1]) {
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

func isSecretKeyBoundary(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', ';', '&', '?', ',', '"', '\'', '(', '[', ':':
		return true
	default:
		return false
	}
}

func isSecretValDelim(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', ';', '&', ',', '"', '\'', ')', ']':
		return true
	default:
		return false
	}
}

func redactConfigAuditEntries(entries []audit.ConfigEntry) []audit.ConfigEntry {
	out := make([]audit.ConfigEntry, len(entries))
	for i, e := range entries {
		if e.Badge != "" {
			e.Badge = redactedPlaceholder
		}
		if e.Details != "" {
			e.Details = redactedPlaceholder
		}
		out[i] = e
	}
	return out
}

func redactTerminalAuditEntries(entries []audit.TerminalEntry) []audit.TerminalEntry {
	out := make([]audit.TerminalEntry, len(entries))
	for i, e := range entries {
		if e.Badge != "" {
			e.Badge = redactedPlaceholder
		}
		if e.Raw != "" {
			e.Raw = redactedPlaceholder
		}
		out[i] = e
	}
	return out
}

func collectDiagnosticBundle(ctx context.Context, r stateReader, now time.Time, limit int, redactPII bool) ([]bundleFile, bundleMeta) {
	errs := make(map[string]string)
	var files []bundleFile

	if cl, ok := r.(*control.Client); ok {
		ping, err := cl.Ping(ctx)
		addBundleJSON(&files, errs, "ping.json", ping, err)
	}
	terms, err := r.ListTerminals(ctx)
	addBundleJSON(&files, errs, "terminals.json", terms, err)

	ords, err := r.ListOrders(ctx)
	addBundleJSON(&files, errs, "orders.json", ords, err)

	dbCfg, err := r.DBConfig(ctx)
	addBundleJSON(&files, errs, "db_config.json", dbCfg, err)

	dbHealth, err := r.DBHealth(ctx)
	addBundleJSON(&files, errs, "db_health.json", dbHealth, err)

	recStatus, err := r.RecordingStatus(ctx)
	addBundleJSON(&files, errs, "recording_status.json", recStatus, err)

	audStatus, err := r.AuditStatus(ctx)
	addBundleJSON(&files, errs, "audit_status.json", audStatus, err)

	if limit > 0 {
		cfgEntries, cerr := r.AuditConfigEntries(ctx, "", limit, "", "", "")
		if cerr == nil && redactPII {
			cfgEntries = redactConfigAuditEntries(cfgEntries)
		}
		addBundleJSON(&files, errs, "audit_changes.json", cfgEntries, cerr)

		termEntries, terr := r.AuditTerminalEntries(ctx, "", limit, "", "", "")
		if terr == nil && redactPII {
			termEntries = redactTerminalAuditEntries(termEntries)
		}
		addBundleJSON(&files, errs, "audit_bookings.json", termEntries, terr)
	}

	meta := bundleMeta{
		GeneratedAt: now,
		Version:     version,
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		RedactPII:   redactPII,
		AuditLimit:  limit,
	}
	if len(errs) > 0 {
		meta.Errors = errs
	}
	return files, meta
}

func buildTarGzBundle(files []bundleFile, modTime time.Time) ([]byte, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, f := range files {
		hdr := &tar.Header{
			Name:    f.name,
			Mode:    bundleFilePerm,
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
