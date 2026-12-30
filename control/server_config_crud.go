package control

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/otuschhoff/seki/config"
)

const (
	// HeaderActor carries the authenticated administrator identity across local IPC
	// from sekiweb (or sekictl) to sekid for audit trail attribution.
	HeaderActor = "X-Seki-Actor"

	maxActorHeaderLen    = 128
	errConfigCRUDMissing = "config CRUD is not configured"
)

// controlError is a constant sentinel error type compatible with gochecknoglobals.
type controlError string

func (e controlError) Error() string { return string(e) }

const (
	// ErrConfigNotFound indicates the target config object does not exist.
	ErrConfigNotFound controlError = "config object not found"
	// ErrConfigConflict indicates a duplicate or conflicting config object identifier.
	ErrConfigConflict controlError = "config object conflict"
)

// APIError represents an HTTP error response returned by sekid's control server.
type APIError struct {
	StatusCode int
	Message    string
}

// Error implements error with the canonical "sekid (<status>): <msg>" format.
func (e *APIError) Error() string {
	return fmt.Sprintf("sekid (%d): %s", e.StatusCode, e.Message)
}

type actorCtxKey struct{}

// WithActor attaches a sanitized administrator actor label to ctx so
// [*Client] sends [HeaderActor] on outgoing IPC requests.
func WithActor(ctx context.Context, actor string) context.Context {
	clean := SanitizeActor(actor)
	if clean == "" {
		return ctx
	}
	return context.WithValue(ctx, actorCtxKey{}, clean)
}

// ActorFromContext extracts the sanitized actor label attached via [WithActor].
func ActorFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(actorCtxKey{}).(string)
	return SanitizeActor(v)
}

// SanitizeActor normalizes an admin actor header to a bounded single-line
// printable ASCII string safe for audit logging.
func SanitizeActor(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(trimmed), maxActorHeaderLen))
	for i := range len(trimmed) {
		ch := trimmed[i]
		if ch >= 0x20 && ch <= 0x7E {
			b.WriteByte(ch)
			if b.Len() >= maxActorHeaderLen {
				break
			}
		} else if ch == '\r' || ch == '\n' || ch == '\t' {
			b.WriteByte(' ')
			if b.Len() >= maxActorHeaderLen {
				break
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// ConfigMutator atomically loads the daemon's config file, applies mutate,
// validates and persists the updated config, hot-reloads the daemon, and
// records the actor-attributed admin action in the audit trail.
type ConfigMutator func(ctx context.Context, actor, action, target string, mutate func(*config.Config) error) (ReloadResponse, error)

// SetConfigMutator registers the atomic config persistence and hot-reload
// callback used by /v1/config/* CRUD endpoints.
func (s *Server) SetConfigMutator(fn ConfigMutator) {
	s.mu.Lock()
	s.configMutator = fn
	s.mu.Unlock()
}

func (s *Server) auditAdminAction(r *http.Request, action, target, details string, actionErr error) {
	actor := SanitizeActor(r.Header.Get(HeaderActor))
	if actor == "" {
		return
	}
	if tr := s.getAuditTrail(); tr != nil {
		tr.RecordAdminAction(actor, action, target, details, actionErr)
	}
}

func (s *Server) applyConfigMutation(
	w http.ResponseWriter,
	r *http.Request,
	action, target string,
	mutate func(*config.Config) error,
) {
	s.mu.Lock()
	mut := s.configMutator
	s.mu.Unlock()
	if mut == nil {
		writeErrorJSON(w, http.StatusNotImplemented, errConfigCRUDMissing)
		return
	}
	actor := SanitizeActor(r.Header.Get(HeaderActor))
	resp, err := mut(r.Context(), actor, action, target, mutate)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, ErrConfigNotFound):
			status = http.StatusNotFound
		case errors.Is(err, ErrConfigConflict):
			status = http.StatusConflict
		}
		writeErrorJSON(w, status, err.Error())
		return
	}
	s.invalidateDBReadCache()
	writeJSON(w, http.StatusOK, resp)
}

// --- Terminal CRUD (/v1/config/terminals) ---

func findTerminalConfigIndex(terminals []config.TerminalConfig, query string) int {
	want := strings.TrimSpace(query)
	for i, tc := range terminals {
		if strings.EqualFold(tc.TerminalID(), want) ||
			tc.TerminalAddress() == want ||
			strings.EqualFold(tc.Name, want) ||
			strings.EqualFold(tc.IP, want) {
			return i
		}
	}
	return -1
}

