package auth

import (
	"bytes"
	"context"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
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
	adGroupAuthTimeout     = 10 * time.Second
	adGroupAuthMaxEntries  = 512
	// Active Directory root-DN subtree searches always emit search references for
	// subordinate naming contexts (DomainDnsZones, ForestDnsZones, CN=Configuration,
	// and child domains). adkit bounds ignored search references by MaxEntries, so
	// keep this >= 32 while still enforcing strict len(entries) == 1 uniqueness.
	adUserSearchMaxEntries = 32
	adAccountDisableBit    = 0x0002
	ntlmSignature          = "NTLMSSP\x00"
	asn1ClassApplication   = 1
	spnegoTagMechTypes     = 0
	spnegoTagMechToken     = 2
	spnegoTagNegState      = 0
	spnegoTagSupportedMech = 1
	spnegoTagResponseToken = 2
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
	mechTok, _, _, err := extractSPNEGOToken(raw)
	return mechTok, err
}

func spnegoOIDs() (asn1.ObjectIdentifier, asn1.ObjectIdentifier, asn1.ObjectIdentifier) {
	return asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 2},
		asn1.ObjectIdentifier{1, 2, 840, 113554, 1, 2, 2},
		asn1.ObjectIdentifier{1, 2, 840, 48018, 1, 2, 2}
}

func extractSPNEGOToken(raw []byte) ([]byte, asn1.ObjectIdentifier, bool, error) {
	if len(raw) == 0 || len(raw) > maxNegotiateTokenBytes {
		return nil, nil, false, fmt.Errorf("%w: negotiate token length %d out of bounds", ErrInvalidToken, len(raw))
	}
	if bytes.HasPrefix(raw, []byte(ntlmSignature)) {
		return nil, nil, false, fmt.Errorf("%w: NTLM tokens are not accepted (Kerberos required)", ErrInvalidToken)
	}
	var outer asn1.RawValue
	rest, err := asn1.Unmarshal(raw, &outer)
	if err != nil || len(rest) != 0 || outer.Class != asn1ClassApplication || outer.Tag != 0 || !outer.IsCompound {
		return nil, nil, false, fmt.Errorf("%w: malformed GSS-API initial context token", ErrInvalidToken)
	}
	var mechOID asn1.ObjectIdentifier
	inner, err := asn1.Unmarshal(outer.Bytes, &mechOID)
	if err != nil {
		return nil, nil, false, fmt.Errorf("%w: malformed GSS-API mechanism OID", ErrInvalidToken)
	}

	oidSPNEGO, oidKRB5, oidMSKRB5 := spnegoOIDs()
	if mechOID.Equal(oidKRB5) || mechOID.Equal(oidMSKRB5) {
		return raw, mechOID, false, nil
	}
	if !mechOID.Equal(oidSPNEGO) {
		return nil, nil, false, fmt.Errorf("%w: unsupported GSS-API mechanism OID %s", ErrInvalidToken, mechOID.String())
	}
	mechTok, chosenOID, err := unwrapNegTokenInit(inner)
	if err != nil {
		return nil, nil, false, err
	}
	return mechTok, chosenOID, true, nil
}

func unwrapNegTokenInit(body []byte) ([]byte, asn1.ObjectIdentifier, error) {
	// NegTokenInit ::= [0] EXPLICIT SEQUENCE { mechTypes [0], reqFlags [1] OPT, mechToken [2] OCTET STRING OPT, ... }
	var tagged asn1.RawValue
	rest, err := asn1.Unmarshal(body, &tagged)
	if err != nil || len(rest) != 0 || tagged.Class != asn1.ClassContextSpecific || tagged.Tag != 0 || !tagged.IsCompound {
		return nil, nil, fmt.Errorf("%w: expected SPNEGO NegTokenInit", ErrInvalidToken)
	}
	var seq asn1.RawValue
	rest, err = asn1.Unmarshal(tagged.Bytes, &seq)
	if err != nil || len(rest) != 0 || seq.Tag != asn1.TagSequence || !seq.IsCompound {
		return nil, nil, fmt.Errorf("%w: malformed SPNEGO NegTokenInit sequence", ErrInvalidToken)
	}

	_, oidKRB5, oidMSKRB5 := spnegoOIDs()
	chosenOID := oidKRB5
	var mechToken []byte

	cursor := seq.Bytes
	for len(cursor) > 0 {
		var field asn1.RawValue
		cursor, err = asn1.Unmarshal(cursor, &field)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: malformed SPNEGO NegTokenInit field", ErrInvalidToken)
		}
		if field.Class != asn1.ClassContextSpecific {
			continue
		}
		switch field.Tag {
		case spnegoTagMechTypes:
			oid, merr := selectKRB5MechType(field.Bytes, oidKRB5, oidMSKRB5)
			if merr != nil {
				return nil, nil, merr
			}
			chosenOID = oid
		case spnegoTagMechToken:
			if _, merr := asn1.Unmarshal(field.Bytes, &mechToken); merr != nil || len(mechToken) == 0 {
				return nil, nil, fmt.Errorf("%w: malformed SPNEGO mechToken", ErrInvalidToken)
			}
		}
	}
	if len(mechToken) == 0 {
		return nil, nil, fmt.Errorf("%w: SPNEGO NegTokenInit missing mechToken", ErrInvalidToken)
	}
	if bytes.HasPrefix(mechToken, []byte(ntlmSignature)) {
		return nil, nil, fmt.Errorf("%w: SPNEGO-wrapped NTLM tokens are not accepted", ErrInvalidToken)
	}
	return mechToken, chosenOID, nil
}

