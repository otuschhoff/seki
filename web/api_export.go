package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	tblxexport "github.com/otuschhoff/tblx/export"

	"github.com/otuschhoff/seki/web/auth"
)

const (
	maxExportRequestBytes = 8 << 20 // 8 MiB JSON table payload cap
	maxExportRows         = 25_000
	maxExportColumns      = 100
	defaultExportName     = "seki-export"
	exportFmtCSV          = "csv"
	exportFmtJSON         = "json"
	exportFmtXLSX         = "xlsx"
)

type tableExportRequest struct {
	Format   string   `json:"format"`
	Filename string   `json:"filename,omitempty"`
	Title    string   `json:"title,omitempty"`
	Headers  []string `json:"headers"`
	Rows     [][]any  `json:"rows"`
}

func (s *Server) registerExportRoute(mux *http.ServeMux) {
	mux.Handle("POST /api/v1/export", s.requireCSRF(s.requireRole(auth.RoleViewer, s.handleTableExport)))
}

func (s *Server) handleTableExport(w http.ResponseWriter, r *http.Request) {
	req, status, err := decodeExportRequest(w, r)
	if err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}

	baseName := sanitizeExportFilename(req.Filename)
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = baseName
	}

	payload, contentType, ext, err := encodeTblxExport(r, req.Format, title, req.Headers, req.Rows)
	if err != nil {
		if errors.Is(err, tblxexport.ErrLimit) {
			writeErrorJSON(w, http.StatusRequestEntityTooLarge, "export exceeds spreadsheet size limits")
			return
		}
		s.logger.ErrorContext(r.Context(), "table export failed", "format", req.Format, "rows", len(req.Rows), "err", err)
		writeErrorJSON(w, http.StatusInternalServerError, fmt.Sprintf("export %s failed", req.Format))
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", baseName+"."+ext))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func decodeExportRequest(w http.ResponseWriter, r *http.Request) (tableExportRequest, int, error) {
	var req tableExportRequest
	limited := http.MaxBytesReader(w, r.Body, maxExportRequestBytes)
	dec := json.NewDecoder(limited)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return req, http.StatusRequestEntityTooLarge, fmt.Errorf("export payload exceeds %d byte limit", maxExportRequestBytes)
		}
		return req, http.StatusBadRequest, fmt.Errorf("invalid export JSON: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return req, http.StatusRequestEntityTooLarge, fmt.Errorf("export payload exceeds %d byte limit", maxExportRequestBytes)
		}
		return req, http.StatusBadRequest, errors.New("unexpected trailing data in export JSON")
	}

	req.Format = strings.ToLower(strings.TrimSpace(req.Format))
	switch req.Format {
	case exportFmtCSV, exportFmtJSON, exportFmtXLSX:
	default:
		return req, http.StatusBadRequest, fmt.Errorf("unsupported export format %q (want csv, json, or xlsx)", req.Format)
	}
	if len(req.Headers) == 0 || len(req.Headers) > maxExportColumns {
		return req, http.StatusBadRequest, fmt.Errorf("headers count must be between 1 and %d", maxExportColumns)
	}
	if len(req.Rows) > maxExportRows {
		return req, http.StatusBadRequest, fmt.Errorf("rows count exceeds %d row limit", maxExportRows)
	}
	return req, http.StatusOK, nil
}

func encodeTblxExport(r *http.Request, format, title string, headers []string, rows [][]any) ([]byte, string, string, error) {
	opts := tblxexport.EncodeOptions{
		MaxRows:    maxExportRows + 1,
		MaxColumns: maxExportColumns,
	}
	sheet := tblxexport.Sheet{
		Name:    tblxexport.SheetName(title),
		Headers: headers,
		Rows: func(yield func([]tblxexport.Value) bool) {
			buf := make([]tblxexport.Value, len(headers))
			for _, row := range rows {
				for i := range headers {
					if i < len(row) {
						buf[i] = toTblxValue(row[i])
					} else {
						buf[i] = tblxexport.Value{}
					}
				}
				if !yield(buf) {
					return
				}
			}
		},
	}

	var out bytes.Buffer
	switch format {
	case exportFmtCSV:
		if err := tblxexport.EncodeCSV(r.Context(), &out, sheet, opts); err != nil {
			return nil, "", "", fmt.Errorf("tblx encode csv: %w", err)
		}
		return out.Bytes(), "text/csv; charset=utf-8", exportFmtCSV, nil
	case exportFmtXLSX:
		if err := tblxexport.EncodeXLSX(r.Context(), &out, []tblxexport.Sheet{sheet}, opts); err != nil {
			return nil, "", "", fmt.Errorf("tblx encode xlsx: %w", err)
		}
		return out.Bytes(), "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", exportFmtXLSX, nil
	case exportFmtJSON:
		raw, err := encodeTblxJSON(headers, rows)
		if err != nil {
			return nil, "", "", err
		}
		return raw, "application/json; charset=utf-8", exportFmtJSON, nil
	default:
		return nil, "", "", fmt.Errorf("unsupported format %q", format)
	}
}

// encodeTblxJSON formats rows directly using tblx's normalized column keys
// (tblxexport.Keys) in a single pass, avoiding intermediate tblx.Table /
// DataFor heap copies for large exports.
func encodeTblxJSON(headers []string, rows [][]any) ([]byte, error) {
	keys := tblxexport.Keys(headers)
	records := make([]map[string]string, len(rows))
	for i, row := range rows {
		rec := make(map[string]string, len(keys))
		for j, key := range keys {
			if j < len(row) && row[j] != nil {
				rec[key] = formatExportJSONCell(row[j])
			} else {
				rec[key] = ""
			}
		}
		records[i] = rec
	}
	raw, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal tblx json: %w", err)
	}
	return append(raw, '\n'), nil
}

func formatExportJSONCell(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case bool:
		return strconv.FormatBool(val)
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int:
		return strconv.Itoa(val)
	default:
		return fmt.Sprint(val)
	}
}

func toTblxValue(v any) tblxexport.Value {
	switch val := v.(type) {
	case nil:
		return tblxexport.Value{}
	case bool:
		return tblxexport.BoolValue(val)
	case float64:
		return tblxexport.NumberValue(val)
	case int:
		return tblxexport.IntValue(val)
	case string:
		return tblxexport.TextValue(val)
	default:
		return tblxexport.TextValue(fmt.Sprint(val))
	}
}

func sanitizeExportFilename(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return defaultExportName
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for i := range len(trimmed) {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return defaultExportName
	}
	return b.String()
}
