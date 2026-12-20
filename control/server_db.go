package control

import (
	"context"
	"fmt"
	"net/http"
	"runtime/debug"
	"sync"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
)

const dbReadFlightTimeout = 15 * time.Second

type dbReadFlight struct {
	done chan struct{}
	val  any
	err  error
}

// coalesceDBRead deduplicates concurrent identical read-only DB IPC calls so
// multiple simultaneous sekictl operators share one SQL round-trip.
func (s *Server) coalesceDBRead(ctx context.Context, key string, fn func(context.Context) (any, error)) (any, error) {
	s.dbReadMu.Lock()
	flight, joined := s.dbReadFlights[key]
	if !joined {
		flight = &dbReadFlight{done: make(chan struct{})}
		s.dbReadFlights[key] = flight
	}
	s.dbReadMu.Unlock()

	if !joined {
		go func() {
			fCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dbReadFlightTimeout)
			stopDone := make(chan struct{})
			go func() {
				select {
				case <-s.stopCh:
					cancel()
				case <-stopDone:
				}
			}()
			defer func() {
				close(stopDone)
				cancel()
				if rec := recover(); rec != nil {
					s.logger.Error("panic recovered in coalesced DB read", "key", key, "panic", rec, "stack", string(debug.Stack()))
					flight.err = fmt.Errorf("internal DB read panic: %v", rec)
				}
				s.dbReadMu.Lock()
				delete(s.dbReadFlights, key)
				s.dbReadMu.Unlock()
				close(flight.done)
			}()
			flight.val, flight.err = fn(fCtx)
		}()
	}

	select {
	case <-flight.done:
		return flight.val, flight.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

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
	val, err := s.coalesceDBRead(r.Context(), "badges", func(ctx context.Context) (any, error) {
		return inv.ListBadges(ctx)
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, BadgesResponse{Badges: val.([]TimeAccess.BadgeDirectoryEntry)})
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
	val, err := s.coalesceDBRead(r.Context(), "groups", func(ctx context.Context) (any, error) {
		var (
			groups   []TimeAccess.AccessGroup
			rules    []TimeAccess.AccessRule
			badges   []TimeAccess.BadgeDirectoryEntry
			sqlTerms []TimeAccess.Terminal
			gErr     error
			rErr     error
			bErr     error
			tErr     error
			wg       sync.WaitGroup
		)
		wg.Add(2)
		go func() { defer wg.Done(); groups, gErr = grpProv.ListAccessGroups(ctx) }()
		go func() { defer wg.Done(); rules, rErr = grpProv.ListAccessRules(ctx) }()
		if inv, hasInv := s.db.(DBInventoryProvider); hasInv {
			wg.Add(2)
			go func() { defer wg.Done(); badges, bErr = inv.ListBadges(ctx) }()
			go func() { defer wg.Done(); sqlTerms, tErr = inv.ListSQLTerminals(ctx) }()
		}
		wg.Wait()

		if gErr != nil {
			return nil, gErr
		}
		if rErr != nil {
			return nil, rErr
		}
		if bErr != nil {
			s.logger.Warn("failed loading SQL badges for group summary", "err", bErr)
		}
		if tErr != nil {
			s.logger.Warn("failed loading SQL terminals for group summary", "err", tErr)
		}
		doors := BuildDoorMappings(cfg, sqlTerms)
		return BuildAccessGroups(groups, rules, badges, doors, cfg.AccessGroups, cfg.AccessRules), nil
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, GroupsResponse{Groups: val.([]AccessGroupInfo)})
}