func handleUpdateConfigItem[T any](
	s *Server,
	w http.ResponseWriter,
	r *http.Request,
	action, kind string,
	sliceOf func(*config.Config) *[]T,
	findIdx func([]T, string) int,
	checkConflict func([]T, int, T) error,
) {
	id := strings.TrimSpace(r.PathValue("id"))
	var item T
	if status, err := decodeStrictJSONBody(w, r, &item); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	s.applyConfigMutation(w, r, action, id, func(cfg *config.Config) error {
		items := sliceOf(cfg)
		idx := findIdx(*items, id)
		if idx < 0 {
			return fmt.Errorf("%w: %s %q", ErrConfigNotFound, kind, id)
		}
		if checkConflict != nil {
			if err := checkConflict(*items, idx, item); err != nil {
				return err
			}
		}
		(*items)[idx] = item
		return nil
	})
}

// sameCanonicalIP compares two IP strings by unmapped [netip.Addr] so forms like
// "192.0.2.10", " 192.0.2.10 ", and "::ffff:192.0.2.10" consistently match
// Config.Validate()'s canonical IP uniqueness check.
func sameCanonicalIP(a, b string) bool {
	pa, errA := netip.ParseAddr(strings.TrimSpace(a))
	pb, errB := netip.ParseAddr(strings.TrimSpace(b))
	if errA == nil && errB == nil {
		return pa.Unmap() == pb.Unmap()
	}
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func (s *Server) handleCreateTerminalConfig(w http.ResponseWriter, r *http.Request) {
	var tc config.TerminalConfig
	if status, err := decodeStrictJSONBody(w, r, &tc); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	s.applyConfigMutation(w, r, "config_terminal_create", tc.TerminalID(), func(cfg *config.Config) error {
		for _, existing := range cfg.Terminals {
			if existing.TerminalID() == tc.TerminalID() || sameCanonicalIP(existing.IP, tc.IP) {
				return fmt.Errorf("%w: terminal %s (%s) already exists", ErrConfigConflict, tc.TerminalID(), tc.IP)
			}
		}
		cfg.Terminals = append(cfg.Terminals, tc)
		return nil
	})
}

func (s *Server) handleUpdateTerminalConfig(w http.ResponseWriter, r *http.Request) {
	handleUpdateConfigItem(s, w, r, "config_terminal_update", "terminal",
		func(cfg *config.Config) *[]config.TerminalConfig { return &cfg.Terminals },
		findTerminalConfigIndex,
		func(items []config.TerminalConfig, idx int, tc config.TerminalConfig) error {
			for i, existing := range items {
				if i == idx {
					continue
				}
				if existing.TerminalID() == tc.TerminalID() || sameCanonicalIP(existing.IP, tc.IP) {
					return fmt.Errorf("%w: terminal %s (%s) conflicts with existing terminal", ErrConfigConflict, tc.TerminalID(), tc.IP)
				}
			}
			return nil
		},
	)
}

func (s *Server) handleDeleteTerminalConfig(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	s.applyConfigMutation(w, r, "config_terminal_delete", id, func(cfg *config.Config) error {
		idx := findTerminalConfigIndex(cfg.Terminals, id)
		if idx < 0 {
			return fmt.Errorf("%w: terminal %q", ErrConfigNotFound, id)
		}
		cfg.Terminals = append(cfg.Terminals[:idx], cfg.Terminals[idx+1:]...)
		return nil
	})
}

// --- Door CRUD (/v1/config/doors) ---

func findDoorConfigIndex(doors []config.DoorConfig, query string) int {
	want := strings.TrimSpace(query)
	for i, d := range doors {
		if strings.EqualFold(d.DoorID(), want) || d.TerminalAddress() == want {
			return i
		}
	}
	return -1
}

func (s *Server) handleCreateDoorConfig(w http.ResponseWriter, r *http.Request) {
	var dc config.DoorConfig
	if status, err := decodeStrictJSONBody(w, r, &dc); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	s.applyConfigMutation(w, r, "config_door_create", dc.DoorID(), func(cfg *config.Config) error {
		if findDoorConfigIndex(cfg.Doors, dc.DoorID()) >= 0 {
			return fmt.Errorf("%w: door %s (%s) already exists", ErrConfigConflict, dc.DoorID(), dc.TerminalAddress())
		}
		cfg.Doors = append(cfg.Doors, dc)
		return nil
	})
}

func (s *Server) handleUpdateDoorConfig(w http.ResponseWriter, r *http.Request) {
	handleUpdateConfigItem(s, w, r, "config_door_update", "door",
		func(cfg *config.Config) *[]config.DoorConfig { return &cfg.Doors },
		findDoorConfigIndex,
		func(items []config.DoorConfig, idx int, dc config.DoorConfig) error {
			for i, existing := range items {
				if i != idx && existing.DoorID() == dc.DoorID() {
					return fmt.Errorf("%w: door %s (%s) conflicts with existing door", ErrConfigConflict, dc.DoorID(), dc.TerminalAddress())
				}
			}
			return nil
		},
	)
}

func (s *Server) handleDeleteDoorConfig(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	s.applyConfigMutation(w, r, "config_door_delete", id, func(cfg *config.Config) error {
		idx := findDoorConfigIndex(cfg.Doors, id)
		if idx < 0 {
			return fmt.Errorf("%w: door %q", ErrConfigNotFound, id)
		}
		cfg.Doors = append(cfg.Doors[:idx], cfg.Doors[idx+1:]...)
		return nil
	})
}

// --- Access Group CRUD (/v1/config/groups) ---

func findAccessGroupIndex(groups []config.AccessGroupConfig, id int) int {
	for i, g := range groups {
		if g.ID == id {
			return i
		}
	}
	return -1
}

func (s *Server) handleCreateGroupConfig(w http.ResponseWriter, r *http.Request) {
	var gc config.AccessGroupConfig
	if status, err := decodeStrictJSONBody(w, r, &gc); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	s.applyConfigMutation(w, r, "config_group_create", strconv.Itoa(gc.ID), func(cfg *config.Config) error {
		if findAccessGroupIndex(cfg.AccessGroups, gc.ID) >= 0 {
			return fmt.Errorf("%w: access group %d already exists", ErrConfigConflict, gc.ID)
		}
		cfg.AccessGroups = append(cfg.AccessGroups, gc)
		return nil
	})
}

func (s *Server) handleUpdateGroupConfig(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimSpace(r.PathValue("id"))
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("invalid access group id %q", idStr))
		return
	}
	var gc config.AccessGroupConfig
	if status, derr := decodeStrictJSONBody(w, r, &gc); derr != nil {
		writeErrorJSON(w, status, derr.Error())
		return
	}
	s.applyConfigMutation(w, r, "config_group_update", idStr, func(cfg *config.Config) error {
		idx := findAccessGroupIndex(cfg.AccessGroups, id)
		if idx < 0 {
			return fmt.Errorf("%w: access group %d", ErrConfigNotFound, id)
		}
		if gc.ID == 0 {
			gc.ID = id
		}
		if other := findAccessGroupIndex(cfg.AccessGroups, gc.ID); other >= 0 && other != idx {
			return fmt.Errorf("%w: access group %d already exists", ErrConfigConflict, gc.ID)
		}
		cfg.AccessGroups[idx] = gc
		return nil
	})
}

