package auth

import (
	"bytes"
	"context"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func buildSyntheticKRB5GSSToken(t *testing.T, body []byte) []byte {
	t.Helper()
	oidBytes, err := asn1.Marshal(asn1.ObjectIdentifier{1, 2, 840, 113554, 1, 2, 2})
	if err != nil {
		t.Fatal(err)
	}
	inner := append(oidBytes, body...)
	out, err := asn1.Marshal(asn1.RawValue{
		Class:      asn1ClassApplication,
		Tag:        0,
		IsCompound: true,
		Bytes:      inner,
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func buildSyntheticSPNEGOToken(t *testing.T, mechToken []byte) []byte {
	t.Helper()
	oidSPNEGO, _ := asn1.Marshal(asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 2})
	mechOctet, _ := asn1.Marshal(mechToken)
	taggedMech, _ := asn1.Marshal(asn1.RawValue{
		Class:      asn1.ClassContextSpecific,
		Tag:        2,
		IsCompound: true,
		Bytes:      mechOctet,
	})
	seq, _ := asn1.Marshal(asn1.RawValue{
		Class:      asn1.ClassUniversal,
		Tag:        asn1.TagSequence,
		IsCompound: true,
		Bytes:      taggedMech,
	})
	negInit, _ := asn1.Marshal(asn1.RawValue{
		Class:      asn1.ClassContextSpecific,
		Tag:        0,
		IsCompound: true,
		Bytes:      seq,
	})
	out, err := asn1.Marshal(asn1.RawValue{
		Class:      asn1ClassApplication,
		Tag:        0,
		IsCompound: true,
		Bytes:      append(oidSPNEGO, negInit...),
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestExtractSPNEGOMechTokenConformity(t *testing.T) {
	t.Parallel()

	rawKRB5 := buildSyntheticKRB5GSSToken(t, []byte{0x01, 0x00, 0xAA, 0xBB})
	// 1. Raw RFC 4121 GSS-API KRB5 AP-REQ passes through verbatim.
	got, err := ExtractSPNEGOMechToken(rawKRB5)
	if err != nil || !bytes.Equal(got, rawKRB5) {
		t.Fatalf("ExtractSPNEGOMechToken(rawKRB5) = (%x, %v)", got, err)
	}

	// 2. SPNEGO NegTokenInit unwraps inner KRB5 mechToken cleanly.
	spnegoTok := buildSyntheticSPNEGOToken(t, rawKRB5)
	unwrapped, err := ExtractSPNEGOMechToken(spnegoTok)
	if err != nil || !bytes.Equal(unwrapped, rawKRB5) {
		t.Fatalf("ExtractSPNEGOMechToken(SPNEGO) = (%x, %v)", unwrapped, err)
	}

	// 3. Reject empty, oversized, raw NTLM, SPNEGO-wrapped NTLM, and malformed ASN.1.
	badTokens := [][]byte{
		nil,
		make([]byte, maxNegotiateTokenBytes+1),
		[]byte("NTLMSSP\x00\x01\x00\x00\x00"),
		buildSyntheticSPNEGOToken(t, []byte("NTLMSSP\x00\x01\x00\x00\x00")),
		{0x01, 0x02, 0x03},
	}
	for i, bad := range badTokens {
		if _, err := ExtractSPNEGOMechToken(bad); err == nil {
			t.Errorf("case %d: expected ExtractSPNEGOMechToken to reject invalid token", i)
		}
	}
}

type stubNegotiateVerifier struct {
	res NegotiateResult
	err error
}

func (s *stubNegotiateVerifier) VerifyNegotiate(_ context.Context, _ []byte) (NegotiateResult, error) {
	return s.res, s.err
}
func (s *stubNegotiateVerifier) Close() error { return nil }

type stubGroupAuthorizer struct {
	role  Role
	name  string
	email string
	err   error
}

func (s *stubGroupAuthorizer) Authorize(_ context.Context, _, _ string) (Role, string, string, error) {
	return s.role, s.name, s.email, s.err
}
func (s *stubGroupAuthorizer) Close(context.Context) error { return nil }

func TestSPNEGOHandlerConformity(t *testing.T) {
	t.Parallel()

	sessions := NewSessionStore(SessionStoreOptions{CookieName: "seki_session"})
	verifier := &stubNegotiateVerifier{
		res: NegotiateResult{Principal: "alice", Realm: "CORP.EXAMPLE.COM", ReplyToken: []byte{0x60, 0x01}},
	}
	authorizer := &stubGroupAuthorizer{role: RoleAdmin, name: "Alice Admin", email: "alice@corp.example.com"}
	h, err := NewSPNEGOHandler(verifier, authorizer, sessions)
	if err != nil {
		t.Fatalf("NewSPNEGOHandler: %v", err)
	}

	// 1. Missing Authorization header challenges with 401 + WWW-Authenticate: Negotiate.
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/spnego", nil)
	rr := httptest.NewRecorder()
	h.HandleNegotiate(rr, req)
	if rr.Code != http.StatusUnauthorized || rr.Header().Get("WWW-Authenticate") != "Negotiate" {
		t.Fatalf("challenge = (%d, %q), want (401, Negotiate)", rr.Code, rr.Header().Get("WWW-Authenticate"))
	}

	// 2. Valid SPNEGO Kerberos token mints session, emits reply token, and returns JSON when requested.
	tok := buildSyntheticSPNEGOToken(t, buildSyntheticKRB5GSSToken(t, []byte{0x01, 0x00, 0x42}))
	req2 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/spnego", nil)
	req2.Header.Set("Authorization", "Negotiate "+base64.StdEncoding.EncodeToString(tok))
	req2.Header.Set("Accept", "application/json")
	rr2 := httptest.NewRecorder()
	h.HandleNegotiate(rr2, req2)
	if rr2.Code != http.StatusOK || !strings.Contains(rr2.Header().Get("WWW-Authenticate"), "Negotiate ") {
		t.Fatalf("valid SPNEGO = (%d, www-auth=%q, body=%q)", rr2.Code, rr2.Header().Get("WWW-Authenticate"), rr2.Body.String())
	}
	if len(rr2.Result().Cookies()) == 0 {
		t.Fatal("expected session cookie on successful SPNEGO login")
	}

	// 3. Unauthorized role -> 403; AD error -> 503; verifier error -> 401; oversized -> 400.
	authorizer.role = RoleNone
	rr403 := httptest.NewRecorder()
	h.HandleNegotiate(rr403, req2)
	if rr403.Code != http.StatusForbidden {
		t.Fatalf("RoleNone status = %d, want 403", rr403.Code)
	}

	authorizer.err = errors.New("ldap unreachable")
	rr503 := httptest.NewRecorder()
	h.HandleNegotiate(rr503, req2)
	if rr503.Code != http.StatusServiceUnavailable {
		t.Fatalf("AD error status = %d, want 503", rr503.Code)
	}

	verifier.err = ErrInvalidToken
	rr401 := httptest.NewRecorder()
	h.HandleNegotiate(rr401, req2)
	if rr401.Code != http.StatusUnauthorized {
		t.Fatalf("verifier error status = %d, want 401", rr401.Code)
	}

	bigReq := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/spnego", nil)
	bigReq.Header.Set("Authorization", "Negotiate "+base64.StdEncoding.EncodeToString(make([]byte, maxNegotiateTokenBytes+16)))
	rr400 := httptest.NewRecorder()
	h.HandleNegotiate(rr400, bigReq)
	if rr400.Code != http.StatusBadRequest {
		t.Fatalf("oversized token status = %d, want 400", rr400.Code)
	}
}
