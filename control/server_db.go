package control

import (
	"net/http"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
)

func (s *Server) handleDBConfig(w http.ResponseWriter, _ *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusOK, DBConfigResponse{Configured: false})
		return
	}
	writeJSON(w, http.StatusOK, s.db.DBConfig())
}

func (s *Server) handleDBHealth(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusOK, DBHealthResponse{Configured: false, CheckedAt: time.Now().UTC()})
		return
	}
	writeJSON(w, http.StatusOK, s.db.DBHealth(r.Context()))
}

func (s *Server) handleDBSync(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "TimeAccess DB bridge is not configured"})
		return
	}
	if err := s.db.TriggerSync(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleDBBadges(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.db.(DBInventoryProvider)
	if !ok || s.db == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "TimeAccess DB bridge is not configured"})
		return
	}
	badges, err := inv.ListBadges(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, BadgesResponse{Badges: badges})
}

func (s *Server) handleDBDoors(w http.ResponseWriter, r *http.Request) {
	cfg := s.daemon.Config()
	if inv, ok := s.db.(DBInventoryProvider); ok && s.db != nil {
		sqlTerms, err := inv.ListSQLTerminals(r.Context())
		if err != nil {
			s.logger.Warn("failed loading SQL terminals for door mapping; falling back to config-only", "err", err)
		} else {
			writeJSON(w, http.StatusOK, DoorsResponse{Doors: BuildDoorMappings(cfg, sqlTerms)})
			return
		}
	}
	writeJSON(w, http.StatusOK, DoorsResponse{Doors: BuildDoorMappings(cfg, nil)})
}

func (s *Server) handleDBGroups(w http.ResponseWriter, r *http.Request) {
	cfg := s.daemon.Config()
	grpProv, ok := s.db.(DBAccessGroupProvider)
	if !ok || s.db == nil {
		if len(cfg.AccessGroups) > 0 || len(cfg.AccessRules) > 0 {
			doors := BuildDoorMappings(cfg, nil)
			writeJSON(w, http.StatusOK, GroupsResponse{Groups: BuildAccessGroups(nil, nil, nil, doors, cfg.AccessGroups, cfg.AccessRules)})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "TimeAccess DB bridge is not configured"})
		return
	}
	ctx := r.Context()
	groups, err := grpProv.ListAccessGroups(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	rules, err := grpProv.ListAccessRules(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	var badges []TimeAccess.BadgeDirectoryEntry
	var sqlTerms []TimeAccess.Terminal
	if inv, ok := s.db.(DBInventoryProvider); ok {
		if b, bErr := inv.ListBadges(ctx); bErr != nil {
			s.logger.Warn("failed loading SQL badges for group summary", "err", bErr)
		} else {
			badges = b
		}
		if t, tErr := inv.ListSQLTerminals(ctx); tErr != nil {
			s.logger.Warn("failed loading SQL terminals for group summary", "err", tErr)
		} else {
			sqlTerms = t
		}
	}
	doors := BuildDoorMappings(cfg, sqlTerms)
	writeJSON(w, http.StatusOK, GroupsResponse{Groups: BuildAccessGroups(groups, rules, badges, doors, cfg.AccessGroups, cfg.AccessRules)})
}
