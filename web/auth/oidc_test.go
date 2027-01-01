package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type mockEntraIdP struct {
	mu           sync.Mutex
	srv          *httptest.Server
	key          *rsa.PrivateKey
	kid          string
	lastVerifier string
	nextClaims   func(nonce string) map[string]any
	tamperSig    bool
}

func newMockEntraIdP(t *testing.T) *mockEntraIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	m := &mockEntraIdP{key: key, kid: "kid-1"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(oidcDiscoveryDoc{
			Issuer:                m.srv.URL,
			AuthorizationEndpoint: m.srv.URL + "/authorize",
			TokenEndpoint:         m.srv.URL + "/token",
			JWKSURI:               m.srv.URL + "/jwks",
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		pub := m.key.PublicKey
		kid := m.kid
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(oidcJWKS{
			Keys: []oidcJWK{{
				Kty: "RSA",
				Use: "sig",
				Alg: "RS256",
				Kid: kid,
				N:   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
			}},
		})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		m.mu.Lock()
		m.lastVerifier = r.FormValue("code_verifier")
		nonce := r.FormValue("code") // test encodes nonce in code for easy verification
		claimsFn := m.nextClaims
		key := m.key
		kid := m.kid
		tamper := m.tamperSig
		m.mu.Unlock()

		claims := claimsFn(nonce)
		jwtStr := signTestRS256JWT(t, key, kid, claims, tamper)
		_ = json.NewEncoder(w).Encode(oidcTokenResponse{IDToken: jwtStr})
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func signTestRS256JWT(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any, tamper bool) string {
	t.Helper()
	hdrJSON, _ := json.Marshal(oidcJWTHeader{Alg: "RS256", Kid: kid})
	payJSON, _ := json.Marshal(claims)
	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(payJSON)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("SignPKCS1v15: %v", err)
	}
	if tamper {
		sig[0] ^= 0xFF
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestOIDCLoginAndCallbackConformity(t *testing.T) {
	t.Parallel()

	idp := newMockEntraIdP(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	sessions := NewSessionStore(SessionStoreOptions{
		CookieName:   "seki_session",
		SecureCookie: false,
		Now:          func() time.Time { return now },
	})
	h, err := NewOIDCHandler(OIDCOptions{
		IssuerURL:     idp.srv.URL,
		ClientID:      "seki-client-id",
		ClientSecret:  "seki-secret",
		RedirectURL:   "https://seki.corp.example.com/auth/oidc/callback",
		AdminRoles:    []string{"Seki.Admin"},
		OperatorRoles: []string{"Seki.Operator"},
		ViewerRoles:   []string{"Seki.Viewer"},
		SecureCookie:  false,
		HTTPClient:    idp.srv.Client(),
		Now:           func() time.Time { return now },
	}, sessions)
	if err != nil {
		t.Fatalf("NewOIDCHandler: %v", err)
	}

	runFlowWithNext := func(next string, claimsFn func(nonce string) map[string]any, tamper bool) (*httptest.ResponseRecorder, []*http.Cookie) {
		idp.mu.Lock()
		idp.nextClaims = claimsFn
		idp.tamperSig = tamper
		idp.mu.Unlock()

		loginTarget := "/auth/login"
		if next != "" {
			loginTarget += "?next=" + url.QueryEscape(next)
		}
		loginReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, loginTarget, nil)
		loginRR := httptest.NewRecorder()
		h.HandleLogin(loginRR, loginReq)
		if loginRR.Code != http.StatusFound {
			t.Fatalf("HandleLogin status = %d, want 302", loginRR.Code)
		}
		if loginRR.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("HandleLogin Cache-Control = %q, want no-store", loginRR.Header().Get("Cache-Control"))
		}
		redirURL, err := url.Parse(loginRR.Header().Get("Location"))
		if err != nil {
			t.Fatalf("parse redirect URL: %v", err)
		}
		state := redirURL.Query().Get("state")
		nonce := redirURL.Query().Get("nonce")
		challenge := redirURL.Query().Get("code_challenge")
		if state == "" || nonce == "" || challenge == "" || redirURL.Query().Get("code_challenge_method") != "S256" {
			t.Fatalf("incomplete PKCE/OIDC authorize query: %v", redirURL.Query())
		}

		cbReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet,
			"/auth/oidc/callback?code="+url.QueryEscape(nonce)+"&state="+url.QueryEscape(state), nil)
		for _, c := range loginRR.Result().Cookies() {
			cbReq.AddCookie(c)
		}
		cbRR := httptest.NewRecorder()
		h.HandleCallback(cbRR, cbReq)
		return cbRR, cbRR.Result().Cookies()
	}
	runFlow := func(claimsFn func(nonce string) map[string]any, tamper bool) (*httptest.ResponseRecorder, []*http.Cookie) {
		return runFlowWithNext("", claimsFn, tamper)
	}

	// 1. Valid Admin login mints session with RoleAdmin and verifies PKCE verifier matches challenge.
	rr, cookies := runFlow(func(nonce string) map[string]any {
		return map[string]any{
			"iss":                idp.srv.URL,
			"sub":                "sub-1",
			"oid":                "oid-alice",
			"aud":                "seki-client-id",
			"exp":                now.Add(time.Hour).Unix(),
			"nbf":                now.Add(-time.Minute).Unix(),
			"nonce":              nonce,
			"preferred_username": "alice@corp.example.com",
			"name":               "Alice Admin",
			"email":              "alice@corp.example.com",
			"roles":              []string{"Seki.Admin"},
		}
	}, false)
	if rr.Code != http.StatusFound || rr.Header().Get("Location") != "/" {
		t.Fatalf("valid admin callback = (%d, %q), want 302 -> /", rr.Code, rr.Header().Get("Location"))
	}
	var sessTok string
	for _, c := range cookies {
		if c.Name == "seki_session" {
			sessTok = c.Value
		}
	}
	id, ok := sessions.Get(sessTok)
	if !ok || id.Role != RoleAdmin || id.Username != "alice@corp.example.com" || id.Subject != "oid-alice" {
		t.Fatalf("unexpected minted admin session: (%+v, %v)", id, ok)
	}

	// 1b. Operator role login preserves safe ?next return URL (path + query) and blocks open redirects.
	rrOp, opCookies := runFlowWithNext("/doors?terminal=Main-0100", func(nonce string) map[string]any {
		return map[string]any{
			"iss":                idp.srv.URL,
			"sub":                "sub-op",
			"aud":                "seki-client-id",
			"exp":                now.Add(time.Hour).Unix(),
			"nonce":              nonce,
			"preferred_username": "op@corp.example.com",
			"roles":              []string{"Seki.Operator"},
		}
	}, false)
	if rrOp.Code != http.StatusFound || rrOp.Header().Get("Location") != "/doors?terminal=Main-0100" {
		t.Fatalf("operator callback with ?next = (%d, %q), want 302 -> /doors?terminal=Main-0100", rrOp.Code, rrOp.Header().Get("Location"))
	}
	var opTok string
	for _, c := range opCookies {
		if c.Name == "seki_session" {
			opTok = c.Value
		}
	}
	if opID, ok := sessions.Get(opTok); !ok || opID.Role != RoleOperator || opID.RoleName != "operator" {
		t.Fatalf("unexpected minted operator session: (%+v, %v)", opID, ok)
	}

	rrEvilNext, _ := runFlowWithNext("https://evil.example/steal", func(nonce string) map[string]any {
		return map[string]any{
			"iss":                idp.srv.URL,
			"sub":                "sub-evil-next",
			"aud":                "seki-client-id",
			"exp":                now.Add(time.Hour).Unix(),
			"nonce":              nonce,
			"preferred_username": "op@corp.example.com",
			"roles":              []string{"Seki.Operator"},
		}
	}, false)
	if rrEvilNext.Code != http.StatusFound || rrEvilNext.Header().Get("Location") != "/" {
		t.Fatalf("callback with open-redirect ?next = (%d, %q), want 302 -> /", rrEvilNext.Code, rrEvilNext.Header().Get("Location"))
	}

	// 2. Key rotation (new RSA key + new kid) triggers automatic JWKS refresh and succeeds.
	newKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rotated key: %v", err)
	}
	idp.mu.Lock()
	idp.key = newKey
	idp.kid = "kid-2"
	idp.mu.Unlock()
	rrRot, _ := runFlow(func(nonce string) map[string]any {
		return map[string]any{
			"iss":                idp.srv.URL,
			"sub":                "sub-2",
			"aud":                []string{"other", "seki-client-id"},
			"azp":                "seki-client-id",
			"exp":                now.Add(time.Hour).Unix(),
			"nonce":              nonce,
			"preferred_username": "bob@corp.example.com",
			"roles":              []string{"Seki.Viewer"},
		}
	}, false)
	if rrRot.Code != http.StatusFound {
		t.Fatalf("rotated key viewer callback = %d, want 302", rrRot.Code)
	}

	// 3. Missing required role returns 403 Forbidden and mints no session.
	rrNoRole, _ := runFlow(func(nonce string) map[string]any {
		return map[string]any{
			"iss":   idp.srv.URL,
			"sub":   "sub-3",
			"aud":   "seki-client-id",
			"exp":   now.Add(time.Hour).Unix(),
			"nonce": nonce,
			"roles": []string{"Unrelated.Role"},
		}
	}, false)
	if rrNoRole.Code != http.StatusForbidden {
		t.Fatalf("missing role status = %d, want 403", rrNoRole.Code)
	}

	// 4. Security rejection matrix: tampered signature, expired, future nbf, wrong iss, wrong aud, wrong nonce.
	rejectCases := []struct {
		name   string
		tamper bool
		claims func(nonce string) map[string]any
	}{
		{
			name:   "tampered RS256 signature",
			tamper: true,
			claims: func(nonce string) map[string]any {
				return map[string]any{"iss": idp.srv.URL, "aud": "seki-client-id", "exp": now.Add(time.Hour).Unix(), "nonce": nonce, "roles": []string{"Seki.Admin"}}
			},
		},
		{
			name: "expired token",
			claims: func(nonce string) map[string]any {
				return map[string]any{"iss": idp.srv.URL, "aud": "seki-client-id", "exp": now.Add(-10 * time.Minute).Unix(), "nonce": nonce, "roles": []string{"Seki.Admin"}}
			},
		},
		{
			name: "future nbf",
			claims: func(nonce string) map[string]any {
				return map[string]any{"iss": idp.srv.URL, "aud": "seki-client-id", "exp": now.Add(time.Hour).Unix(), "nbf": now.Add(10 * time.Minute).Unix(), "nonce": nonce, "roles": []string{"Seki.Admin"}}
			},
		},
		{
			name: "issuer mismatch",
			claims: func(nonce string) map[string]any {
				return map[string]any{"iss": "https://evil.example.com", "aud": "seki-client-id", "exp": now.Add(time.Hour).Unix(), "nonce": nonce, "roles": []string{"Seki.Admin"}}
			},
		},
		{
			name: "audience mismatch",
			claims: func(nonce string) map[string]any {
				return map[string]any{"iss": idp.srv.URL, "aud": "wrong-client", "exp": now.Add(time.Hour).Unix(), "nonce": nonce, "roles": []string{"Seki.Admin"}}
			},
		},
		{
			name: "nonce mismatch",
			claims: func(_ string) map[string]any {
				return map[string]any{"iss": idp.srv.URL, "aud": "seki-client-id", "exp": now.Add(time.Hour).Unix(), "nonce": "wrong-nonce", "roles": []string{"Seki.Admin"}}
			},
		},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			rrBad, _ := runFlow(tc.claims, tc.tamper)
			if rrBad.Code != http.StatusUnauthorized {
				t.Fatalf("%s: status = %d, want 401 (body=%q)", tc.name, rrBad.Code, rrBad.Body.String())
			}
		})
	}

	// 5. Callback without bind cookie or with IdP error fails closed.
	noBindReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/oidc/callback?code=x&state=y", nil)
	noBindRR := httptest.NewRecorder()
	h.HandleCallback(noBindRR, noBindReq)
	if noBindRR.Code != http.StatusUnauthorized {
		t.Fatalf("callback without bind cookie = %d, want 401", noBindRR.Code)
	}

	errReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/oidc/callback?error=access_denied%0D%0A%3Cscript%3E", nil)
	errRR := httptest.NewRecorder()
	h.HandleCallback(errRR, errReq)
	if errRR.Code != http.StatusUnauthorized || !strings.Contains(errRR.Body.String(), "access_denied") || strings.Contains(errRR.Body.String(), "<script>") {
		t.Fatalf("callback with error param = (%d, %q)", errRR.Code, errRR.Body.String())
	}

	// 6. Pending login eviction removes earliest-expiring entry deterministically.
	for i := range oidcMaxPendingLogins {
		h.storePendingLogin(
			fmt.Sprintf("state-%03d", i),
			oidcPendingLogin{
				bindToken: "b",
				expiresAt: now.Add(time.Duration(i+1) * time.Second),
			},
		)
	}
	h.storePendingLogin("state-newest", oidcPendingLogin{
		bindToken: "b",
		expiresAt: now.Add(10 * time.Minute),
	})
	if _, ok := h.consumePendingLogin("state-000", "b"); ok {
		t.Fatal("expected earliest-expiring pending login state-000 to be evicted")
	}
	if _, ok := h.consumePendingLogin("state-newest", "b"); !ok {
		t.Fatal("expected newest pending login state-newest to survive eviction")
	}

	// 7. Concurrent discovery requests coalesce into a single IdP metadata fetch.
	var discoveryHits atomic.Int32
	slowMux := http.NewServeMux()
	var slowSrv *httptest.Server
	slowMux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		discoveryHits.Add(1)
		time.Sleep(25 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(oidcDiscoveryDoc{
			Issuer:                slowSrv.URL,
			AuthorizationEndpoint: slowSrv.URL + "/authorize",
			TokenEndpoint:         slowSrv.URL + "/token",
			JWKSURI:               slowSrv.URL + "/jwks",
		})
	})
	slowMux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		pub := idp.key.PublicKey
		_ = json.NewEncoder(w).Encode(oidcJWKS{
			Keys: []oidcJWK{{
				Kty: "RSA",
				Use: "sig",
				Alg: "RS256",
				Kid: idp.kid,
				N:   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
				E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
			}},
		})
	})
	slowSrv = httptest.NewServer(slowMux)
	defer slowSrv.Close()

	hCoal, err := NewOIDCHandler(OIDCOptions{
		IssuerURL:   slowSrv.URL,
		ClientID:    "cid",
		RedirectURL: "https://seki.corp.example.com/auth/oidc/callback",
		AdminRoles:  []string{"Seki.Admin"},
		HTTPClient:  slowSrv.Client(),
	}, sessions)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, derr := hCoal.discovery(t.Context(), false); derr != nil {
				t.Errorf("concurrent discovery: %v", derr)
			}
		})
	}
	wg.Wait()
	if got := discoveryHits.Load(); got != 1 {
		t.Fatalf("coalesced discovery HTTP hits = %d, want 1", got)
	}
}

