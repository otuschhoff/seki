package auth

import (
	"bytes"
	"context"
	"encoding/asn1"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	adgss "github.com/otuschhoff/adkit/kerberos/gssapi"
	krbclient "github.com/otuschhoff/gokrb5/v9/client"
	krbconfig "github.com/otuschhoff/gokrb5/v9/config"
	"github.com/otuschhoff/gokrb5/v9/keytab"
	"github.com/otuschhoff/gokrb5/v9/messages"
	"github.com/otuschhoff/gokrb5/v9/types"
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

	// 2b. HTML redirect respects sanitized ?next return URL and blocks open redirects.
	reqHTML := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/spnego?next=/terminals/0100", nil)
	reqHTML.Header.Set("Authorization", "Negotiate "+base64.StdEncoding.EncodeToString(tok))
	reqHTML.Header.Set("Accept", "text/html")
	rrHTML := httptest.NewRecorder()
	h.HandleNegotiate(rrHTML, reqHTML)
	if rrHTML.Code != http.StatusFound || rrHTML.Header().Get("Location") != "/terminals/0100" {
		t.Fatalf("SPNEGO HTML redirect = (%d, %q), want 302 -> /terminals/0100", rrHTML.Code, rrHTML.Header().Get("Location"))
	}
	reqHTMLEvil := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/spnego?next=//evil.example/x", nil)
	reqHTMLEvil.Header.Set("Authorization", "Negotiate "+base64.StdEncoding.EncodeToString(tok))
	reqHTMLEvil.Header.Set("Accept", "text/html")
	rrHTMLEvil := httptest.NewRecorder()
	h.HandleNegotiate(rrHTMLEvil, reqHTMLEvil)
	if rrHTMLEvil.Code != http.StatusFound || rrHTMLEvil.Header().Get("Location") != "/" {
		t.Fatalf("SPNEGO HTML open-redirect = (%d, %q), want 302 -> /", rrHTMLEvil.Code, rrHTMLEvil.Header().Get("Location"))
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

func buildSyntheticSPNEGOTokenWithMechTypes(t *testing.T, mechTypes []asn1.ObjectIdentifier, mechToken []byte) []byte {
	t.Helper()
	oidSPNEGO, _ := asn1.Marshal(asn1.ObjectIdentifier{1, 3, 6, 1, 5, 5, 2})
	var seqBody []byte
	if len(mechTypes) > 0 {
		mtBytes, err := asn1.Marshal(mechTypes)
		if err != nil {
			t.Fatal(err)
		}
		taggedMT, err := asn1.Marshal(asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        0,
			IsCompound: true,
			Bytes:      mtBytes,
		})
		if err != nil {
			t.Fatal(err)
		}
		seqBody = append(seqBody, taggedMT...)
	}
	if len(mechToken) > 0 {
		mechOctet, err := asn1.Marshal(mechToken)
		if err != nil {
			t.Fatal(err)
		}
		taggedMech, err := asn1.Marshal(asn1.RawValue{
			Class:      asn1.ClassContextSpecific,
			Tag:        2,
			IsCompound: true,
			Bytes:      mechOctet,
		})
		if err != nil {
			t.Fatal(err)
		}
		seqBody = append(seqBody, taggedMech...)
	}
	seq, err := asn1.Marshal(asn1.RawValue{
		Class:      asn1.ClassUniversal,
		Tag:        asn1.TagSequence,
		IsCompound: true,
		Bytes:      seqBody,
	})
	if err != nil {
		t.Fatal(err)
	}
	negInit, err := asn1.Marshal(asn1.RawValue{
		Class:      asn1.ClassContextSpecific,
		Tag:        0,
		IsCompound: true,
		Bytes:      seq,
	})
	if err != nil {
		t.Fatal(err)
	}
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

func decodeNegTokenRespForTest(t *testing.T, raw []byte) (int, asn1.ObjectIdentifier, []byte) {
	t.Helper()
	var outer asn1.RawValue
	rest, err := asn1.Unmarshal(raw, &outer)
	if err != nil || len(rest) != 0 || outer.Class != asn1.ClassContextSpecific || outer.Tag != 1 || !outer.IsCompound {
		t.Fatalf("expected SPNEGO NegTokenResp [1], got class=%d tag=%d err=%v", outer.Class, outer.Tag, err)
	}
	var seq asn1.RawValue
	rest, err = asn1.Unmarshal(outer.Bytes, &seq)
	if err != nil || len(rest) != 0 || seq.Tag != asn1.TagSequence || !seq.IsCompound {
		t.Fatalf("expected SEQUENCE inside NegTokenResp, err=%v", err)
	}
	negState := -1
	var supportedMech asn1.ObjectIdentifier
	var respToken []byte
	cursor := seq.Bytes
	for len(cursor) > 0 {
		var field asn1.RawValue
		cursor, err = asn1.Unmarshal(cursor, &field)
		if err != nil {
			t.Fatalf("unmarshal NegTokenResp field: %v", err)
		}
		switch field.Tag {
		case 0:
			var st asn1.Enumerated
			if _, uerr := asn1.Unmarshal(field.Bytes, &st); uerr != nil {
				t.Fatalf("unmarshal negState: %v", uerr)
			}
			negState = int(st)
		case 1:
			if _, uerr := asn1.Unmarshal(field.Bytes, &supportedMech); uerr != nil {
				t.Fatalf("unmarshal supportedMech: %v", uerr)
			}
		case 2:
			if _, uerr := asn1.Unmarshal(field.Bytes, &respToken); uerr != nil {
				t.Fatalf("unmarshal responseToken: %v", uerr)
			}
		}
	}
	return negState, supportedMech, respToken
}

func TestExtractSPNEGOMechTokenAndNegTokenRespConformity(t *testing.T) {
	t.Parallel()

	_, oidKRB5, oidMSKRB5 := spnegoOIDs()
	oidNTLM := asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 311, 2, 2, 10}

	rawKRB5 := buildSyntheticKRB5GSSToken(t, []byte{0x01, 0x00, 0xAA, 0xBB})
	// 1. Raw RFC 4121 GSS-API KRB5 AP-REQ passes through verbatim (wrapped=false).
	got, chosenOID, wrapped, err := extractSPNEGOToken(rawKRB5)
	if err != nil || wrapped || !chosenOID.Equal(oidKRB5) || !bytes.Equal(got, rawKRB5) {
		t.Fatalf("extractSPNEGOToken(rawKRB5) = (len=%d, oid=%v, wrapped=%v, err=%v)", len(got), chosenOID, wrapped, err)
	}

	// 2. SPNEGO NegTokenInit preserving client preference order (MSKRB5 first vs standard KRB5 first).
	spnegoMSFirst := buildSyntheticSPNEGOTokenWithMechTypes(t, []asn1.ObjectIdentifier{oidMSKRB5, oidKRB5, oidNTLM}, rawKRB5)
	unwrapped, chosenOID, wrapped, err := extractSPNEGOToken(spnegoMSFirst)
	if err != nil || !wrapped || !chosenOID.Equal(oidMSKRB5) || !bytes.Equal(unwrapped, rawKRB5) {
		t.Fatalf("extractSPNEGOToken(MSKRB5-first) = (oid=%v, wrapped=%v, err=%v)", chosenOID, wrapped, err)
	}

	// 3. SPNEGO NegTokenInit offering only NTLM in mechTypes must be rejected fail-closed.
	spnegoNTLMOnly := buildSyntheticSPNEGOTokenWithMechTypes(t, []asn1.ObjectIdentifier{oidNTLM}, rawKRB5)
	if _, err := ExtractSPNEGOMechToken(spnegoNTLMOnly); err == nil {
		t.Fatal("expected NTLM-only SPNEGO mechTypes to be rejected")
	}

	// 4. SPNEGO NegTokenInit missing mechToken must be rejected fail-closed.
	spnegoNoToken := buildSyntheticSPNEGOTokenWithMechTypes(t, []asn1.ObjectIdentifier{oidKRB5}, nil)
	if _, err := ExtractSPNEGOMechToken(spnegoNoToken); err == nil {
		t.Fatal("expected SPNEGO NegTokenInit without mechToken to be rejected")
	}

	// 5. WrapSPNEGONegTokenResp produces RFC 4178 §4.2.2 NegTokenResp (accept-completed).
	wrappedResp, err := WrapSPNEGONegTokenResp([]byte{0x60, 0x05, 0xAA}, oidMSKRB5)
	if err != nil {
		t.Fatalf("WrapSPNEGONegTokenResp: %v", err)
	}
	negState, respOID, respTok := decodeNegTokenRespForTest(t, wrappedResp)
	if negState != 0 || !respOID.Equal(oidMSKRB5) || !bytes.Equal(respTok, []byte{0x60, 0x05, 0xAA}) {
		t.Fatalf("decoded NegTokenResp = (state=%d, oid=%v, tok=%x)", negState, respOID, respTok)
	}

	// Default supportedMech falls back to standard KRB5 OID when nil and omits empty responseToken.
	emptyResp, err := WrapSPNEGONegTokenResp(nil, nil)
	if err != nil {
		t.Fatalf("WrapSPNEGONegTokenResp(nil): %v", err)
	}
	negState, respOID, respTok = decodeNegTokenRespForTest(t, emptyResp)
	if negState != 0 || !respOID.Equal(oidKRB5) || len(respTok) != 0 {
		t.Fatalf("decoded empty NegTokenResp = (state=%d, oid=%v, len=%d)", negState, respOID, len(respTok))
	}
}

func TestKeytabNegotiateVerifierEndToEndSPNEGOAndReplayProtection(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Unix 0600 keytab permission fixture")
	}

	now := time.Now().UTC()
	kt := keytab.New()
	if err := kt.AddEntry("HTTP/seki.corp.example.com", "CORP.EXAMPLE.COM", []byte("synthetic-sekiweb-spnego-key"), now, 1, 18); err != nil {
		t.Fatal(err)
	}
	defer clear(kt.Entries[0].Key.KeyValue)
	rawKT, err := kt.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	defer clear(rawKT)
	ktPath := filepath.Join(t.TempDir(), "http_seki.keytab")
	if writeErr := os.WriteFile(ktPath, rawKT, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	// Verify case-insensitive SPN match ("http/" config vs "HTTP/" service ticket).
	verifier, err := NewKeytabNegotiateVerifier(ktPath, "http/seki.corp.example.com")
	if err != nil {
		t.Fatalf("NewKeytabNegotiateVerifier: %v", err)
	}
	t.Cleanup(func() { _ = verifier.Close() })

	sessions := NewSessionStore(SessionStoreOptions{CookieName: "seki_session"})
	authorizer := &stubGroupAuthorizer{role: RoleAdmin, name: "Alice Example", email: "alice@corp.example.com"}
	handler, err := NewSPNEGOHandler(verifier, authorizer, sessions)
	if err != nil {
		t.Fatalf("NewSPNEGOHandler: %v", err)
	}

	newAPReq := func(user, serviceHost string) ([]byte, *adgss.Initiator) {
		t.Helper()
		ticket, sessionKey, terr := messages.NewTicket(
			types.PrincipalName{NameType: 1, NameString: []string{user}},
			"CORP.EXAMPLE.COM",
			types.PrincipalName{NameType: 2, NameString: []string{"HTTP", serviceHost}},
			"CORP.EXAMPLE.COM",
			types.NewKrbFlags(),
			kt,
			18,
			1,
			now.Add(-time.Minute),
			now.Add(-time.Minute),
			now.Add(time.Hour),
			now.Add(2*time.Hour),
		)
		if terr != nil {
			t.Fatalf("NewTicket: %v", terr)
		}
		krbCli, cerr := krbclient.NewWithKeytab(user, "CORP.EXAMPLE.COM", keytab.New(), krbconfig.New())
		if cerr != nil {
			t.Fatalf("NewWithKeytab: %v", cerr)
		}
		t.Cleanup(krbCli.Destroy)
		init := adgss.NewInitiator(krbCli, ticket, sessionKey, nil)
		t.Cleanup(func() { _ = init.DeleteSecContext() })
		tok, _, ierr := init.InitSecContext("HTTP/"+serviceHost, nil)
		if ierr != nil {
			t.Fatalf("InitSecContext: %v", ierr)
		}
		return tok, init
	}

	_, oidKRB5, oidMSKRB5 := spnegoOIDs()

	// 1. Real RFC 4178 SPNEGO NegTokenInit (with MSKRB5 preference) -> 302 + cookie + valid NegTokenResp mutual-auth AP-REP.
	apReq1, init1 := newAPReq("alice", "seki.corp.example.com")
	spnegoTok1 := buildSyntheticSPNEGOTokenWithMechTypes(t, []asn1.ObjectIdentifier{oidMSKRB5, oidKRB5}, apReq1)
	req1 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/spnego", nil)
	req1.Header.Set("Authorization", "Negotiate "+base64.StdEncoding.EncodeToString(spnegoTok1))
	rr1 := httptest.NewRecorder()
	handler.HandleNegotiate(rr1, req1)
	if rr1.Code != http.StatusFound || rr1.Header().Get("Location") != "/" {
		t.Fatalf("SPNEGO login = (%d, loc=%q, body=%q), want 302 /", rr1.Code, rr1.Header().Get("Location"), rr1.Body.String())
	}
	if len(rr1.Result().Cookies()) == 0 {
		t.Fatal("expected session cookie after real SPNEGO authentication")
	}
	wwwAuth1 := rr1.Header().Get("WWW-Authenticate")
	b64Resp, ok := strings.CutPrefix(wwwAuth1, "Negotiate ")
	if !ok || b64Resp == "" {
		t.Fatalf("expected Negotiate mutual-auth reply header, got %q", wwwAuth1)
	}
	rawResp1, err := base64.StdEncoding.DecodeString(b64Resp)
	if err != nil {
		t.Fatalf("decode WWW-Authenticate reply: %v", err)
	}
	negState, respOID, innerAPRep := decodeNegTokenRespForTest(t, rawResp1)
	if negState != 0 || !respOID.Equal(oidMSKRB5) || len(innerAPRep) == 0 {
		t.Fatalf("unexpected NegTokenResp = (state=%d, oid=%v, apRepLen=%d)", negState, respOID, len(innerAPRep))
	}
	if cont, more, merr := init1.InitSecContext("HTTP/seki.corp.example.com", innerAPRep); merr != nil || more || len(cont) != 0 {
		t.Fatalf("client mutual-auth AP-REP verification failed: len=%d more=%v err=%v", len(cont), more, merr)
	}

	// 2. Replaying the exact same SPNEGO Authorization token across requests MUST fail with 401 (RFC 4120 §3.2.3).
	reqReplay := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/spnego", nil)
	reqReplay.Header.Set("Authorization", "Negotiate "+base64.StdEncoding.EncodeToString(spnegoTok1))
	rrReplay := httptest.NewRecorder()
	handler.HandleNegotiate(rrReplay, reqReplay)
	if rrReplay.Code != http.StatusUnauthorized {
		t.Fatalf("replayed SPNEGO request status = %d, want 401", rrReplay.Code)
	}

	// 3. Raw RFC 4121 KRB5 AP-REQ (non-SPNEGO) returns raw mutual-auth AP-REP directly and authenticates cleanly.
	apReq2, init2 := newAPReq("bob", "seki.corp.example.com")
	req2 := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/spnego", nil)
	req2.Header.Set("Authorization", "Negotiate "+base64.StdEncoding.EncodeToString(apReq2))
	req2.Header.Set("Accept", "application/json")
	rr2 := httptest.NewRecorder()
	handler.HandleNegotiate(rr2, req2)
	if rr2.Code != http.StatusOK || !strings.Contains(rr2.Body.String(), `"username":"bob@CORP.EXAMPLE.COM"`) || !strings.Contains(rr2.Body.String(), `"role":"admin"`) {
		t.Fatalf("raw KRB5 login = (%d, body=%q)", rr2.Code, rr2.Body.String())
	}
	b64RawRep, ok := strings.CutPrefix(rr2.Header().Get("WWW-Authenticate"), "Negotiate ")
	if !ok {
		t.Fatalf("missing raw AP-REP header: %q", rr2.Header().Get("WWW-Authenticate"))
	}
	rawAPRep, err := base64.StdEncoding.DecodeString(b64RawRep)
	if err != nil {
		t.Fatalf("decode raw AP-REP: %v", err)
	}
	if cont, more, merr := init2.InitSecContext("HTTP/seki.corp.example.com", rawAPRep); merr != nil || more || len(cont) != 0 {
		t.Fatalf("raw KRB5 mutual-auth AP-REP verification failed: len=%d more=%v err=%v", len(cont), more, merr)
	}

	// 4. Ticket for a different SPN must be rejected with 401.
	wrongKT := keytab.New()
	if err := wrongKT.AddEntry("HTTP/other.corp.example.com", "CORP.EXAMPLE.COM", []byte("other-secret"), now, 1, 18); err != nil {
		t.Fatal(err)
	}
	wrongTicket, wrongKey, err := messages.NewTicket(
		types.PrincipalName{NameType: 1, NameString: []string{"carol"}},
		"CORP.EXAMPLE.COM",
		types.PrincipalName{NameType: 2, NameString: []string{"HTTP", "other.corp.example.com"}},
		"CORP.EXAMPLE.COM",
		types.NewKrbFlags(),
		wrongKT,
		18,
		1,
		now.Add(-time.Minute),
		now.Add(-time.Minute),
		now.Add(time.Hour),
		now.Add(2*time.Hour),
	)
	if err != nil {
		t.Fatal(err)
	}
	carolCli, err := krbclient.NewWithKeytab("carol", "CORP.EXAMPLE.COM", keytab.New(), krbconfig.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(carolCli.Destroy)
	initWrong := adgss.NewInitiator(carolCli, wrongTicket, wrongKey, nil)
	t.Cleanup(func() { _ = initWrong.DeleteSecContext() })
	wrongTok, _, err := initWrong.InitSecContext("HTTP/other.corp.example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqWrong := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/auth/spnego", nil)
	reqWrong.Header.Set("Authorization", "Negotiate "+base64.StdEncoding.EncodeToString(wrongTok))
	rrWrong := httptest.NewRecorder()
	handler.HandleNegotiate(rrWrong, reqWrong)
	if rrWrong.Code != http.StatusUnauthorized {
		t.Fatalf("wrong-SPN request status = %d, want 401", rrWrong.Code)
	}

	// 5. After Close(), VerifyNegotiate fails closed cleanly.
	if err := verifier.Close(); err != nil {
		t.Fatalf("verifier.Close: %v", err)
	}
	apReq3, _ := newAPReq("dave", "seki.corp.example.com")
	if _, err := verifier.VerifyNegotiate(t.Context(), apReq3); err == nil {
		t.Fatal("expected closed verifier to reject VerifyNegotiate")
	}

	// 6. NewADGroupAuthorizer fails closed when no admin or viewer groups are configured.
	if _, err := NewADGroupAuthorizer(ADGroupAuthorizerOptions{Domain: "corp.example.com"}); err == nil {
		t.Fatal("expected NewADGroupAuthorizer with zero groups to fail closed")
	}

	// 7. ADGroupAuthorizer evictCacheEntryLocked prunes expired entries first and evicts earliest-expiring entry without clearing cache.
	authz := &ADGroupAuthorizer{cache: make(map[string]cachedADAuth, adGroupAuthMaxEntries)}
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	for i := range adGroupAuthMaxEntries {
		k := "user-" + string(rune('a'+(i%26))) + "-" + time.Duration(i).String()
		authz.cache[k] = cachedADAuth{
			role:      RoleViewer,
			expiresAt: base.Add(time.Duration(i+1) * time.Second),
		}
	}
	authz.evictCacheEntryLocked(base)
	if len(authz.cache) != adGroupAuthMaxEntries-1 {
		t.Fatalf("cache size after earliest-expiry eviction = %d, want %d", len(authz.cache), adGroupAuthMaxEntries-1)
	}
	// When an entry is already expired, pruning removes only expired entries and keeps valid ones intact.
	authz.cache["expired-entry"] = cachedADAuth{role: RoleViewer, expiresAt: base.Add(-time.Second)}
	authz.evictCacheEntryLocked(base)
	if _, exists := authz.cache["expired-entry"]; exists {
		t.Fatal("expected expired-entry to be pruned")
	}
	if len(authz.cache) != adGroupAuthMaxEntries-1 {
		t.Fatalf("cache size after pruning expired entry = %d, want %d", len(authz.cache), adGroupAuthMaxEntries-1)
	}
}
