package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	oidcHTTPTimeout      = 10 * time.Second
	oidcMaxBodyBytes     = 1 << 20 // 1 MiB cap on OIDC discovery/JWKS/token responses
	oidcMetadataCacheTTL = 15 * time.Minute
	oidcJWKSMinRefresh   = 30 * time.Second
	oidcLoginStateTTL    = 5 * time.Minute
	oidcMaxPendingLogins = 256
	oidcClockSkew        = 2 * time.Minute
	oidcJWTPartCount     = 3
	oidcBindCookieSecure = "__Host-seki_oidc_bind"
	oidcBindCookieDev    = "seki_oidc_bind"
	oidcMaxErrorCodeLen  = 64
	minRSAPublicExponent = 3
	minRSAModulusBits    = 2048
	maxRSAExponentBytes  = 8
)

// OIDCOptions configures [NewOIDCHandler].
type OIDCOptions struct {
	IssuerURL     string
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	AdminRoles    []string
	OperatorRoles []string
	ViewerRoles   []string
	SecureCookie  bool
	HTTPClient    *http.Client
	Now           func() time.Time
}

type oidcDiscoveryDoc struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

type oidcJWKS struct {
	Keys []oidcJWK `json:"keys"`
}

type oidcJWK struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type oidcPendingLogin struct {
	nonce        string
	codeVerifier string
	bindToken    string
	returnTo     string
	expiresAt    time.Time
}

type oidcTokenResponse struct {
	IDToken string `json:"id_token"`
}

type oidcJWTHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

type oidcIDTokenClaims struct {
	Issuer            string          `json:"iss"`
	Subject           string          `json:"sub"`
	ObjectID          string          `json:"oid"`
	Audience          json.RawMessage `json:"aud"`
	AuthorizedParty   string          `json:"azp"`
	ExpiresAt         int64           `json:"exp"`
	NotBefore         int64           `json:"nbf"`
	Nonce             string          `json:"nonce"`
	PreferredUsername string          `json:"preferred_username"`
	UPN               string          `json:"upn"`
	Name              string          `json:"name"`
	Email             string          `json:"email"`
	Roles             []string        `json:"roles"`
	Groups            []string        `json:"groups"`
}

type oidcMetaFlight struct {
	done chan struct{}
	doc  oidcDiscoveryDoc
	err  error
}

// OIDCHandler implements Microsoft Entra ID OpenID Connect Authorization Code
// flow with PKCE (S256), RS256 JWKS verification, single-use login state bound
// to an HttpOnly cookie, and Entra App Role RBAC mapping.
type OIDCHandler struct {
	opts       OIDCOptions
	sessions   *SessionStore
	http       *http.Client
	now        func() time.Time
	bindCookie string

	metaMu           sync.Mutex
	doc              oidcDiscoveryDoc
	keys             map[string]*rsa.PublicKey
	metaExpires      time.Time
	lastForceRefresh time.Time
	metaFlight       *oidcMetaFlight

	loginMu       sync.Mutex
	pendingLogins map[string]oidcPendingLogin
}

