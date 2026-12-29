package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tblxexport "github.com/otuschhoff/tblx/export"

	"github.com/otuschhoff/seki/web/auth"
)

func TestTableExportCSVJSONXLSXViaTblx(t *testing.T) {
	t.Parallel()

	_, sessions, h := newTestWebServer(t, &fakeControlClient{})
	viewerTok, err := sessions.Create(auth.Identity{
		Subject:  "v1",
		Username: "viewer@corp.example.com",
		Role:     auth.RoleViewer,
		Provider: "spnego",
	})
	if err != nil {
		t.Fatal(err)
	}
	viewerCookie := &http.Cookie{Name: DefaultSecureCookieName, Value: viewerTok}

	doExport := func(body string, withAuth, withCSRF bool) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/export", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if withAuth {
			req.AddCookie(viewerCookie)
		}
		if withCSRF {
			req.Header.Set("Origin", DefaultExternalURL)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set(csrfHeaderName, csrfHeaderValue)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr
	}

	// Unauthenticated -> 401; missing CSRF -> 403.
	if rr := doExport(`{"format":"csv","headers":["ID"],"rows":[]}`, false, true); rr.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d, want 401", rr.Code)
	}
	if rr := doExport(`{"format":"csv","headers":["ID"],"rows":[]}`, true, false); rr.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF status = %d, want 403", rr.Code)
	}

	// CSV export neutralizes formulas and sanitizes filename.
	csvBody := `{"format":"csv","filename":"../seki-terminals;evil","title":"Terminals","headers":["ID","Name","Doors"],"rows":[["0100","=CMD()",12],["0200","Main Gate",4]]}`
	rrCSV := doExport(csvBody, true, true)
	if rrCSV.Code != http.StatusOK {
		t.Fatalf("CSV export status = %d, body=%s", rrCSV.Code, rrCSV.Body.String())
	}
	if cd := rrCSV.Header().Get("Content-Disposition"); cd != `attachment; filename="seki-terminalsevil.csv"` {
		t.Fatalf("CSV Content-Disposition = %q", cd)
	}
	if !strings.Contains(rrCSV.Body.String(), "'=CMD()") || !strings.Contains(rrCSV.Body.String(), "Main Gate") {
		t.Fatalf("unexpected CSV output:\n%s", rrCSV.Body.String())
	}

	// JSON export uses tblx normalized keys and preserves numeric 0 / booleans.
	jsonBody := `{"format":"json","filename":"seki-doors","title":"Doors","headers":["Door ID","Terminal","Count","Active"],"rows":[["0102","SiteA-AC",0,true]]}`
	rrJSON := doExport(jsonBody, true, true)
	if rrJSON.Code != http.StatusOK {
		t.Fatalf("JSON export status = %d, body=%s", rrJSON.Code, rrJSON.Body.String())
	}
	var records []map[string]string
	if err := json.Unmarshal(rrJSON.Body.Bytes(), &records); err != nil {
		t.Fatalf("unmarshal exported JSON: %v", err)
	}
	if len(records) != 1 || records[0]["door_id"] != "0102" || records[0]["terminal"] != "SiteA-AC" || records[0]["count"] != "0" || records[0]["active"] != "true" {
		t.Fatalf("unexpected exported JSON records: %+v", records)
	}

	// XLSX export produces a real readable Excel workbook via tblx/export.
	xlsxBody := `{"format":"xlsx","filename":"seki-terminals","title":"Terminals","headers":["ID","Name","Online","Doors"],"rows":[["0100","SiteA-AC",true,12]]}`
	rrXLSX := doExport(xlsxBody, true, true)
	if rrXLSX.Code != http.StatusOK {
		t.Fatalf("XLSX export status = %d, body=%s", rrXLSX.Code, rrXLSX.Body.String())
	}
	if ct := rrXLSX.Header().Get("Content-Type"); !strings.Contains(ct, "spreadsheetml.sheet") {
		t.Fatalf("XLSX Content-Type = %q", ct)
	}
	wb, err := tblxexport.ReadXLSXBytes(rrXLSX.Body.Bytes())
	if err != nil {
		t.Fatalf("ReadXLSXBytes: %v", err)
	}
	if len(wb.Sheets) != 1 || wb.Sheets[0].Name != "Terminals" || len(wb.Sheets[0].Rows) != 2 {
		t.Fatalf("unexpected XLSX workbook: %+v", wb.Sheets)
	}

	// Invalid format, empty headers, and trailing JSON data fail with 400.
	for _, bad := range []string{
		`{"format":"pdf","headers":["ID"],"rows":[]}`,
		`{"format":"csv","headers":[],"rows":[]}`,
		`{"format":"csv","headers":["ID"],"rows":[]}{"extra":1}`,
	} {
		if rr := doExport(bad, true, true); rr.Code != http.StatusBadRequest {
			t.Fatalf("bad request %s status = %d, want 400", bad, rr.Code)
		}
	}
}
