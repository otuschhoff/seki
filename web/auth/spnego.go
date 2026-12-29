package auth

import (
	"bytes"
	"context"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/adkit/adcli"
	"github.com/otuschhoff/adkit/adclient"
	"github.com/otuschhoff/adkit/directory"
	adkrb "github.com/otuschhoff/adkit/kerberos"
	adldap "github.com/otuschhoff/adkit/ldap"
	"github.com/otuschhoff/adkit/schema"
)

const (
	maxNegotiateTokenBytes = 64 * 1024
	adGroupAuthCacheTTL    = 2 * time.Minute
	adGroupAuthMaxEntries  = 512
	uniqueUserSearchLimit  = 2
	adAccountDisableBit    = 0x0002
	ntlmSignature          = "NTLMSSP\x00"
	asn1ClassApplication   = 1
)

// NegotiateResult holds the verified client Kerberos identity and optional
// mutual-authentication response token from verifying an RFC 4559 HTTP
// Negotiate token.
type NegotiateResult struct {
	Principal  string
	Realm      string
	ReplyToken []byte
}

// NegotiateVerifier verifies a decoded Kerberos GSSAPI / SPNEGO token.
type NegotiateVerifier interface {
	VerifyNegotiate(ctx context.Context, token []byte) (NegotiateResult, error)
	Close() error
}

// GroupAuthorizer resolves a verified Kerberos principal to a sekiweb [Role]
// and user profile metadata via Active Directory group membership.
type GroupAuthorizer interface {
	Authorize(ctx context.Context, principal, realm string) (Role, string, string, error)
	Close(ctx context.Context) error
}

// ExtractSPNEGOMechToken validates raw (bounded to 64 KiB), rejects NTLM
// tokens fail-closed, unwraps RFC 4178 SPNEGO NegTokenInit wrappers to extract
// the inner Kerberos AP-REQ mechToken, or returns a raw RFC 4121 GSS-API KRB5
// AP-REQ token directly.
func ExtractSPNEGOMechToken(raw []byte) ([]byte, error) {
	if len(raw) == 0 || len(raw) > maxNegotiateTokenBytes {
		return nil, fmt.Errorf("%w: negotiate token length %d out of bounds", ErrInvalidToken, len(raw))
	}
	if bytes.HasPrefix(raw, []byte(ntlmSignature)) {
		return nil, fmt.Errorf("%w: NTLM tokens are not accepted (Kerberos required)", ErrInvalidToken)
	}
	var outer asn1.RawValue
	rest, err := asn1.Unmarshal(raw, &outer)
	if err != nil || len(rest) != 0 || outer.Class != asn1ClassApplication || outer.Tag != 0 || !outer.IsCompound {
		return nil, fmt.Errorf("%w: malformed GSS-API initial context token", ErrInvalidToken)
	}
	var mechOID asn1.ObjectIdentifier
	inner, err := asn1.Unmarshal(outer.Bytes, &mechOID)
	if err != nil {
		return nil, fmt.Errorf("%w: malformed GSS-API mechanism OID", ErrInvalidToken)
	}

	oidSPNEGO := asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 2}
	oidKRB5 := asn1.ObjectIdentifier{1, 2, 840, 113554, 1, 2, 2}
	oidMSKRB5 := asn1.ObjectIdentifier{1, 2, 840, 48018, 1, 2, 2}

	if mechOID.Equal(oidKRB5) || mechOID.Equal(oidMSKRB5) {
		return raw, nil
	}
	if !mechOID.Equal(oidSPNEGO) {
		return nil, fmt.Errorf("%w: unsupported GSS-API mechanism OID %s", ErrInvalidToken, mechOID.String())
	}
	return unwrapNegTokenInit(inner)
}

