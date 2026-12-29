package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestSPAHandlerUnbuiltAssets(t *testing.T) {
	t.Parallel()

	// Repository default checkout only tracks .gitkeep (index.html is absent).
	if AssetsBuilt() {
		t.Skip("frontend/dist/index.html is present; skipping unbuilt-assets assertion")
	}
	h := NewSPAHandler(Assets())

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "frontend assets are not built") {
		t.Fatalf("GET / unbuilt = (%d, %q), want 503 with build hint", rr.Code, rr.Body.String())
	}

	// Reserved prefixes still return 404 even when assets are unbuilt.
	for _, p := range []string{"/api/v1/ping", "/auth/login"} {
		r2 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, p, nil)
		w2 := httptest.NewRecorder()
		h.ServeHTTP(w2, r2)
		if w2.Code != http.StatusNotFound {
			t.Errorf("GET %s unbuilt = %d, want 404", p, w2.Code)
		}
	}
}

func TestSPAHandlerBuiltAssetsCachingAndSecurity(t *testing.T) {
	t.Parallel()

	builtFS := fstest.MapFS{
		"index.html":            {Data: []byte("<!doctype html><html><body>sekiweb</body></html>")},
		"assets/app-abc123.js":  {Data: []byte("console.log('ok');")},
		"assets/app-abc123.css": {Data: []byte("body{color:#fff}")},
		"favicon.svg":           {Data: []byte("<svg/>")},
		".gitkeep":              {Data: []byte("")},
	}
	if !assetsBuiltIn(builtFS) {
		t.Fatal("expected assetsBuiltIn(builtFS) == true")
	}
	h := NewSPAHandler(builtFS)

	cases := []struct {
		name         string
		method       string
		path         string
		wantCode     int
		wantCC       string
		wantBodySub  string
		wantAllowHdr string
	}{
		{
			name:        "root serves index.html no-cache",
			method:      http.MethodGet,
			path:        "/",
			wantCode:    http.StatusOK,
			wantCC:      noCacheControl,
			wantBodySub: "sekiweb",
		},
		{
			name:     "HEAD root succeeds",
			method:   http.MethodHead,
			path:     "/",
			wantCode: http.StatusOK,
			wantCC:   noCacheControl,
		},
		{
			name:        "client-side SPA route falls back to index.html",
			method:      http.MethodGet,
			path:        "/terminals/0000",
			wantCode:    http.StatusOK,
			wantCC:      noCacheControl,
			wantBodySub: "sekiweb",
		},
		{
			name:        "hashed JS bundle gets immutable Cache-Control",
			method:      http.MethodGet,
			path:        "/assets/app-abc123.js",
			wantCode:    http.StatusOK,
			wantCC:      immutableCacheControl,
			wantBodySub: "console.log",
		},
		{
			name:        "non-hashed static asset gets no-cache",
			method:      http.MethodGet,
			path:        "/favicon.svg",
			wantCode:    http.StatusOK,
			wantCC:      noCacheControl,
			wantBodySub: "<svg/>",
		},
		{
			name:     "/api prefix never falls back to index.html",
			method:   http.MethodGet,
			path:     "/api/v1/does-not-exist",
			wantCode: http.StatusNotFound,
		},
		{
			name:     "/auth prefix never falls back to index.html",
			method:   http.MethodGet,
			path:     "/auth/unknown",
			wantCode: http.StatusNotFound,
		},
		{
			name:     "dotfile .gitkeep blocked with 404",
			method:   http.MethodGet,
			path:     "/.gitkeep",
			wantCode: http.StatusNotFound,
		},
		{
			name:     "backslash path rejected with 404",
			method:   http.MethodGet,
			path:     `/assets\app-abc123.js`,
			wantCode: http.StatusNotFound,
		},
		{
			name:         "POST rejected with 405 Method Not Allowed",
			method:       http.MethodPost,
			path:         "/",
			wantCode:     http.StatusMethodNotAllowed,
			wantAllowHdr: "GET, HEAD",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != tc.wantCode {
				t.Fatalf("%s %s status = %d, want %d (body=%q)", tc.method, tc.path, rr.Code, tc.wantCode, rr.Body.String())
			}
			if tc.wantCC != "" && rr.Header().Get("Cache-Control") != tc.wantCC {
				t.Errorf("Cache-Control = %q, want %q", rr.Header().Get("Cache-Control"), tc.wantCC)
			}
			if tc.wantBodySub != "" && !strings.Contains(rr.Body.String(), tc.wantBodySub) {
				t.Errorf("body = %q, want substring %q", rr.Body.String(), tc.wantBodySub)
			}
			if tc.wantAllowHdr != "" && rr.Header().Get("Allow") != tc.wantAllowHdr {
				t.Errorf("Allow = %q, want %q", rr.Header().Get("Allow"), tc.wantAllowHdr)
			}
		})
	}
}