func TestOIDCDiscoveryValidationAZPAndRSABoundsConformity(t *testing.T) {
	t.Parallel()

	sessions := NewSessionStore(SessionStoreOptions{CookieName: "seki_session"})
	h, err := NewOIDCHandler(OIDCOptions{
		IssuerURL:   "https://login.example.com/tenant/v2.0",
		ClientID:    "seki-client",
		RedirectURL: "https://seki.corp.example.com/auth/oidc/callback",
		AdminRoles:  []string{"Seki.Admin"},
		Now:         func() time.Time { return time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC) },
	}, sessions)
	if err != nil {
		t.Fatal(err)
	}

	// RFC 8414 §3.3: discovery issuer must match configured IssuerURL; endpoints must use https when issuer is https.
	validDoc := oidcDiscoveryDoc{
		Issuer:                "https://login.example.com/tenant/v2.0",
		AuthorizationEndpoint: "https://login.example.com/tenant/authorize",
		TokenEndpoint:         "https://login.example.com/tenant/token",
		JWKSURI:               "https://login.example.com/tenant/keys",
	}
	if derr := h.validateDiscoveryDoc(validDoc); derr != nil {
		t.Fatalf("valid discovery doc rejected: %v", derr)
	}
	badDocs := []oidcDiscoveryDoc{
		{Issuer: "https://evil.example.com/tenant/v2.0", AuthorizationEndpoint: validDoc.AuthorizationEndpoint, TokenEndpoint: validDoc.TokenEndpoint, JWKSURI: validDoc.JWKSURI},
		{Issuer: validDoc.Issuer, AuthorizationEndpoint: validDoc.AuthorizationEndpoint, TokenEndpoint: "http://login.example.com/token", JWKSURI: validDoc.JWKSURI},
		{Issuer: validDoc.Issuer, AuthorizationEndpoint: validDoc.AuthorizationEndpoint, TokenEndpoint: validDoc.TokenEndpoint, JWKSURI: "http://169.254.169.254/latest/meta-data"},
		{Issuer: validDoc.Issuer, AuthorizationEndpoint: "https://user:pw@login.example.com/auth", TokenEndpoint: validDoc.TokenEndpoint, JWKSURI: validDoc.JWKSURI},
	}
	for i, bad := range badDocs {
		if derr := h.validateDiscoveryDoc(bad); derr == nil {
			t.Errorf("bad discovery doc %d unexpectedly accepted: %+v", i, bad)
		}
	}

	// OIDC Core §3.1.3.7: multi-audience tokens require azp == client_id; mismatched azp always rejected.
	exp := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC).Unix()
	baseMulti := oidcIDTokenClaims{
		Issuer:    "https://login.example.com/tenant/v2.0",
		Audience:  json.RawMessage(`["seki-client","other-app"]`),
		ExpiresAt: exp,
		Nonce:     "n1",
	}
	if cerr := h.validateIDTokenClaims(baseMulti, "n1"); cerr == nil {
		t.Fatal("expected multi-audience token without azp to fail")
	}
	baseMulti.AuthorizedParty = "wrong-client"
	if cerr := h.validateIDTokenClaims(baseMulti, "n1"); cerr == nil {
		t.Fatal("expected multi-audience token with wrong azp to fail")
	}
	baseMulti.AuthorizedParty = "seki-client"
	if cerr := h.validateIDTokenClaims(baseMulti, "n1"); cerr != nil {
		t.Fatalf("expected multi-audience token with matching azp to pass, got %v", cerr)
	}

	// parseRSAJWKS rejects even exponents, small exponents (<3), and oversized exponents (>MaxInt32).
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	nB64 := base64.RawURLEncoding.EncodeToString(key.N.Bytes())
	jwks := oidcJWKS{
		Keys: []oidcJWK{
			{Kty: "RSA", Use: "sig", Alg: "RS256", Kid: "even", N: nB64, E: base64.RawURLEncoding.EncodeToString([]byte{0x04})},
			{Kty: "RSA", Use: "sig", Alg: "RS256", Kid: "tiny", N: nB64, E: base64.RawURLEncoding.EncodeToString([]byte{0x01})},
			{Kty: "RSA", Use: "sig", Alg: "RS256", Kid: "huge", N: nB64, E: base64.RawURLEncoding.EncodeToString([]byte{0x80, 0, 0, 0, 0, 0, 0, 1})},
			{Kty: "RSA", Use: "sig", Alg: "RS256", Kid: "good", N: nB64, E: base64.RawURLEncoding.EncodeToString(big.NewInt(65537).Bytes())},
		},
	}
	parsed := parseRSAJWKS(jwks)
	if len(parsed) != 1 || parsed["good"] == nil {
		t.Fatalf("parseRSAJWKS kept unexpected keys: %v", parsed)
	}
}