func selectKRB5MechType(raw []byte, oidKRB5, oidMSKRB5 asn1.ObjectIdentifier) (asn1.ObjectIdentifier, error) {
	var mechTypes []asn1.ObjectIdentifier
	rest, err := asn1.Unmarshal(raw, &mechTypes)
	if err != nil || len(rest) != 0 || len(mechTypes) == 0 {
		return nil, fmt.Errorf("%w: malformed SPNEGO mechTypes", ErrInvalidToken)
	}
	// Preserve client preference order between MS legacy KRB5 and standard KRB5
	// per RFC 4178 §4.2.2 so Windows SSPI clients verify supportedMech cleanly.
	for _, offered := range mechTypes {
		if offered.Equal(oidKRB5) || offered.Equal(oidMSKRB5) {
			return offered, nil
		}
	}
	return nil, fmt.Errorf("%w: SPNEGO mechTypes does not offer Kerberos", ErrInvalidToken)
}

// WrapSPNEGONegTokenResp encodes an RFC 4178 §4.2.2 SPNEGO NegTokenResp with
// negState = accept-completed (0), supportedMech (defaulting to RFC 4121 KRB5
// OID 1.2.840.113554.1.2.2), and optional responseToken (the Kerberos AP-REP).
func WrapSPNEGONegTokenResp(apRep []byte, supportedMech asn1.ObjectIdentifier) ([]byte, error) {
	_, oidKRB5, _ := spnegoOIDs()
	if len(supportedMech) == 0 {
		supportedMech = oidKRB5
	}
	negStateBytes, err := asn1.Marshal(asn1.Enumerated(0))
	if err != nil {
		return nil, fmt.Errorf("marshal SPNEGO negState: %w", err)
	}
	taggedState, err := asn1.Marshal(asn1.RawValue{
		Class:      asn1.ClassContextSpecific,
		Tag:        spnegoTagNegState,
		IsCompound: true,
		Bytes:      negStateBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal SPNEGO negState tag: %w", err)
	}

	mechOIDBytes, err := asn1.Marshal(supportedMech)
	if err != nil {
		return nil, fmt.Errorf("marshal SPNEGO supportedMech: %w", err)
	}
	taggedMech, err := asn1.Marshal(asn1.RawValue{
		Class:      asn1.ClassContextSpecific,
		Tag:        spnegoTagSupportedMech,
		IsCompound: true,
		Bytes:      mechOIDBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal SPNEGO supportedMech tag: %w", err)
	}

	seqBody := slices.Concat(taggedState, taggedMech)
	if len(apRep) > 0 {
		respOctet, rerr := asn1.Marshal(apRep)
		if rerr != nil {
			return nil, fmt.Errorf("marshal SPNEGO responseToken: %w", rerr)
		}
		taggedResp, rerr := asn1.Marshal(asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        spnegoTagResponseToken,
			IsCompound: true,
			Bytes:      respOctet,
		})
		if rerr != nil {
			return nil, fmt.Errorf("marshal SPNEGO responseToken tag: %w", rerr)
		}
		seqBody = append(seqBody, taggedResp...)
	}

	seq, err := asn1.Marshal(asn1.RawValue{
		Class:      asn1.ClassUniversal,
		Tag:        asn1.TagSequence,
		IsCompound: true,
		Bytes:      seqBody,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal SPNEGO NegTokenResp sequence: %w", err)
	}
	out, err := asn1.Marshal(asn1.RawValue{
		Class:      asn1.ClassContextSpecific,
		Tag:        1,
		IsCompound: true,
		Bytes:      seq,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal SPNEGO NegTokenResp outer tag: %w", err)
	}
	return out, nil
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
	setNoStoreHeaders(w)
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
	mechTok, chosenOID, wasSPNEGO, err := extractSPNEGOToken(rawTok)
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
		slog.WarnContext(r.Context(), "SPNEGO directory authorization failed", "principal", res.Principal, "err", err)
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
	if stored, ok := h.sessions.Get(sessToken); ok {
		id = stored
	}
	h.writeNegotiateSuccess(w, r, sessToken, id, res.ReplyToken, chosenOID, wasSPNEGO)
}

func (h *SPNEGOHandler) writeNegotiateSuccess(
	w http.ResponseWriter,
	r *http.Request,
	sessToken string,
	id Identity,
	replyToken []byte,
	chosenOID asn1.ObjectIdentifier,
	wasSPNEGO bool,
) {
	if len(replyToken) > 0 {
		wireReply := replyToken
		if wasSPNEGO {
			if wrapped, werr := WrapSPNEGONegTokenResp(replyToken, chosenOID); werr == nil {
				wireReply = wrapped
			}
		}
		w.Header().Set("WWW-Authenticate", "Negotiate "+base64.StdEncoding.EncodeToString(wireReply))
	}
	h.sessions.SetCookie(w, sessToken)
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if raw, merr := json.Marshal(id); merr == nil {
			_, _ = w.Write(append(raw, '\n'))
			return
		}
	}
	target := sanitizeReturnTo(r.URL.Query().Get("next"))
	//nolint:gosec // G710: target is strictly constrained to a same-origin relative path by sanitizeReturnTo
	http.Redirect(w, r, target, http.StatusFound)
}

// ADGroupAuthorizerOptions configures [NewADGroupAuthorizer].
type ADGroupAuthorizerOptions struct {
	Domain         string
	KeytabFile     string
	Principal      string
	Rotation       KeytabRotationOptions
	AdminGroups    []string
	OperatorGroups []string
	ViewerGroups   []string
	CacheTTL       time.Duration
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
	if len(opts.AdminGroups) == 0 && len(opts.OperatorGroups) == 0 && len(opts.ViewerGroups) == 0 {
		return nil, errors.New("spnego: at least one admin_groups, operator_groups, or viewer_groups DN is required")
	}
	ttl := opts.CacheTTL
	if ttl <= 0 {
		ttl = adGroupAuthCacheTTL
	}
	clientCfg := adcli.ClientConfig{
		Domain:      strings.TrimSpace(opts.Domain),
		ReadProfile: adclient.BulkReadProfile(),
	}
	credCfg := buildAdcliCredentialConfig(opts.KeytabFile, opts.Principal, opts.Rotation)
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

// StartPasswordRotation starts adkit's managed background keytab rotation loop
// on the underlying AD client (drained cleanly by [ADGroupAuthorizer.Close]).
func (a *ADGroupAuthorizer) StartPasswordRotation() error {
	if a == nil || a.client == nil {
		return adkrb.ErrPasswordRotationUnsupported
	}
	if err := a.client.StartPasswordRotation(); err != nil {
		return fmt.Errorf("start AD keytab password rotation: %w", err)
	}
	return nil
}

// RotatePassword forces an immediate RFC 3244 kpasswd rotation of the service
// principal and any configured additional SPNs in the shared keytab.
func (a *ADGroupAuthorizer) RotatePassword(ctx context.Context) (adkrb.RotationResult, error) {
	if a == nil || a.client == nil {
		return adkrb.RotationResult{}, adkrb.ErrPasswordRotationUnsupported
	}
	res, err := a.client.RotatePassword(ctx)
	if err != nil {
		return adkrb.RotationResult{}, fmt.Errorf("rotate keytab password: %w", err)
	}
	return res, nil
}

// RotatePasswordIfDue checks the keytab age against its rotation interval and
// rotates only when due.
func (a *ADGroupAuthorizer) RotatePasswordIfDue(ctx context.Context) (adkrb.RotationResult, error) {
	if a == nil || a.client == nil {
		return adkrb.RotationResult{}, adkrb.ErrPasswordRotationUnsupported
	}
	res, err := a.client.RotatePasswordIfDue(ctx)
	if err != nil {
		return adkrb.RotationResult{}, fmt.Errorf("check/rotate keytab password: %w", err)
	}
	return res, nil
}

// RotationStatus returns detached, non-secret keytab rotation diagnostics.
func (a *ADGroupAuthorizer) RotationStatus() adkrb.RotationStatus {
	if a == nil || a.client == nil {
		return adkrb.RotationStatus{}
	}
	return a.client.RotationStatus()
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
			nowWrite := time.Now()
			if len(a.cache) >= adGroupAuthMaxEntries {
				a.evictCacheEntryLocked(nowWrite)
			}
			a.cache[key] = cachedADAuth{
				role:        fl.role,
				displayName: fl.displayName,
				email:       fl.email,
				expiresAt:   nowWrite.Add(a.cacheTTL),
			}
		}
		close(fl.done)
		a.mu.Unlock()
	}()

	// Detach shared singleflight AD query with a bounded timeout so one canceled
	// HTTP request cannot abort concurrent authentications for the same user.
	queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), adGroupAuthTimeout)
	fl.role, fl.displayName, fl.email, fl.err = a.queryUserRole(queryCtx, bare)
	cancel()
	if ctx.Err() != nil {
		return RoleNone, "", "", fmt.Errorf("AD group authorization caller canceled: %w", ctx.Err())
	}
	return fl.role, fl.displayName, fl.email, fl.err
}