// NewOIDCHandler constructs an [OIDCHandler] without performing network I/O.
func NewOIDCHandler(opts OIDCOptions, sessions *SessionStore) (*OIDCHandler, error) {
	if sessions == nil {
		return nil, errors.New("oidc: session store is required")
	}
	opts.IssuerURL = strings.TrimRight(strings.TrimSpace(opts.IssuerURL), "/")
	if opts.IssuerURL == "" || strings.TrimSpace(opts.ClientID) == "" || strings.TrimSpace(opts.RedirectURL) == "" {
		return nil, errors.New("oidc: issuer_url, client_id, and redirect_url are required")
	}
	cli := opts.HTTPClient
	if cli == nil {
		cli = &http.Client{Timeout: oidcHTTPTimeout}
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	bindName := oidcBindCookieDev
	if opts.SecureCookie {
		bindName = oidcBindCookieSecure
	}
	return &OIDCHandler{
		opts:          opts,
		sessions:      sessions,
		http:          cli,
		now:           nowFn,
		bindCookie:    bindName,
		keys:          make(map[string]*rsa.PublicKey),
		pendingLogins: make(map[string]oidcPendingLogin),
	}, nil
}

// HandleLogin initiates the Entra ID OIDC Authorization Code + PKCE login flow.
func (h *OIDCHandler) HandleLogin(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	doc, err := h.discovery(r.Context(), false)
	if err != nil {
		http.Error(w, "OIDC provider discovery unavailable", http.StatusBadGateway)
		return
	}
	authURL, err := url.Parse(doc.AuthorizationEndpoint)
	if err != nil {
		http.Error(w, "invalid OIDC authorization endpoint", http.StatusBadGateway)
		return
	}
	state, err := randomBase64URL()
	if err != nil {
		http.Error(w, "failed initializing login state", http.StatusInternalServerError)
		return
	}
	nonce, err := randomBase64URL()
	if err != nil {
		http.Error(w, "failed initializing login nonce", http.StatusInternalServerError)
		return
	}
	verifier, err := randomBase64URL()
	if err != nil {
		http.Error(w, "failed initializing PKCE verifier", http.StatusInternalServerError)
		return
	}
	bindToken, err := randomBase64URL()
	if err != nil {
		http.Error(w, "failed initializing login binding token", http.StatusInternalServerError)
		return
	}

	h.storePendingLogin(state, oidcPendingLogin{
		nonce:        nonce,
		codeVerifier: verifier,
		bindToken:    bindToken,
		returnTo:     sanitizeReturnTo(r.URL.Query().Get("next")),
		expiresAt:    h.now().UTC().Add(oidcLoginStateTTL),
	})

	//nolint:gosec // G124: Secure is controlled by cfg.TLS.AllowInsecureHTTP (true by default under TLS)
	http.SetCookie(w, &http.Cookie{
		Name:     h.bindCookie,
		Value:    bindToken,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.opts.SecureCookie,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(oidcLoginStateTTL.Seconds()),
	})

	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	q := authURL.Query()
	q.Set("client_id", h.opts.ClientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", h.opts.RedirectURL)
	q.Set("response_mode", "query")
	q.Set("scope", "openid profile email")
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()

	http.Redirect(w, r, authURL.String(), http.StatusFound)
}

// HandleCallback validates the OIDC authorization callback, verifies the RS256
// ID token and Entra App Roles, and mints a server-side admin session.
func (h *OIDCHandler) HandleCallback(w http.ResponseWriter, r *http.Request) {
	setNoStoreHeaders(w)
	h.clearLoginBindCookie(w)
	q := r.URL.Query()
	if errCode := sanitizeOIDCErrorCode(q.Get("error")); errCode != "" {
		http.Error(w, "OIDC authentication failed: "+errCode, http.StatusUnauthorized)
		return
	}
	code := strings.TrimSpace(q.Get("code"))
	state := strings.TrimSpace(q.Get("state"))
	if code == "" || state == "" {
		http.Error(w, "missing OIDC code or state parameter", http.StatusBadRequest)
		return
	}
	bindCookie, err := r.Cookie(h.bindCookie)
	if err != nil || strings.TrimSpace(bindCookie.Value) == "" {
		http.Error(w, "missing OIDC login binding cookie", http.StatusUnauthorized)
		return
	}
	pending, ok := h.consumePendingLogin(state, bindCookie.Value)
	if !ok {
		http.Error(w, "invalid or expired OIDC login state", http.StatusUnauthorized)
		return
	}

	idToken, err := h.exchangeCode(r.Context(), code, pending.codeVerifier)
	if err != nil {
		http.Error(w, "OIDC token exchange failed", http.StatusBadGateway)
		return
	}
	claims, err := h.verifyIDToken(r.Context(), idToken, pending.nonce)
	if err != nil {
		http.Error(w, "OIDC ID token verification failed", http.StatusUnauthorized)
		return
	}

	role := ResolveRole(slices.Concat(claims.Roles, claims.Groups), h.opts.AdminRoles, h.opts.OperatorRoles, h.opts.ViewerRoles)
	if role == RoleNone {
		http.Error(w, ErrForbidden.Error(), http.StatusForbidden)
		return
	}

	id := identityFromOIDCClaims(claims, role, h.now().UTC())
	sessToken, err := h.sessions.Create(id)
	if err != nil {
		http.Error(w, "failed creating session", http.StatusInternalServerError)
		return
	}
	h.sessions.SetCookie(w, sessToken)
	http.Redirect(w, r, sanitizeReturnTo(pending.returnTo), http.StatusFound)
}

func identityFromOIDCClaims(claims oidcIDTokenClaims, role Role, now time.Time) Identity {
	sub := strings.TrimSpace(claims.ObjectID)
	if sub == "" {
		sub = strings.TrimSpace(claims.Subject)
	}
	user := strings.TrimSpace(claims.PreferredUsername)
	if user == "" {
		user = strings.TrimSpace(claims.UPN)
	}
	if user == "" {
		user = strings.TrimSpace(claims.Email)
	}
	if user == "" {
		user = sub
	}
	exp := time.Unix(claims.ExpiresAt, 0).UTC()
	if !exp.After(now) {
		exp = now.Add(oidcClockSkew)
	}
	return Identity{
		Subject:     sub,
		Username:    user,
		DisplayName: strings.TrimSpace(claims.Name),
		Email:       strings.TrimSpace(claims.Email),
		Role:        role,
		Provider:    "oidc",
		ExpiresAt:   exp,
	}
}

func (h *OIDCHandler) clearLoginBindCookie(w http.ResponseWriter) {
	//nolint:gosec // G124: Secure mirrors login-binding cookie configuration for browser deletion
	http.SetCookie(w, &http.Cookie{
		Name:     h.bindCookie,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   h.opts.SecureCookie,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
}

func sanitizeOIDCErrorCode(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(trimmed), oidcMaxErrorCodeLen))
	for i := range len(trimmed) {
		ch := trimmed[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' || ch == '.' {
			b.WriteByte(ch)
			if b.Len() >= oidcMaxErrorCodeLen {
				break
			}
		}
	}
	return b.String()
}

func (h *OIDCHandler) storePendingLogin(state string, entry oidcPendingLogin) {
	now := h.now().UTC()
	h.loginMu.Lock()
	defer h.loginMu.Unlock()
	for k, v := range h.pendingLogins {
		if !now.Before(v.expiresAt) {
			delete(h.pendingLogins, k)
		}
	}
	if len(h.pendingLogins) >= oidcMaxPendingLogins {
		// Evict the earliest-expiring pending login deterministically (FIFO/LRU).
		var (
			evictKey string
			evictExp time.Time
			found    bool
		)
		for k, v := range h.pendingLogins {
			if !found || v.expiresAt.Before(evictExp) {
				evictKey = k
				evictExp = v.expiresAt
				found = true
			}
		}
		if found {
			delete(h.pendingLogins, evictKey)
		}
	}
	h.pendingLogins[state] = entry
}

func (h *OIDCHandler) consumePendingLogin(state, bindToken string) (oidcPendingLogin, bool) {
	now := h.now().UTC()
	h.loginMu.Lock()
	entry, ok := h.pendingLogins[state]
	delete(h.pendingLogins, state)
	h.loginMu.Unlock()
	if !ok || !now.Before(entry.expiresAt) {
		return oidcPendingLogin{}, false
	}
	if subtle.ConstantTimeCompare([]byte(entry.bindToken), []byte(bindToken)) != 1 {
		return oidcPendingLogin{}, false
	}
	return entry, true
}

func (h *OIDCHandler) discovery(ctx context.Context, forceRefresh bool) (oidcDiscoveryDoc, error) {
	now := h.now().UTC()
	h.metaMu.Lock()
	if !forceRefresh && h.doc.TokenEndpoint != "" && now.Before(h.metaExpires) {
		doc := h.doc
		h.metaMu.Unlock()
		return doc, nil
	}
	if fl := h.metaFlight; fl != nil {
		h.metaMu.Unlock()
		select {
		case <-fl.done:
			return fl.doc, fl.err
		case <-ctx.Done():
			return oidcDiscoveryDoc{}, fmt.Errorf("wait for OIDC discovery: %w", ctx.Err())
		}
	}
	fl := &oidcMetaFlight{done: make(chan struct{})}
	h.metaFlight = fl
	h.metaMu.Unlock()

	// Detach the shared singleflight fetch from any single caller's cancellation
	// so one aborted browser request cannot poison concurrent waiters; each
	// waiter still enforces its own ctx deadline via select above.
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oidcHTTPTimeout)
	doc, keys, err := h.fetchDiscoveryAndJWKS(fetchCtx)
	cancel()
	h.metaMu.Lock()
	if err == nil {
		h.doc = doc
		h.keys = keys
		h.metaExpires = h.now().UTC().Add(oidcMetadataCacheTTL)
	}
	fl.doc = doc
	fl.err = err
	h.metaFlight = nil
	close(fl.done)
	h.metaMu.Unlock()
	if ctx.Err() != nil {
		return oidcDiscoveryDoc{}, fmt.Errorf("OIDC discovery caller canceled: %w", ctx.Err())
	}
	return doc, err
}

func (h *OIDCHandler) fetchDiscoveryAndJWKS(ctx context.Context) (oidcDiscoveryDoc, map[string]*rsa.PublicKey, error) {
	docURL := h.opts.IssuerURL + "/.well-known/openid-configuration"
	var doc oidcDiscoveryDoc
	if err := h.fetchJSON(ctx, docURL, &doc); err != nil {
		return oidcDiscoveryDoc{}, nil, fmt.Errorf("fetch OIDC discovery: %w", err)
	}
	if err := h.validateDiscoveryDoc(doc); err != nil {
		return oidcDiscoveryDoc{}, nil, err
	}
	var jwks oidcJWKS
	if err := h.fetchJSON(ctx, doc.JWKSURI, &jwks); err != nil {
		return oidcDiscoveryDoc{}, nil, fmt.Errorf("fetch OIDC JWKS: %w", err)
	}
	keys := parseRSAJWKS(jwks)
	if len(keys) == 0 {
		return oidcDiscoveryDoc{}, nil, errors.New("OIDC JWKS contains no usable RS256 public keys")
	}
	return doc, keys, nil
}

// validateDiscoveryDoc enforces RFC 8414 §3.3 issuer identity and strict URL
// scheme validation on authorization_endpoint, token_endpoint, and jwks_uri
// (requiring https:// whenever issuer_url uses https://) to prevent SSRF and
// IdP mix-up attacks.
func (h *OIDCHandler) validateDiscoveryDoc(doc oidcDiscoveryDoc) error {
	if strings.TrimRight(strings.TrimSpace(doc.Issuer), "/") != h.opts.IssuerURL {
		return fmt.Errorf("OIDC discovery issuer %q does not match configured issuer %q", doc.Issuer, h.opts.IssuerURL)
	}
	requireHTTPS := strings.HasPrefix(strings.ToLower(h.opts.IssuerURL), "https://")
	for _, pair := range []struct {
		name string
		raw  string
	}{
		{"authorization_endpoint", doc.AuthorizationEndpoint},
		{"token_endpoint", doc.TokenEndpoint},
		{"jwks_uri", doc.JWKSURI},
	} {
		if err := validateOIDCEndpointURL(pair.name, pair.raw, requireHTTPS); err != nil {
			return err
		}
	}
	return nil
}

func validateOIDCEndpointURL(field, raw string, requireHTTPS bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("incomplete OIDC discovery document: missing %s", field)
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("invalid OIDC discovery %s %q", field, raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if requireHTTPS && scheme != "https" {
		return fmt.Errorf("OIDC discovery %s %q must use https", field, raw)
	}
	if scheme != "https" && scheme != "http" {
		return fmt.Errorf("OIDC discovery %s %q has unsupported scheme %q", field, raw, u.Scheme)
	}
	return nil
}

func (h *OIDCHandler) lookupKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if _, err := h.discovery(ctx, false); err != nil {
		return nil, err
	}
	if key := h.getCachedKey(kid); key != nil {
		return key, nil
	}
	// Unknown kid may reflect an IdP key rotation; allow an immediate forced
	// refresh, then rate-limit repeated misses to prevent JWKS stampedes.
	now := h.now().UTC()
	h.metaMu.Lock()
	throttled := !h.lastForceRefresh.IsZero() && now.Sub(h.lastForceRefresh) < oidcJWKSMinRefresh
	if !throttled {
		h.lastForceRefresh = now
	}
	h.metaMu.Unlock()
	if throttled {
		return nil, fmt.Errorf("%w: unknown signing key id %q", ErrInvalidToken, kid)
	}
	if _, err := h.discovery(ctx, true); err != nil {
		return nil, err
	}
	if key := h.getCachedKey(kid); key != nil {
		return key, nil
	}
	return nil, fmt.Errorf("%w: unknown signing key id %q", ErrInvalidToken, kid)
}

func (h *OIDCHandler) getCachedKey(kid string) *rsa.PublicKey {
	h.metaMu.Lock()
	defer h.metaMu.Unlock()
	if kid != "" {
		return h.keys[kid]
	}
	if len(h.keys) == 1 {
		for _, k := range h.keys {
			return k
		}
	}
	return nil
}

func (h *OIDCHandler) fetchJSON(ctx context.Context, endpoint string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("build OIDC GET %q: %w", endpoint, err)
	}
	res, err := h.http.Do(req)
	if err != nil {
		return fmt.Errorf("OIDC GET %q: %w", endpoint, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, oidcMaxBodyBytes))
	if err != nil {
		return fmt.Errorf("read OIDC GET %q: %w", endpoint, err)
	}
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("OIDC GET %q HTTP %d", endpoint, res.StatusCode)
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("decode OIDC JSON from %q: %w", endpoint, err)
	}
	return nil
}

