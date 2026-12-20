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

const (
	dbReadFlightTimeout  = 15 * time.Second
	dbReadCacheTTL       = 5 * time.Second
	dbFlightBadges       = "badges"
	dbFlightGroups       = "groups"
	dbFlightSQLTerminals = "sql-terminals"
)

type dbReadFlight struct {
	done chan struct{}
	val  any
	err  error
}

type dbReadCacheEntry struct {
	val       any
	expiresAt time.Time
}

func (s *Server) invalidateDBReadCache() {
	s.dbReadMu.Lock()
	s.dbReadCacheGen++
	clear(s.dbReadCache)
	clear(s.dbReadFlights)
	s.dbReadMu.Unlock()
}

// coalesceDBRead serves short-TTL cached read-only DB results and deduplicates
// concurrent identical in-flight DB IPC calls so multiple simultaneous sekictl
// operators share one SQL round-trip.
func coalesceDBRead[T any](ctx context.Context, s *Server, key string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	now := time.Now()
	s.dbReadMu.Lock()
	if entry, ok := s.dbReadCache[key]; ok && now.Before(entry.expiresAt) {
		s.dbReadMu.Unlock()
		if typed, ok := entry.val.(T); ok {
			return typed, nil
		}
		return zero, nil
	}
	flightGen := s.dbReadCacheGen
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
				if s.dbReadCacheGen == flightGen {
					if flight.err == nil {
						s.dbReadCache[key] = dbReadCacheEntry{
							val:       flight.val,
							expiresAt: time.Now().Add(dbReadCacheTTL),
						}
					}
					if s.dbReadFlights[key] == flight {
						delete(s.dbReadFlights, key)
					}
				}
				s.dbReadMu.Unlock()
				close(flight.done)
			}()
			flight.val, flight.err = fn(fCtx)
		}()
	}

	select {
	case <-flight.done:
		if flight.err != nil {
			return zero, flight.err
		}
		typed, ok := flight.val.(T)
		if !ok {
			return zero, nil
		}
		return typed, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

func (s *Server) runSafeDBRead(wg *sync.WaitGroup, label string, errDst *error, fn func() error) {
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("panic recovered in parallel DB read", "query", label, "panic", rec, "stack", string(debug.Stack()))
				*errDst = fmt.Errorf("internal panic in %s: %v", label, rec)
			}
		}()
		*errDst = fn()
	}()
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
	s.invalidateDBReadCache()
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleDBBadges(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.db.(DBInventoryProvider)
	if !ok || s.db == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "TimeAccess DB bridge is not configured"})
		return
	}
	badges, err := coalesceDBRead(r.Context(), s, dbFlightBadges, inv.ListBadges)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, BadgesResponse{Badges: badges})
}

func (s *Server) handleDBDoors(w http.ResponseWriter, r *http.Request) {
	cfg := s.daemon.Config()
	if inv, ok := s.db.(DBInventoryProvider); ok && s.db != nil {
		sqlTerms, err := coalesceDBRead(r.Context(), s, dbFlightSQLTerminals, inv.ListSQLTerminals)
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
	groups, err := coalesceDBRead(r.Context(), s, dbFlightGroups, func(ctx context.Context) ([]AccessGroupInfo, error) {
		var (
			sqlGroups []TimeAccess.AccessGroup
			rules     []TimeAccess.AccessRule
			badges    []TimeAccess.BadgeDirectoryEntry
			sqlTerms  []TimeAccess.Terminal
			gErr      error
			rErr      error
			bErr      error
			tErr      error
			wg        sync.WaitGroup
		)
		s.runSafeDBRead(&wg, "ListAccessGroups", &gErr, func() error { var e error; sqlGroups, e = grpProv.ListAccessGroups(ctx); return e })
		s.runSafeDBRead(&wg, "ListAccessRules", &rErr, func() error { var e error; rules, e = grpProv.ListAccessRules(ctx); return e })
		if inv, hasInv := s.db.(DBInventoryProvider); hasInv {
			s.runSafeDBRead(&wg, "ListBadges", &bErr, func() error {
				var e error
				badges, e = coalesceDBRead(ctx, s, dbFlightBadges, inv.ListBadges)
				return e
			})
			s.runSafeDBRead(&wg, "ListSQLTerminals", &tErr, func() error {
				var e error
				sqlTerms, e = coalesceDBRead(ctx, s, dbFlightSQLTerminals, inv.ListSQLTerminals)
				return e
			})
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
		return BuildAccessGroups(sqlGroups, rules, badges, doors, cfg.AccessGroups, cfg.AccessRules), nil
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, GroupsResponse{Groups: groups})
}
