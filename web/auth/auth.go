// Package auth implements admin authentication, RBAC role resolution, and
// bounded server-side session management for sekiweb (Microsoft Entra ID OIDC
// with PKCE and Active Directory Kerberos HTTP Negotiate / SPNEGO via adkit).
package auth

import (
	"context"
	"strings"
	"time"
)

// authError is a constant sentinel error type compatible with gochecknoglobals.
type authError string

func (e authError) Error() string { return string(e) }

const (
	// ErrUnauthenticated indicates the request carries no valid admin session.
	ErrUnauthenticated authError = "authentication required"
	// ErrForbidden indicates the authenticated user lacks the required role.
	ErrForbidden authError = "insufficient permissions"
	// ErrInvalidToken indicates a malformed, expired, or unverified auth token.
	ErrInvalidToken authError = "invalid authentication token"
	// ErrSessionExpired indicates a previously valid session has expired.
	ErrSessionExpired authError = "session expired"
)

// Role identifies the authorization level granted to a sekiweb user.
type Role uint8

const (
	// RoleNone grants no access to sekiweb.
	RoleNone Role = iota
	// RoleViewer grants read-only inspection and non-destructive terminal probes.
	RoleViewer
	// RoleAdmin grants full administrative control including mutations, resets, and syncs.
	RoleAdmin
)

// String returns the canonical lowercase role name.
func (r Role) String() string {
	switch r {
	case RoleNone:
		return "none"
	case RoleViewer:
		return "viewer"
	case RoleAdmin:
		return "admin"
	default:
		return "unknown"
	}
}

// Satisfies reports whether r meets or exceeds required.
func (r Role) Satisfies(required Role) bool {
	if required == RoleNone {
		return true
	}
	return r >= required
}

// Identity holds the verified administrator identity bound to a server-side session.
type Identity struct {
	Subject     string    `json:"subject"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name,omitempty"`
	Email       string    `json:"email,omitempty"`
	Role        Role      `json:"-"`
	RoleName    string    `json:"role"`
	Provider    string    `json:"provider"`
	IssuedAt    time.Time `json:"issued_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// ActorLabel returns a concise, sanitized single-line actor label suitable for
// audit trail attribution (e.g. "alice@corp.example.com (oidc)").
func (id Identity) ActorLabel() string {
	user := strings.TrimSpace(id.Username)
	if user == "" {
		user = strings.TrimSpace(id.Subject)
	}
	if user == "" {
		user = "unknown"
	}
	prov := strings.TrimSpace(id.Provider)
	raw := user
	if prov != "" {
		raw = user + " (" + prov + ")"
	}
	clean := strings.NewReplacer("\r", " ", "\n", " ", "\x00", "").Replace(raw)
	const maxActorLen = 128
	if len(clean) > maxActorLen {
		clean = clean[:maxActorLen]
	}
	return clean
}

type identityCtxKey struct{}

// WithIdentity attaches id to ctx for downstream HTTP handlers.
func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, identityCtxKey{}, id)
}

// IdentityFromContext extracts the authenticated [Identity] stored by auth middleware.
func IdentityFromContext(ctx context.Context) (Identity, bool) {
	if ctx == nil {
		return Identity{}, false
	}
	id, ok := ctx.Value(identityCtxKey{}).(Identity)
	return id, ok
}

// ResolveRole maps user claims (Entra App Roles or AD group DNs) against
// adminSet and viewerSet using case-insensitive trimmed matching.
// [RoleAdmin] takes precedence over [RoleViewer].
func ResolveRole(claims, adminSet, viewerSet []string) Role {
	role := RoleNone
	for _, raw := range claims {
		c := strings.TrimSpace(raw)
		if c == "" {
			continue
		}
		if containsFold(adminSet, c) {
			return RoleAdmin
		}
		if containsFold(viewerSet, c) {
			role = RoleViewer
		}
	}
	return role
}

func containsFold(list []string, target string) bool {
	for _, item := range list {
		if t := strings.TrimSpace(item); t != "" && strings.EqualFold(t, target) {
			return true
		}
	}
	return false
}