func (s *Server) handleDeleteGroupConfig(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimSpace(r.PathValue("id"))
	id, err := strconv.Atoi(idStr)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("invalid access group id %q", idStr))
		return
	}
	s.applyConfigMutation(w, r, "config_group_delete", idStr, func(cfg *config.Config) error {
		idx := findAccessGroupIndex(cfg.AccessGroups, id)
		if idx < 0 {
			return fmt.Errorf("%w: access group %d", ErrConfigNotFound, id)
		}
		cfg.AccessGroups = append(cfg.AccessGroups[:idx], cfg.AccessGroups[idx+1:]...)
		return nil
	})
}

// --- Access Rule CRUD (/v1/config/rules) ---

func findAccessRuleIndex(rules []config.AccessRuleConfig, id string) int {
	want := strings.TrimSpace(id)
	for i, rule := range rules {
		if strings.EqualFold(rule.EffectiveID(), want) {
			return i
		}
	}
	return -1
}

func (s *Server) handleCreateRuleConfig(w http.ResponseWriter, r *http.Request) {
	var rc config.AccessRuleConfig
	if status, err := decodeStrictJSONBody(w, r, &rc); err != nil {
		writeErrorJSON(w, status, err.Error())
		return
	}
	s.applyConfigMutation(w, r, "config_rule_create", rc.EffectiveID(), func(cfg *config.Config) error {
		if findAccessRuleIndex(cfg.AccessRules, rc.EffectiveID()) >= 0 {
			return fmt.Errorf("%w: access rule %q already exists", ErrConfigConflict, rc.EffectiveID())
		}
		cfg.AccessRules = append(cfg.AccessRules, rc)
		return nil
	})
}

func (s *Server) handleUpdateRuleConfig(w http.ResponseWriter, r *http.Request) {
	handleUpdateConfigItem(s, w, r, "config_rule_update", "access rule",
		func(cfg *config.Config) *[]config.AccessRuleConfig { return &cfg.AccessRules },
		findAccessRuleIndex,
		func(items []config.AccessRuleConfig, idx int, rc config.AccessRuleConfig) error {
			for i, existing := range items {
				if i != idx && strings.EqualFold(existing.EffectiveID(), rc.EffectiveID()) {
					return fmt.Errorf("%w: access rule %q conflicts with existing rule", ErrConfigConflict, rc.EffectiveID())
				}
			}
			return nil
		},
	)
}

func (s *Server) handleDeleteRuleConfig(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	s.applyConfigMutation(w, r, "config_rule_delete", id, func(cfg *config.Config) error {
		idx := findAccessRuleIndex(cfg.AccessRules, id)
		if idx < 0 {
			return fmt.Errorf("%w: access rule %q", ErrConfigNotFound, id)
		}
		cfg.AccessRules = append(cfg.AccessRules[:idx], cfg.AccessRules[idx+1:]...)
		return nil
	})
}