func unwrapNegTokenInit(body []byte) ([]byte, error) {
	// NegTokenInit ::= [0] EXPLICIT SEQUENCE { mechTypes [0], reqFlags [1] OPT, mechToken [2] OCTET STRING OPT, ... }
	var tagged asn1.RawValue
	rest, err := asn1.Unmarshal(body, &tagged)
	if err != nil || len(rest) != 0 || tagged.Class != asn1.ClassContextSpecific || tagged.Tag != 0 || !tagged.IsCompound {
		return nil, fmt.Errorf("%w: expected SPNEGO NegTokenInit", ErrInvalidToken)
	}
	var seq asn1.RawValue
	rest, err = asn1.Unmarshal(tagged.Bytes, &seq)
	if err != nil || len(rest) != 0 || seq.Tag != asn1.TagSequence || !seq.IsCompound {
		return nil, fmt.Errorf("%w: malformed SPNEGO NegTokenInit sequence", ErrInvalidToken)
	}
	cursor := seq.Bytes
	for len(cursor) > 0 {
		var field asn1.RawValue
		cursor, err = asn1.Unmarshal(cursor, &field)
		if err != nil {
			return nil, fmt.Errorf("%w: malformed SPNEGO NegTokenInit field", ErrInvalidToken)
		}
		if field.Class == asn1.ClassContextSpecific && field.Tag == 2 {
			var mechToken []byte
			if _, err := asn1.Unmarshal(field.Bytes, &mechToken); err != nil || len(mechToken) == 0 {
				return nil, fmt.Errorf("%w: malformed SPNEGO mechToken", ErrInvalidToken)
			}
			if bytes.HasPrefix(mechToken, []byte(ntlmSignature)) {
				return nil, fmt.Errorf("%w: SPNEGO-wrapped NTLM tokens are not accepted", ErrInvalidToken)
			}
			return mechToken, nil
		}
	}
	return nil, fmt.Errorf("%w: SPNEGO NegTokenInit missing mechToken", ErrInvalidToken)
}

// SPNEGOHandler implements HTTP Negotiate (RFC 4559) authentication and
// Active Directory group RBAC for sekiweb.
type SPNEGOHandler struct {
	verifier   NegotiateVerifier
	authorizer GroupAuthorizer
	sessions   *SessionStore
}

// NewSPNEGOHandler constructs an [SPNEGOHandler].
func NewSPNEGOHandler(verifier NegotiateVerifier, authorizer GroupAuthorizer, sessions *SessionStore) (*SPNEGOHandler, error) {
	if verifier == nil || authorizer == nil || sessions == nil {
		return nil, errors.New("spnego: verifier, authorizer, and session store are required")
	}
	return &SPNEGOHandler{
		verifier:   verifier,
		authorizer: authorizer,
		sessions:   sessions,
	}, nil
}

// HandleNegotiate processes GET /auth/spnego, challenging with WWW-Authenticate:
// Negotiate when absent, verifying the Kerberos ticket, checking AD groups,
// and minting an HttpOnly admin session cookie.
func (h *SPNEGOHandler) HandleNegotiate(w http.ResponseWriter, r *http.Request) {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	scheme, encoded, ok := strings.Cut(authz, " ")
	if !ok || !strings.EqualFold(scheme, "Negotiate") || strings.TrimSpace(encoded) == "" {
		w.Header().Set("WWW-Authenticate", "Negotiate")
		http.Error(w, ErrUnauthenticated.Error(), http.StatusUnauthorized)
		return
	}
	if base64.StdEncoding.DecodedLen(len(encoded)) > maxNegotiateTokenBytes {
		http.Error(w, "Negotiate token exceeds size limit", http.StatusBadRequest)
		return
	}
	rawTok, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		http.Error(w, "invalid base64 Negotiate token", http.StatusBadRequest)
		return
	}
	mechTok, err := ExtractSPNEGOMechToken(rawTok)
	if err != nil {
		w.Header().Set("WWW-Authenticate", "Negotiate")
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	res, err := h.verifier.VerifyNegotiate(r.Context(), mechTok)
	if err != nil {
		w.Header().Set("WWW-Authenticate", "Negotiate")
		http.Error(w, ErrUnauthenticated.Error(), http.StatusUnauthorized)
		return
	}
	role, displayName, email, err := h.authorizer.Authorize(r.Context(), res.Principal, res.Realm)
	if err != nil {
		http.Error(w, "directory authorization unavailable", http.StatusServiceUnavailable)
		return
	}
	if role == RoleNone {
		http.Error(w, ErrForbidden.Error(), http.StatusForbidden)
		return
	}

	user := res.Principal
	if res.Realm != "" && !strings.Contains(user, "@") {
		user = user + "@" + res.Realm
	}
	id := Identity{
		Subject:     user,
		Username:    user,
		DisplayName: displayName,
		Email:       email,
		Role:        role,
		Provider:    "spnego",
	}
	sessToken, err := h.sessions.Create(id)
	if err != nil {
		http.Error(w, "failed creating session", http.StatusInternalServerError)
		return
	}
	if len(res.ReplyToken) > 0 {
		w.Header().Set("WWW-Authenticate", "Negotiate "+base64.StdEncoding.EncodeToString(res.ReplyToken))
	}
	h.sessions.SetCookie(w, sessToken)
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		raw, merr := json.Marshal(id)
		if merr == nil {
			_, _ = w.Write(append(raw, '\n'))
			return
		}
	}
	http.Redirect(w, r, "/", http.StatusFound)
}

