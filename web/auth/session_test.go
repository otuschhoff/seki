package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRoleResolutionAndActorLabel(t *testing.T) {
	t.Parallel()

	admins := []string{"Seki.Admin"}
	operators := []string{"Seki.Operator"}
	viewers := []string{"Seki.Viewer"}

	if got := ResolveRole([]string{"Seki.Viewer", "Seki.Operator", "seki.admin"}, admins, operators, viewers); got != RoleAdmin {
		t.Fatalf("expected RoleAdmin precedence, got %v", got)
	}
	if got := ResolveRole([]string{"Seki.Viewer", "seki.operator"}, admins, operators, viewers); got != RoleOperator {
		t.Fatalf("expected RoleOperator precedence over RoleViewer, got %v", got)
	}
	if got := ResolveRole([]string{"Seki.Viewer"}, admins, operators, viewers); got != RoleViewer {
		t.Fatalf("expected RoleViewer, got %v", got)
	}
	if got := ResolveRole([]string{"Other.Role"}, admins, operators, viewers); got != RoleNone {
		t.Fatalf("expected RoleNone, got %v", got)
	}
	if RoleOperator.String() != "operator" {
		t.Fatalf("RoleOperator.String() = %q, want operator", RoleOperator.String())
	}
	if !RoleAdmin.Satisfies(RoleOperator) ||
		!RoleOperator.Satisfies(RoleOperator) ||
		!RoleOperator.Satisfies(RoleViewer) ||
		RoleOperator.Satisfies(RoleAdmin) ||
		RoleViewer.Satisfies(RoleOperator) ||
		RoleViewer.Satisfies(RoleAdmin) ||
		!RoleNone.Satisfies(RoleNone) {
		t.Fatal("Role.Satisfies logic mismatch")
	}

	id := Identity{Username: "alice\r\n@corp.example.com\x00", Provider: "oidc"}
	label := id.ActorLabel()
	if strings.ContainsAny(label, "\r\n\x00") || !strings.Contains(label, "(oidc)") {
		t.Fatalf("unexpected sanitized ActorLabel: %q", label)
	}
}

func TestSanitizeReturnTo(t *testing.T) {
	t.Parallel()

	cases := []struct {
		in   string
		want string
	}{
		{"", "/"},
		{"/", "/"},
		{"/terminals", "/terminals"},
		{"/terminals/0100", "/terminals/0100"},
		{"/doors?terminal=Langen-AC-0100&group=2", "/doors?terminal=Langen-AC-0100&group=2"},
		{"https://evil.example/terminals", "/"},
		{"//evil.example/terminals", "/"},
		{"/\\evil.example/terminals", "/"},
		{"/terminals\r\nSet-Cookie: a=b", "/"},
		{"/terminals\x00bad", "/"},
		{"/auth", "/"},
		{"/auth/login", "/"},
		{"/AUTH/oidc/callback?code=1", "/"},
		{"/" + strings.Repeat("a", maxReturnToBytes+10), "/"},
	}
	for _, tc := range cases {
		if got := sanitizeReturnTo(tc.in); got != tc.want {
			t.Errorf("sanitizeReturnTo(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSessionStoreLifecycleExpiryAndLRUEviction(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	store := NewSessionStore(SessionStoreOptions{
		IdleTimeout:  10 * time.Minute,
		MaxLifetime:  30 * time.Minute,
		MaxSessions:  2,
		CookieName:   "__Host-seki_session",
		SecureCookie: true,
		Now:          clock,
	})

	tok1, err := store.Create(Identity{Subject: "u1", Username: "alice", Role: RoleAdmin, Provider: "oidc"})
	if err != nil {
		t.Fatalf("Create u1: %v", err)
	}
	tok2, err := store.Create(Identity{Subject: "u2", Username: "bob", Role: RoleViewer, Provider: "spnego"})
	if err != nil {
		t.Fatalf("Create u2: %v", err)
	}

	// Touch tok1 so tok2 becomes the LRU candidate.
	advance(5 * time.Minute)
	if id, ok := store.Get(tok1); !ok || id.Username != "alice" || id.RoleName != "admin" {
		t.Fatalf("Get(tok1) = (%+v, %v)", id, ok)
	}

	// Creating tok3 evicts LRU tok2 (not tok1).
	tok3, err := store.Create(Identity{Subject: "u3", Username: "carol", Role: RoleViewer, Provider: "oidc"})
	if err != nil {
		t.Fatalf("Create u3: %v", err)
	}
	if store.Count() != 2 {
		t.Fatalf("Count = %d, want 2", store.Count())
	}
	if _, ok := store.Get(tok2); ok {
		t.Fatal("expected LRU tok2 to be evicted")
	}
	if _, ok := store.Get(tok1); !ok {
		t.Fatal("expected recently touched tok1 to remain")
	}

	// Advance 11m without touching tok3 -> tok3 expires on idle timeout.
	advance(11 * time.Minute)
	if _, ok := store.Get(tok3); ok {
		t.Fatal("expected tok3 to expire after IdleTimeout")
	}

	// Advance past absolute MaxLifetime (30m from creation) -> tok1 expires even if touched.
	advance(20 * time.Minute)
	if _, ok := store.Get(tok1); ok {
		t.Fatal("expected tok1 to expire after MaxLifetime")
	}

	// Cookie serialization flags and Delete.
	tok4, err := store.Create(Identity{Subject: "u4", Username: "dave", Role: RoleAdmin, Provider: "oidc"})
	if err != nil {
		t.Fatalf("Create u4: %v", err)
	}
	rr := httptest.NewRecorder()
	store.SetCookie(rr, tok4)
	cookies := rr.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "__Host-seki_session" || !cookies[0].HttpOnly || !cookies[0].Secure || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected session cookie attributes: %+v", cookies)
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.AddCookie(cookies[0])
	if got, ok := store.ReadCookie(req); !ok || got != tok4 {
		t.Fatalf("ReadCookie = (%q, %v), want %q", got, ok, tok4)
	}
	store.Delete(tok4)
	if _, ok := store.Get(tok4); ok {
		t.Fatal("expected deleted session to be gone")
	}
}

func TestSessionStoreConcurrentAccess(t *testing.T) {
	t.Parallel()
	store := NewSessionStore(SessionStoreOptions{MaxSessions: 16})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				tok, err := store.Create(Identity{Subject: "u", Username: "user", Role: RoleViewer, Provider: "oidc"})
				if err != nil {
					t.Errorf("Create: %v", err)
					return
				}
				_, _ = store.Get(tok)
				store.Delete(tok)
			}
		})
	}
	wg.Wait()
}