func (h *OIDCHandler) exchangeCode(ctx context.Context, code, codeVerifier string) (string, error) {
	doc, err := h.discovery(ctx, false)
	if err != nil {
		return "", err
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("client_id", h.opts.ClientID)
	form.Set("code", code)
	form.Set("redirect_uri", h.opts.RedirectURL)
	form.Set("code_verifier", codeVerifier)
	if h.opts.ClientSecret != "" {
		form.Set("client_secret", h.opts.ClientSecret)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, doc.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("build OIDC token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := h.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("OIDC token exchange: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, oidcMaxBodyBytes))
	if err != nil {
		return "", fmt.Errorf("read OIDC token response: %w", err)
	}
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("OIDC token endpoint HTTP %d", res.StatusCode)
	}
	var tr oidcTokenResponse
	if err := json.Unmarshal(body, &tr); err != nil || strings.TrimSpace(tr.IDToken) == "" {
		return "", fmt.Errorf("%w: token response missing id_token", ErrInvalidToken)
	}
	return tr.IDToken, nil
}

func (h *OIDCHandler) verifyIDToken(ctx context.Context, rawJWT, expectedNonce string) (oidcIDTokenClaims, error) {
	parts := strings.Split(rawJWT, ".")
	if len(parts) != oidcJWTPartCount {
		return oidcIDTokenClaims{}, fmt.Errorf("%w: malformed JWT segments", ErrInvalidToken)
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return oidcIDTokenClaims{}, fmt.Errorf("%w: decode JWT header", ErrInvalidToken)
	}
	var hdr oidcJWTHeader
	if uErr := json.Unmarshal(hdrBytes, &hdr); uErr != nil {
		return oidcIDTokenClaims{}, fmt.Errorf("%w: parse JWT header", ErrInvalidToken)
	}
	if hdr.Alg != "RS256" {
		return oidcIDTokenClaims{}, fmt.Errorf("%w: unsupported alg %q (require RS256)", ErrInvalidToken, hdr.Alg)
	}
	pub, err := h.lookupKey(ctx, hdr.Kid)
	if err != nil {
		return oidcIDTokenClaims{}, err
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return oidcIDTokenClaims{}, fmt.Errorf("%w: decode JWT signature", ErrInvalidToken)
	}
	signingInput := parts[0] + "." + parts[1]
	digest := sha256.Sum256([]byte(signingInput))
	if vErr := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sigBytes); vErr != nil {
		return oidcIDTokenClaims{}, fmt.Errorf("%w: signature verification failed", ErrInvalidToken)
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return oidcIDTokenClaims{}, fmt.Errorf("%w: decode JWT payload", ErrInvalidToken)
	}
	var claims oidcIDTokenClaims
	if pErr := json.Unmarshal(payloadBytes, &claims); pErr != nil {
		return oidcIDTokenClaims{}, fmt.Errorf("%w: parse JWT payload", ErrInvalidToken)
	}
	if cErr := h.validateIDTokenClaims(claims, expectedNonce); cErr != nil {
		return oidcIDTokenClaims{}, cErr
	}
	return claims, nil
}