// ADGroupAuthorizerOptions configures [NewADGroupAuthorizer].
type ADGroupAuthorizerOptions struct {
	Domain       string
	KeytabFile   string
	AdminGroups  []string
	ViewerGroups []string
	CacheTTL     time.Duration
}

type cachedADAuth struct {
	role        Role
	displayName string
	email       string
	expiresAt   time.Time
}

type adAuthFlight struct {
	done        chan struct{}
	role        Role
	displayName string
	email       string
	err         error
}

// ADGroupAuthorizer checks transitive Active Directory group membership
// (LDAP_MATCHING_RULE_IN_CHAIN) and account enablement via adkit with a
// bounded, singleflight-coalesced TTL cache.
type ADGroupAuthorizer struct {
	opts     ADGroupAuthorizerOptions
	cacheTTL time.Duration
	client   *adclient.Client

	mu       sync.Mutex
	cache    map[string]cachedADAuth
	inFlight map[string]*adAuthFlight
}

// NewADGroupAuthorizer opens a pooled adkit client for transitive AD group RBAC.
func NewADGroupAuthorizer(opts ADGroupAuthorizerOptions) (*ADGroupAuthorizer, error) {
	if strings.TrimSpace(opts.Domain) == "" {
		return nil, errors.New("spnego: AD domain is required")
	}
	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = adGroupAuthCacheTTL
	}
	clientCfg := adcli.ClientConfig{
		Domain:      strings.TrimSpace(opts.Domain),
		ReadProfile: adclient.BulkReadProfile(),
	}
	credCfg := adcli.CredentialConfig{
		Keytab:               strings.TrimSpace(opts.KeytabFile),
		AllowFallback:        true,
		InferKeytabPrincipal: true,
	}
	cli, err := clientCfg.Open(credCfg)
	if err != nil {
		return nil, fmt.Errorf("open AD client for SPNEGO RBAC: %w", err)
	}
	return &ADGroupAuthorizer{
		opts:     opts,
		cacheTTL: ttl,
		client:   cli,
		cache:    make(map[string]cachedADAuth),
		inFlight: make(map[string]*adAuthFlight),
	}, nil
}

// Authorize resolves principal's enabled AD user object and checks transitive
// membership in configured AdminGroups and ViewerGroups.
func (a *ADGroupAuthorizer) Authorize(ctx context.Context, principal, realm string) (Role, string, string, error) {
	bare, _, err := adkrb.NormalizePrincipalAndRealm(principal, realm)
	if err != nil || bare == "" {
		return RoleNone, "", "", fmt.Errorf("%w: invalid Kerberos principal", ErrInvalidToken)
	}
	key := strings.ToLower(bare)

	now := time.Now()
	a.mu.Lock()
	if hit, ok := a.cache[key]; ok && now.Before(hit.expiresAt) {
		a.mu.Unlock()
		return hit.role, hit.displayName, hit.email, nil
	}
	if fl, ok := a.inFlight[key]; ok {
		a.mu.Unlock()
		select {
		case <-fl.done:
			return fl.role, fl.displayName, fl.email, fl.err
		case <-ctx.Done():
			return RoleNone, "", "", fmt.Errorf("wait for AD group authorization: %w", ctx.Err())
		}
	}
	fl := &adAuthFlight{done: make(chan struct{})}
	a.inFlight[key] = fl
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		delete(a.inFlight, key)
		if fl.err == nil {
			if len(a.cache) >= adGroupAuthMaxEntries {
				clear(a.cache)
			}
			a.cache[key] = cachedADAuth{
				role:        fl.role,
				displayName: fl.displayName,
				email:       fl.email,
				expiresAt:   time.Now().Add(a.cacheTTL),
			}
		}
		close(fl.done)
		a.mu.Unlock()
	}()

	fl.role, fl.displayName, fl.email, fl.err = a.queryUserRole(ctx, bare)
	return fl.role, fl.displayName, fl.email, fl.err
}

