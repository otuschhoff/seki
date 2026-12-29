package control

import (
	"context"
	"fmt"
	"net/http"
	"runtime/debug"
	"sync"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/config"
)

const (
	dbReadFlightTimeout  = 15 * time.Second
	dbReadCacheTTL       = 5 * time.Second
	dbFlightBadges       = "badges"
	dbFlightGroups       = "groups"
	dbFlightSQLTerminals = "sql-terminals"

	errDBNotConfigured = "TimeAccess DB bridge is not configured"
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

func launchDBReadFlight[T any](
	ctx context.Context,
	s *Server,
	key string,
	flight *dbReadFlight,
	flightGen uint64,
	fn func(context.Context) (T, error),
) {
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
				s.logger.ErrorContext(fCtx, "panic recovered in coalesced DB read", "key", key, "panic", rec, "stack", string(debug.Stack()))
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

// coalesceDBRead serves short-TTL cached read-only DB results and deduplicates
// concurrent identical in-flight DB IPC calls so multiple simultaneous sekictl
// operators share one SQL round-trip.
//
//nolint:ireturn // generic singleflight cache returns the caller's concrete type T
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
		launchDBReadFlight(ctx, s, key, flight, flightGen, fn)
	}

	select {
	case <-flight.done:
		if flight.err != nil {
			return zero, flight.err
		}
		if typed, ok := flight.val.(T); ok {
			return typed, nil
		}
		return zero, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

func (s *Server) runSafeDBRead(ctx context.Context, wg *sync.WaitGroup, label string, errDst *error, fn func() error) {
	wg.Go(func() {
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.ErrorContext(ctx, "panic recovered in parallel DB read", "query", label, "panic", rec, "stack", string(debug.Stack()))
				*errDst = fmt.Errorf("internal panic in %s: %v", label, rec)
			}
		}()
		*errDst = fn()
	})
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
		writeErrorJSON(w, http.StatusBadRequest, errDBNotConfigured)
		return
	}
	if err := s.db.TriggerSync(r.Context()); err != nil {
		s.auditAdminAction(r, "db_sync", "timeaccess", "", err)
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.auditAdminAction(r, "db_sync", "timeaccess", "", nil)
	s.invalidateDBReadCache()
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleDBBadges(w http.ResponseWriter, r *http.Request) {
	inv, ok := s.db.(DBInventoryProvider)
	if !ok || s.db == nil {
		writeErrorJSON(w, http.StatusBadRequest, errDBNotConfigured)
		return
	}
	badges, err := coalesceDBRead(r.Context(), s, dbFlightBadges, inv.ListBadges)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, BadgesResponse{Badges: badges})
}

func (s *Server) handleDBDoors(w http.ResponseWriter, r *http.Request) {
	cfg := s.daemon.Config()
	if inv, ok := s.db.(DBInventoryProvider); ok && s.db != nil {
		sqlTerms, err := coalesceDBRead(r.Context(), s, dbFlightSQLTerminals, inv.ListSQLTerminals)
		if err != nil {
			s.logger.WarnContext(r.Context(), "failed loading SQL terminals for door mapping; falling back to config-only", "err", err)
		} else {
			writeJSON(w, http.StatusOK, DoorsResponse{Doors: BuildDoorMappings(cfg, sqlTerms)})
			return
		}
	}
	writeJSON(w, http.StatusOK, DoorsResponse{Doors: BuildDoorMappings(cfg, nil)})
}

func (s *Server) loadDBGroups(ctx context.Context, grpProv DBAccessGroupProvider, cfg config.Config) ([]AccessGroupInfo, error) {
	var (
		sqlGroups []timeaccess.AccessGroup
		rules     []timeaccess.AccessRule
		badges    []timeaccess.BadgeDirectoryEntry
		sqlTerms  []timeaccess.Terminal
		gErr      error
		rErr      error
		bErr      error
		tErr      error
		wg        sync.WaitGroup
	)
	s.runSafeDBRead(ctx, &wg, "ListAccessGroups", &gErr, func() error {
		var e error
		sqlGroups, e = grpProv.ListAccessGroups(ctx)
		if e != nil {
			return fmt.Errorf("list access groups: %w", e)
		}
		return nil
	})
	s.runSafeDBRead(ctx, &wg, "ListAccessRules", &rErr, func() error {
		var e error
		rules, e = grpProv.ListAccessRules(ctx)
		if e != nil {
			return fmt.Errorf("list access rules: %w", e)
		}
		return nil
	})
	if inv, hasInv := s.db.(DBInventoryProvider); hasInv {
		s.runSafeDBRead(ctx, &wg, "ListBadges", &bErr, func() error {
			var e error
			badges, e = coalesceDBRead(ctx, s, dbFlightBadges, inv.ListBadges)
			return e
		})
		s.runSafeDBRead(ctx, &wg, "ListSQLTerminals", &tErr, func() error {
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
		s.logger.WarnContext(ctx, "failed loading SQL badges for group summary", "err", bErr)
	}
	if tErr != nil {
		s.logger.WarnContext(ctx, "failed loading SQL terminals for group summary", "err", tErr)
	}
	doors := BuildDoorMappings(cfg, sqlTerms)
	return BuildAccessGroups(sqlGroups, rules, badges, doors, cfg.AccessGroups, cfg.AccessRules), nil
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
		writeErrorJSON(w, http.StatusBadRequest, errDBNotConfigured)
		return
	}
	groups, err := coalesceDBRead(r.Context(), s, dbFlightGroups, func(ctx context.Context) ([]AccessGroupInfo, error) {
		return s.loadDBGroups(ctx, grpProv, cfg)
	})
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, GroupsResponse{Groups: groups})
}
