// Package bundle builds redacted diagnostic .tar.gz support archives shared by
// sekictl debug bundle and sekiweb POST /api/v1/debug/bundle.
package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/otuschhoff/seki/audit"
)

const (
	// FilePerm is the restrictive mode (0600) assigned to archive entries and
	// written diagnostic bundle files.
	FilePerm = 0o600
	// TimestampLayout formats UTC timestamps in diagnostic bundle filenames.
	TimestampLayout = "20060102-150405Z"
	// RedactedPlaceholder replaces scrubbed credentials and PII fields.
	RedactedPlaceholder = "[REDACTED]"
)

// File represents one named entry inside a diagnostic tar.gz archive.
type File struct {
	Name string
	Data []byte
}

// AppendJSON marshals val as indented JSON and appends it to files, or records
// a credential-scrubbed error in errs when err != nil or marshaling fails.
func AppendJSON(files *[]File, errs map[string]string, name string, val any, err error) {
	if err != nil {
		errs[name] = SanitizeError(err.Error())
		return
	}
	raw, merr := json.MarshalIndent(val, "", "  ")
	if merr != nil {
		errs[name] = SanitizeError(merr.Error())
		return
	}
	*files = append(*files, File{Name: name, Data: raw})
}

// BuildTarGz encodes files into a deterministic gzip-compressed tar archive
// with mode 0600 on every entry.
func BuildTarGz(files []File, modTime time.Time) ([]byte, error) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, f := range files {
		hdr := &tar.Header{
			Name:    f.Name,
			Mode:    FilePerm,
			Size:    int64(len(f.Data)),
			ModTime: modTime,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("write tar header %q: %w", f.Name, err)
		}
		if _, err := tw.Write(f.Data); err != nil {
			_ = tw.Close()
			_ = gw.Close()
			return nil, fmt.Errorf("write tar body %q: %w", f.Name, err)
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

// RedactConfigAuditEntries returns a copy of entries with badge numbers and
// raw detail strings replaced by [RedactedPlaceholder].
func RedactConfigAuditEntries(entries []audit.ConfigEntry) []audit.ConfigEntry {
	out := make([]audit.ConfigEntry, len(entries))
	for i, e := range entries {
		if e.Badge != "" {
			e.Badge = RedactedPlaceholder
		}
		if e.Details != "" {
			e.Details = RedactedPlaceholder
		}
		out[i] = e
	}
	return out
}

// RedactTerminalAuditEntries returns a copy of entries with badge numbers and
// raw swipe payloads replaced by [RedactedPlaceholder].
func RedactTerminalAuditEntries(entries []audit.TerminalEntry) []audit.TerminalEntry {
	out := make([]audit.TerminalEntry, len(entries))
	for i, e := range entries {
		if e.Badge != "" {
			e.Badge = RedactedPlaceholder
		}
		if e.Raw != "" {
			e.Raw = RedactedPlaceholder
		}
		out[i] = e
	}
	return out
}

// SanitizeError scrubs credentials that may appear inside wrapped driver or
// HTTP errors (URL userinfo passwords, password/passwd/pwd/secret/token/apikey/
// api_key key-value parameters, Bearer tokens, and Basic auth values). Always
// applied unconditionally regardless of PII-redaction settings.
func SanitizeError(raw string) string {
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
		authority := s[schemeEnd:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			if colon := strings.IndexByte(authority[:at], ':'); colon >= 0 {
				out.WriteString(authority[:colon+1])
				out.WriteString(RedactedPlaceholder)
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
				out.WriteString(RedactedPlaceholder)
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
		"password=", "passwd=", "pwd=", "secret=", "token=", "apikey=", "api_key=", "bearer ", "basic ",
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