func (a *ADGroupAuthorizer) queryUserRole(ctx context.Context, sam string) (Role, string, string, error) {
	enabledOnly := true
	entries, err := a.client.SearchUsers(ctx, directory.UserSearchOptions{
		SAMAccountName: sam,
		Enabled:        &enabledOnly,
		MaxEntries:     uniqueUserSearchLimit,
		Attributes: []string{
			schema.AttrSAMAccountName,
			schema.AttrDisplayName,
			schema.AttrMail,
			schema.AttrUserAccountControl,
		},
	})
	if err != nil {
		return RoleNone, "", "", fmt.Errorf("query AD user %q: %w", sam, err)
	}
	if len(entries) != 1 {
		return RoleNone, "", "", nil
	}
	entry := entries[0]
	if uac, ok := entry.Int64(schema.AttrUserAccountControl); ok && uac&adAccountDisableBit != 0 {
		return RoleNone, "", "", nil
	}
	displayName := entry.Text(schema.AttrDisplayName)
	email := entry.Text(schema.AttrMail)

	if ok, err := a.memberOfAny(ctx, entry.DN, a.opts.AdminGroups); err != nil {
		return RoleNone, "", "", err
	} else if ok {
		return RoleAdmin, displayName, email, nil
	}
	if ok, err := a.memberOfAny(ctx, entry.DN, a.opts.ViewerGroups); err != nil {
		return RoleNone, "", "", err
	} else if ok {
		return RoleViewer, displayName, email, nil
	}
	return RoleNone, displayName, email, nil
}

func (a *ADGroupAuthorizer) memberOfAny(ctx context.Context, userDN string, groups []string) (bool, error) {
	for _, rawGroup := range groups {
		gdn := strings.TrimSpace(rawGroup)
		if gdn == "" {
			continue
		}
		rows, err := a.client.Query(ctx, adldap.SearchRequest{
			BaseDN:       gdn,
			Scope:        adldap.ScopeBaseObject,
			DerefAliases: adldap.NeverDerefAliases,
			SizeLimit:    1,
			Filter:       directory.FilterAnd(directory.FilterGroups(), directory.FilterInChain(schema.AttrMember, userDN)),
			Attributes:   []string{schema.AttrObjectGUID},
		})
		if err != nil {
			return false, fmt.Errorf("check AD group %q membership: %w", gdn, err)
		}
		if len(rows) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// Close closes the underlying adkit client.
func (a *ADGroupAuthorizer) Close(ctx context.Context) error {
	if a == nil || a.client == nil {
		return nil
	}
	if err := a.client.Close(ctx); err != nil {
		return fmt.Errorf("close AD group authorizer: %w", err)
	}
	return nil
}

// KeytabNegotiateVerifier validates service keytab configuration via adkit's
// [adkrb.NewAcceptor]. Until adkit exports direct principal extraction from
// non-SASL HTTP Negotiate AP-REQ tokens, VerifyNegotiate fails closed with an
// actionable error after validating the keytab at startup.
type KeytabNegotiateVerifier struct {
	acceptor *adkrb.Acceptor
}

// NewKeytabNegotiateVerifier loads and validates keytabPath via adkit.
func NewKeytabNegotiateVerifier(keytabPath, servicePrincipal string) (*KeytabNegotiateVerifier, error) {
	acc, err := adkrb.NewAcceptor(adkrb.AcceptorOptions{
		Keytab:           keytabPath,
		ServicePrincipal: servicePrincipal,
	})
	if err != nil {
		return nil, fmt.Errorf("init SPNEGO keytab acceptor: %w", err)
	}
	return &KeytabNegotiateVerifier{acceptor: acc}, nil
}

// VerifyNegotiate validates token via the underlying adkit acceptor session.
func (v *KeytabNegotiateVerifier) VerifyNegotiate(ctx context.Context, token []byte) (NegotiateResult, error) {
	if v == nil || v.acceptor == nil {
		return NegotiateResult{}, errors.New("spnego: verifier closed")
	}
	sess, err := v.acceptor.NewSession(ctx, nil)
	if err != nil {
		return NegotiateResult{}, fmt.Errorf("open SPNEGO acceptor session: %w", err)
	}
	defer func() { _ = sess.Close() }()

	if _, established, err := sess.Accept(token); err != nil || !established {
		return NegotiateResult{}, fmt.Errorf("%w: Kerberos AP-REQ verification failed", ErrInvalidToken)
	}
	return NegotiateResult{}, errors.New("spnego: HTTP Negotiate principal extraction requires adkit AcceptorSession.Principal support")
}

// Close erases the loaded service keytab material.
func (v *KeytabNegotiateVerifier) Close() error {
	if v == nil || v.acceptor == nil {
		return nil
	}
	if err := v.acceptor.Close(); err != nil {
		return fmt.Errorf("close SPNEGO verifier: %w", err)
	}
	return nil
}