// evictCacheEntryLocked prunes expired entries first and, if the cache is still
// at capacity, removes the single earliest-expiring entry (preventing a full-
// cache clear avalanche under high user concurrency).
func (a *ADGroupAuthorizer) evictCacheEntryLocked(now time.Time) {
	for k, v := range a.cache {
		if !now.Before(v.expiresAt) {
			delete(a.cache, k)
		}
	}
	if len(a.cache) < adGroupAuthMaxEntries {
		return
	}
	var (
		evictKey string
		evictExp time.Time
		found    bool
	)
	for k, v := range a.cache {
		if !found || v.expiresAt.Before(evictExp) {
			evictKey = k
			evictExp = v.expiresAt
			found = true
		}
	}
	if found {
		delete(a.cache, evictKey)
	}
}

func (a *ADGroupAuthorizer) queryUserRole(ctx context.Context, sam string) (Role, string, string, error) {
	enabledOnly := true
	entries, err := a.client.SearchUsers(ctx, directory.UserSearchOptions{
		SAMAccountName: sam,
		Enabled:        &enabledOnly,
		MaxEntries:     adUserSearchMaxEntries,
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
	if ok, err := a.memberOfAny(ctx, entry.DN, a.opts.OperatorGroups); err != nil {
		return RoleNone, "", "", err
	} else if ok {
		return RoleOperator, displayName, email, nil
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

// KeytabNegotiateVerifier verifies incoming Kerberos AP-REQ tokens against a
// hardened service keytab via adkit's [adkrb.NewAcceptor] with automatic
// cross-request RFC 4120 §3.2.3 AP-REQ replay protection.
type KeytabNegotiateVerifier struct {
	acceptor *adkrb.Acceptor
}

// NewKeytabNegotiateVerifier loads and validates keytabPath via adkit with
// automatic keytab hot-reloading enabled so rotated keytabs take effect without
// restarting sekiweb.
func NewKeytabNegotiateVerifier(keytabPath, servicePrincipal string) (*KeytabNegotiateVerifier, error) {
	acc, err := adkrb.NewAcceptor(adkrb.AcceptorOptions{
		Keytab:           keytabPath,
		ServicePrincipal: servicePrincipal,
		AutoReload:       true,
	})
	if err != nil {
		return nil, fmt.Errorf("init SPNEGO keytab acceptor: %w", err)
	}
	return &KeytabNegotiateVerifier{acceptor: acc}, nil
}

// Reload immediately refreshes the in-memory SPNEGO service keytab from disk
// (preserving the previous valid keytab if reload fails).
func (v *KeytabNegotiateVerifier) Reload() error {
	if v == nil || v.acceptor == nil {
		return nil
	}
	if err := v.acceptor.Reload(); err != nil {
		return fmt.Errorf("reload SPNEGO service keytab: %w", err)
	}
	return nil
}

// VerifyNegotiate validates a Kerberos AP-REQ mechToken via adkit's acceptor
// session, enforcing SPN matching, clock-skew bounds, and cross-session replay
// detection, and returns the verified client principal, realm, and AP-REP
// mutual-authentication reply token.
func (v *KeytabNegotiateVerifier) VerifyNegotiate(ctx context.Context, token []byte) (NegotiateResult, error) {
	if v == nil || v.acceptor == nil {
		return NegotiateResult{}, errors.New("spnego: verifier closed")
	}
	sess, err := v.acceptor.NewSession(ctx, nil)
	if err != nil {
		return NegotiateResult{}, fmt.Errorf("open SPNEGO acceptor session: %w", err)
	}
	defer func() { _ = sess.Close() }()

	reply, established, err := sess.Accept(token)
	if err != nil || !established {
		return NegotiateResult{}, fmt.Errorf("%w: Kerberos AP-REQ verification failed", ErrInvalidToken)
	}
	principal, realm, ok := sess.Principal()
	if !ok || principal == "" {
		return NegotiateResult{}, fmt.Errorf("%w: Kerberos principal unavailable after AP-REQ acceptance", ErrInvalidToken)
	}
	return NegotiateResult{
		Principal:  principal,
		Realm:      realm,
		ReplyToken: reply,
	}, nil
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