func (h *OIDCHandler) validateIDTokenClaims(claims oidcIDTokenClaims, expectedNonce string) error {
	expectedIss := strings.TrimRight(h.opts.IssuerURL, "/")
	if strings.TrimRight(claims.Issuer, "/") != expectedIss {
		return fmt.Errorf("%w: issuer mismatch", ErrInvalidToken)
	}
	audMatched, multiAud := matchAudience(claims.Audience, h.opts.ClientID)
	if !audMatched {
		return fmt.Errorf("%w: audience mismatch", ErrInvalidToken)
	}
	// OIDC Core §3.1.3.7 rules 4 & 5: multi-audience tokens require azp == client_id,
	// and whenever azp is present it must equal client_id.
	azp := strings.TrimSpace(claims.AuthorizedParty)
	if (multiAud && azp != h.opts.ClientID) || (azp != "" && azp != h.opts.ClientID) {
		return fmt.Errorf("%w: authorized party (azp) mismatch", ErrInvalidToken)
	}
	now := h.now().UTC()
	if claims.ExpiresAt == 0 || now.After(time.Unix(claims.ExpiresAt, 0).Add(oidcClockSkew)) {
		return fmt.Errorf("%w: token expired", ErrInvalidToken)
	}
	if claims.NotBefore != 0 && now.Add(oidcClockSkew).Before(time.Unix(claims.NotBefore, 0)) {
		return fmt.Errorf("%w: token not yet valid", ErrInvalidToken)
	}
	if subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(expectedNonce)) != 1 {
		return fmt.Errorf("%w: nonce mismatch", ErrInvalidToken)
	}
	return nil
}

