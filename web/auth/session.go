package auth

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	sessionTokenBytes  = 32
	defaultIdleTimeout = 30 * time.Minute
	defaultMaxLifetime = 8 * time.Hour
	defaultMaxSessions = 512
	defaultCookieName  = "__Host-seki_session"
)

// SessionStoreOptions configures [NewSessionStore].
type SessionStoreOptions struct {
	IdleTimeout  time.Duration
	MaxLifetime  time.Duration
	MaxSessions  int
	CookieName   string
	SecureCookie bool
	Now          func() time.Time
}

type sessionEntry struct {
	identity Identity
	lastSeen time.Time
	absExp   time.Time
	touchSeq uint64
}

// SessionStore manages bounded, opaque, server-side admin sessions with
// sliding idle expiry, absolute max lifetime, and deterministic LRU eviction.
type SessionStore struct {
	idleTimeout time.Duration
	maxLifetime time.Duration
	maxSessions int
	cookieName  string
	secure      bool
	now         func() time.Time

	mu       sync.Mutex
	touchSeq uint64
	sessions map[string]*sessionEntry
}

// NewSessionStore constructs a [SessionStore] with safe defaults for zero values.
func NewSessionStore(opts SessionStoreOptions) *SessionStore {
	idle := opts.IdleTimeout
	if idle <= 0 {
		idle = defaultIdleTimeout
	}
	maxLife := opts.MaxLifetime
	if maxLife <= 0 {
		maxLife = defaultMaxLifetime
	}
	if idle > maxLife {
		idle = maxLife
	}
	maxSess := opts.MaxSessions
	if maxSess <= 0 {
		maxSess = defaultMaxSessions
	}
	cookie := strings.TrimSpace(opts.CookieName)
	if cookie == "" {
		cookie = defaultCookieName
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &SessionStore{
		idleTimeout: idle,
		maxLifetime: maxLife,
		maxSessions: maxSess,
		cookieName:  cookie,
		secure:      opts.SecureCookie,
		now:         nowFn,
		sessions:    make(map[string]*sessionEntry),
	}
}

// Create mints a cryptographically random opaque session token for id and
// stores it in s, evicting expired sessions first and the least-recently-used
// session if capacity is still full.
func (s *SessionStore) Create(id Identity) (string, error) {
	token, err := randomBase64URL()
	if err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	now := s.now().UTC()
	absExp := now.Add(s.maxLifetime)
	if !id.ExpiresAt.IsZero() && id.ExpiresAt.Before(absExp) {
		absExp = id.ExpiresAt.UTC()
	}
	id.IssuedAt = now
	id.ExpiresAt = absExp
	id.RoleName = id.Role.String()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeExpiredLocked(now)
	if len(s.sessions) >= s.maxSessions {
		s.evictOldestLocked()
	}
	s.touchSeq++
	s.sessions[token] = &sessionEntry{
		identity: id,
		lastSeen: now,
		absExp:   absExp,
		touchSeq: s.touchSeq,
	}
	return token, nil
}

// Get validates token against idle and absolute expiry, refreshes its sliding
// idle timestamp, and returns the bound [Identity].
func (s *SessionStore) Get(token string) (Identity, bool) {
	if strings.TrimSpace(token) == "" {
		return Identity{}, false
	}
	now := s.now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.sessions[token]
	if !ok {
		return Identity{}, false
	}
	if !now.Before(entry.absExp) || !now.Before(entry.lastSeen.Add(s.idleTimeout)) {
		delete(s.sessions, token)
		return Identity{}, false
	}
	entry.lastSeen = now
	s.touchSeq++
	entry.touchSeq = s.touchSeq
	return entry.identity, true
}

// Delete removes token from s. Calling Delete on an unknown token is a no-op.
func (s *SessionStore) Delete(token string) {
	if token == "" {
		return
	}
	s.mu.Lock()
	delete(s.sessions, token)
	s.mu.Unlock()
}

// Count returns the current number of stored sessions (for diagnostics/tests).
func (s *SessionStore) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// CookieName returns the configured HTTP session cookie name.
func (s *SessionStore) CookieName() string {
	return s.cookieName
}

// SetCookie writes the session cookie with HttpOnly, SameSite=Lax, and
// conditional Secure flags.
func (s *SessionStore) SetCookie(w http.ResponseWriter, token string) {
	//nolint:gosec // G124: Secure is controlled by cfg.TLS.AllowInsecureHTTP (true by default under TLS)
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(s.maxLifetime.Seconds()),
	})
}

// ClearCookie expires the session cookie in the client browser.
func (s *SessionStore) ClearCookie(w http.ResponseWriter) {
	//nolint:gosec // G124: Secure mirrors session cookie configuration for browser deletion
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
	})
}

// ReadCookie extracts the raw session token from r's session cookie.
func (s *SessionStore) ReadCookie(r *http.Request) (string, bool) {
	c, err := r.Cookie(s.cookieName)
	if err != nil || strings.TrimSpace(c.Value) == "" {
		return "", false
	}
	return c.Value, true
}

func (s *SessionStore) purgeExpiredLocked(now time.Time) {
	for k, e := range s.sessions {
		if !now.Before(e.absExp) || !now.Before(e.lastSeen.Add(s.idleTimeout)) {
			delete(s.sessions, k)
		}
	}
}

func (s *SessionStore) evictOldestLocked() {
	var (
		oldestKey string
		oldestSeq uint64
		found     bool
	)
	for k, e := range s.sessions {
		if !found || e.touchSeq < oldestSeq {
			oldestKey = k
			oldestSeq = e.touchSeq
			found = true
		}
	}
	if found {
		delete(s.sessions, oldestKey)
	}
}

func randomBase64URL() (string, error) {
	b := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("crypto/rand read: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