func matchAudience(raw json.RawMessage, clientID string) (bool, bool) {
	if len(raw) == 0 {
		return false, false
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return single == clientID, false
	}
	var multi []string
	if err := json.Unmarshal(raw, &multi); err == nil {
		return slices.Contains(multi, clientID), len(multi) > 1
	}
	return false, false
}

func parseRSAJWKS(jwks oidcJWKS) map[string]*rsa.PublicKey {
	out := make(map[string]*rsa.PublicKey, len(jwks.Keys))
	for _, k := range jwks.Keys {
		if k.Kty != "RSA" || (k.Use != "" && k.Use != "sig") || (k.Alg != "" && k.Alg != "RS256") {
			continue
		}
		nBytes, err1 := base64.RawURLEncoding.DecodeString(k.N)
		eBytes, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(nBytes) == 0 || len(eBytes) == 0 || len(eBytes) > maxRSAExponentBytes {
			continue
		}
		n := new(big.Int).SetBytes(nBytes)
		eBig := new(big.Int).SetBytes(eBytes)
		if !eBig.IsInt64() {
			continue
		}
		e64 := eBig.Int64()
		if e64 < minRSAPublicExponent || e64 > math.MaxInt32 || e64%2 == 0 || n.BitLen() < minRSAModulusBits {
			continue
		}
		out[k.Kid] = &rsa.PublicKey{N: n, E: int(e64)}
	}
	return out
}
