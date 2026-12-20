package TimeAccess

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/microsoft/go-mssqldb"
)

const (
	sqlMaxOpenConns      = 8
	sqlMaxIdleConns      = 4
	sqlConnMaxLifetime   = 15 * time.Minute
	sqlPingTimeout       = 10 * time.Second
	maxFilterBatch       = 500 // 2 params per item = 1,000 params (well below SQL Server's 2,100 cap)
	badgeCacheTTL        = 5 * time.Minute
	maxBadgeCacheEntries = 10000
)

type badgeCacheEntry struct {
	finr      int
	penr      int
	expiresAt time.Time
}

// MSSQLStore implements Store against live SQL Server TimeAccess.
type MSSQLStore struct {
	db         *sql.DB
	cacheMu    sync.RWMutex
	badgeCache map[string]badgeCacheEntry

	schemaMu        sync.Mutex
	schemaProbed    bool
	hasVorname      bool
	hasEmail        bool
	hasWebUser      bool
	hasFirmen       bool
	hasAccessGroups bool
}

// OpenMSSQLStore opens a pooled connection to SQL Server using dsn and verifies connectivity.
func OpenMSSQLStore(ctx context.Context, dsn string) (*MSSQLStore, error) {
	store, err := OpenMSSQLStoreLazy(dsn)
	if err != nil {
		return nil, err
	}
	if err := store.Ping(ctx); err != nil {
		_ = store.Close()
		return nil, err
	}
	return store, nil
}

// OpenMSSQLStoreLazy opens a pooled sql.DB handle without requiring SQL Server
// to be reachable at startup (ideal when paired with BufferedStore for offline catch-up).
func OpenMSSQLStoreLazy(dsn string) (*MSSQLStore, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("TimeAccess: sql_dsn is required")
	}
	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlserver: %w", err)
	}
	db.SetMaxOpenConns(sqlMaxOpenConns)
	db.SetMaxIdleConns(sqlMaxIdleConns)
	db.SetConnMaxLifetime(sqlConnMaxLifetime)
	return &MSSQLStore{
		db:         db,
		badgeCache: make(map[string]badgeCacheEntry),
	}, nil
}

// Ping verifies live SQL Server connectivity within sqlPingTimeout.
func (s *MSSQLStore) Ping(ctx context.Context) error {
	if s.db == nil {
		return errors.New("TimeAccess: sql.DB is nil")
	}
	pingCtx, cancel := context.WithTimeout(ctx, sqlPingTimeout)
	defer cancel()
	if err := s.db.PingContext(pingCtx); err != nil {
		return fmt.Errorf("ping sqlserver: %w", err)
	}
	return nil
}

func (s *MSSQLStore) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *MSSQLStore) LoadActiveTerminals(ctx context.Context) ([]Terminal, error) {
	const q = `SELECT TEINDEX, COALESCE(TEBEZ,''), COALESCE(TELINIE,''), COALESCE(TENR,''),
		COALESCE(TEART,''), TEAKTIV, COALESCE(TEZUTRITT,0), COALESCE(TECOM,'')
		FROM dbo.TERMINALS WHERE TEAKTIV <> 0 ORDER BY TEINDEX`
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("query TERMINALS: %w", err)
	}
	defer rows.Close()

	var out []Terminal
	for rows.Next() {
		var t Terminal
		var aktiv, zutritt int
		if err := rows.Scan(&t.Index, &t.Name, &t.Line, &t.Number, &t.Type, &aktiv, &zutritt, &t.Com); err != nil {
			return nil, fmt.Errorf("scan TERMINALS: %w", err)
		}
		t.Active = aktiv != 0
		t.AccessEnabled = zutritt != 0
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *MSSQLStore) LoadActiveEmployees(ctx context.Context, filter []BadgeQueueItem) ([]Employee, error) {
	if len(filter) <= maxFilterBatch {
		return s.loadActiveEmployeesBatch(ctx, filter)
	}
	var all []Employee
	for start := 0; start < len(filter); start += maxFilterBatch {
		end := min(start+maxFilterBatch, len(filter))
		chunk, err := s.loadActiveEmployeesBatch(ctx, filter[start:end])
		if err != nil {
			return nil, err
		}
		all = append(all, chunk...)
	}
	return all, nil
}

func (s *MSSQLStore) loadActiveEmployeesBatch(ctx context.Context, filter []BadgeQueueItem) ([]Employee, error) {
	// Latest valid-from record per employee matching LegacyBridge's active-employee-query.
	// Column names PEAUSWEIS and PEZUTRITT are verified against live sql01:TimeAccess dbo.PERSONAL.
	q := `SELECT P1.PEFINR, P1.PENR, COALESCE(CONVERT(varchar(32), CAST(P1.PEAUSWEIS AS bigint)), ''),
		COALESCE(CONVERT(varchar(16), P1.PEFOLGE), ''),
		COALESCE(P1.PENAME, ''), COALESCE(CONVERT(varchar(16), P1.PEZUTRITT), ''),
		COALESCE(CONVERT(varchar(16), P1.PEPIN), '')
		FROM dbo.PERSONAL P1
		WHERE P1.PEGUELTIG_AB = (
			SELECT MAX(P2.PEGUELTIG_AB) FROM dbo.PERSONAL P2
			WHERE P2.PEFINR = P1.PEFINR AND P2.PENR = P1.PENR AND P2.PEGUELTIG_AB <= GETDATE()
		)`
	var args []any
	if len(filter) > 0 {
		clauses := make([]string, 0, len(filter))
		for i, item := range filter {
			p1 := fmt.Sprintf("f%d", i)
			p2 := fmt.Sprintf("p%d", i)
			clauses = append(clauses, fmt.Sprintf("(P1.PEFINR = @%s AND P1.PENR = @%s)", p1, p2))
			args = append(args, sql.Named(p1, item.CompanyID), sql.Named(p2, item.EmployeeNo))
		}
		q += " AND (" + strings.Join(clauses, " OR ") + ")"
	}
	q += " ORDER BY P1.PEFINR, P1.PENR"

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query PERSONAL: %w", err)
	}
	defer rows.Close()

	var out []Employee
	for rows.Next() {
		var e Employee
		var penr float64
		if err := rows.Scan(&e.CompanyID, &penr, &e.BadgeID, &e.SequenceNo, &e.DisplayName, &e.AccessGroup, &e.PIN); err != nil {
			return nil, fmt.Errorf("scan PERSONAL: %w", err)
		}
		empNo, err := safeFloatToInt(penr)
		if err != nil {
			return nil, fmt.Errorf("invalid PENR %v: %w", penr, err)
		}
		e.EmployeeNo = empNo
		e.Active = strings.TrimSpace(e.BadgeID) != "" && strings.TrimSpace(e.BadgeID) != "0"
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.refreshBadgeCache(out, len(filter) == 0)
	return out, nil
}

func (s *MSSQLStore) LoadAccessRules(ctx context.Context) ([]AccessRule, error) {
	const q = `SELECT COALESCE(Z.ZULFD, 0), Z.ZULNR, COALESCE(CONVERT(varchar(16), G.ZGBEZGR), ''), Z.ZUTERMINAL,
		COALESCE(Z.ZUVON, '00:00'), COALESCE(Z.ZUBIS, '23:59'),
		CONCAT(COALESCE(Z.ZU1,0), COALESCE(Z.ZU2,0), COALESCE(Z.ZU3,0), COALESCE(Z.ZU4,0),
		       COALESCE(Z.ZU5,0), COALESCE(Z.ZU6,0), COALESCE(Z.ZU7,0)),
		CONCAT(COALESCE(Z.ZUL01,0), COALESCE(Z.ZUL02,0), COALESCE(Z.ZUL03,0), COALESCE(Z.ZUL04,0),
		       COALESCE(Z.ZUL05,0), COALESCE(Z.ZUL06,0), COALESCE(Z.ZUL07,0), COALESCE(Z.ZUL08,0),
		       COALESCE(Z.ZUL09,0), COALESCE(Z.ZUL10,0), COALESCE(Z.ZUL11,0), COALESCE(Z.ZUL12,0),
		       COALESCE(Z.ZUL13,0), COALESCE(Z.ZUL14,0), COALESCE(Z.ZUL15,0), COALESCE(Z.ZUL16,0)),
		COALESCE(CONVERT(varchar(10), Z.ZUGUELTIG, 23), '')
		FROM dbo.ZUTRITT Z
		INNER JOIN dbo.ZUTRITTSGRUPPEN G ON Z.ZULNR = G.ZGLNR
		WHERE Z.ZUGUELTIG = (
			SELECT MAX(Z2.ZUGUELTIG) FROM dbo.ZUTRITT Z2
			WHERE Z2.ZUGUELTIG <= GETDATE() AND Z2.ZULNR = Z.ZULNR
		)
		ORDER BY Z.ZULNR, Z.ZUTERMINAL, Z.ZUVON`
	rows, err := s.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("query ZUTRITT: %w", err)
	}
	defer rows.Close()

	var out []AccessRule
	for rows.Next() {
		var r AccessRule
		if err := rows.Scan(&r.RuleID, &r.GroupID, &r.GroupCode, &r.TerminalIdx, &r.FromHHMM, &r.ToHHMM, &r.DayMask, &r.SubReader, &r.ValidFrom); err != nil {
			return nil, fmt.Errorf("scan ZUTRITT: %w", err)
		}
		r.GroupCode = strings.TrimSpace(r.GroupCode)
		r.FromHHMM = strings.TrimSpace(r.FromHHMM)
		r.ToHHMM = strings.TrimSpace(r.ToHHMM)
		r.SubReader = strings.TrimSpace(r.SubReader)
		r.ValidFrom = strings.TrimSpace(r.ValidFrom)
		out = append(out, r)
	}
	return out, rows.Err()
}

// LoadAccessGroups queries dbo.ZUTRITTSGRUPPEN for all defined access groups.
func (s *MSSQLStore) LoadAccessGroups(ctx context.Context) ([]AccessGroup, error) {
	if s.db == nil {
		return nil, errors.New("TimeAccess: sql.DB is nil")
	}
	qCtx, cancel := context.WithTimeout(ctx, sqlPingTimeout)
	defer cancel()

	const q = `SELECT ZGLNR, COALESCE(CONVERT(varchar(16), ZGBEZGR), ''), COALESCE(ZGNAME, ''), COALESCE(ZGLKZ, 0)
		FROM dbo.ZUTRITTSGRUPPEN
		ORDER BY ZGLNR`
	rows, err := s.db.QueryContext(qCtx, q)
	if err != nil {
		return nil, fmt.Errorf("query ZUTRITTSGRUPPEN: %w", err)
	}
	defer rows.Close()

	var out []AccessGroup
	for rows.Next() {
		var g AccessGroup
		if err := rows.Scan(&g.ID, &g.Code, &g.Name, &g.Deleted); err != nil {
			return nil, fmt.Errorf("scan ZUTRITTSGRUPPEN: %w", err)
		}
		g.Code = strings.TrimSpace(g.Code)
		g.Name = strings.TrimSpace(g.Name)
		out = append(out, g)
	}
	return out, rows.Err()
}

// PopBadgeQueue atomically drains dbo.AUSWEISWARTESCHLANGE using SQL Server
// DELETE ... OUTPUT DELETED so concurrently inserted badge updates are never lost.
func (s *MSSQLStore) PopBadgeQueue(ctx context.Context) ([]BadgeQueueItem, error) {
	rows, err := s.db.QueryContext(ctx, `DELETE FROM dbo.AUSWEISWARTESCHLANGE OUTPUT DELETED.AWFINR, DELETED.AWPENR`)
	if err != nil {
		return nil, fmt.Errorf("pop AUSWEISWARTESCHLANGE: %w", err)
	}
	defer rows.Close()

	var out []BadgeQueueItem
	for rows.Next() {
		var finr int
		var penr float64
		if err := rows.Scan(&finr, &penr); err != nil {
			return nil, fmt.Errorf("scan AUSWEISWARTESCHLANGE: %w", err)
		}
		empNo, err := safeFloatToInt(penr)
		if err != nil {
			return nil, fmt.Errorf("invalid AWPENR %v: %w", penr, err)
		}
		out = append(out, BadgeQueueItem{CompanyID: finr, EmployeeNo: empNo})
	}
	return out, rows.Err()
}

func (s *MSSQLStore) PollAndClearFlag(ctx context.Context, flnr int) (bool, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE dbo.FLAGS SET FLW = 'FALSE' WHERE FLNR = @flnr AND UPPER(FLW) = 'TRUE'`,
		sql.Named("flnr", flnr),
	)
	if err != nil {
		return false, fmt.Errorf("poll FLAGS %d: %w", flnr, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("poll FLAGS %d rows affected: %w", flnr, err)
	}
	return n > 0, nil
}

func (s *MSSQLStore) InsertBooking(ctx context.Context, b ParsedBooking) error {
	if b.Kind == BookingKindStatus {
		return nil
	}
	finr, penr, err := s.lookupEmployeeByBadge(ctx, b.CompanyID, b.BadgeID)
	if err != nil {
		return err
	}

	if b.Kind == BookingKindAccess {
		const q = `INSERT INTO dbo.ZUTRITTSDATEN (ZDFINR, ZDPENR, ZDZEIT, ZDTI, ZDB, ZDSUB)
			VALUES (@finr, @penr, @zeit, @ti, @zdb, 0)`
		zdb := 1
		if b.Code == "a0" {
			zdb = 0
		}
		_, err := s.db.ExecContext(ctx, q,
			sql.Named("finr", finr),
			sql.Named("penr", penr),
			sql.Named("zeit", b.Timestamp),
			sql.Named("ti", b.TerminalIdx),
			sql.Named("zdb", zdb),
		)
		if err != nil {
			return fmt.Errorf("insert ZUTRITTSDATEN: %w", err)
		}
		return nil
	}

	badgeNum, err := strconv.ParseFloat(strings.TrimSpace(b.BadgeID), 64)
	if err != nil {
		return fmt.Errorf("parse numeric badge ID for BUCHUNGSDATEI: %w", err)
	}
	const q = `INSERT INTO dbo.BUCHUNGSDATEI (BDFINR, BDAUS, BDPENR, BDDATUM, BDKZ, BDTERMINAL, BDTEXT)
		VALUES (@finr, @aus, @penr, @datum, @kz, @term, @text)`
	_, err = s.db.ExecContext(ctx, q,
		sql.Named("finr", float64(finr)),
		sql.Named("aus", badgeNum),
		sql.Named("penr", float64(penr)),
		sql.Named("datum", b.Timestamp),
		sql.Named("kz", b.Code),
		sql.Named("term", b.TerminalIdx),
		sql.Named("text", b.Raw),
	)
	if err != nil {
		return fmt.Errorf("insert BUCHUNGSDATEI: %w", err)
	}
	return nil
}

func (s *MSSQLStore) lookupEmployeeByBadge(ctx context.Context, companyID, badgeID string) (int, int, error) {
	badge := strings.TrimLeft(strings.TrimSpace(badgeID), "0")
	if badge == "" {
		if c, convErr := strconv.Atoi(strings.TrimSpace(companyID)); convErr == nil {
			return c, 0, nil
		}
		return 0, 0, nil
	}
	now := time.Now()
	s.cacheMu.RLock()
	if entry, ok := s.badgeCache[badge]; ok && now.Before(entry.expiresAt) {
		s.cacheMu.RUnlock()
		return entry.finr, entry.penr, nil
	}
	s.cacheMu.RUnlock()

	var finr int
	var penr float64
	err := s.db.QueryRowContext(ctx,
		`SELECT TOP 1 PEFINR, PENR FROM dbo.PERSONAL
		 WHERE LTRIM(RTRIM(CONVERT(varchar(32), CAST(PEAUSWEIS AS bigint)))) IN (@b1, @b2)
		 ORDER BY PEGUELTIG_AB DESC`,
		sql.Named("b1", strings.TrimSpace(badgeID)),
		sql.Named("b2", badge),
	).Scan(&finr, &penr)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if c, convErr := strconv.Atoi(strings.TrimSpace(companyID)); convErr == nil {
				return c, 0, nil
			}
			return 0, 0, nil
		}
		return 0, 0, fmt.Errorf("lookup PERSONAL by badge: %w", err)
	}
	empNo, convErr := safeFloatToInt(penr)
	if convErr != nil {
		return 0, 0, fmt.Errorf("invalid PENR %v for badge lookup: %w", penr, convErr)
	}
	s.cacheMu.Lock()
	if len(s.badgeCache) >= maxBadgeCacheEntries {
		clear(s.badgeCache)
	}
	s.badgeCache[badge] = badgeCacheEntry{
		finr:      finr,
		penr:      empNo,
		expiresAt: now.Add(badgeCacheTTL),
	}
	s.cacheMu.Unlock()
	return finr, empNo, nil
}

func (s *MSSQLStore) refreshBadgeCache(employees []Employee, fullSync bool) {
	exp := time.Now().Add(badgeCacheTTL)
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if fullSync {
		clear(s.badgeCache)
	}
	for _, e := range employees {
		badge := strings.TrimLeft(strings.TrimSpace(e.BadgeID), "0")
		if badge == "" {
			continue
		}
		if !e.Active || e.DeletedBadge {
			delete(s.badgeCache, badge)
			continue
		}
		if len(s.badgeCache) >= maxBadgeCacheEntries {
			break
		}
		s.badgeCache[badge] = badgeCacheEntry{
			finr:      e.CompanyID,
			penr:      e.EmployeeNo,
			expiresAt: exp,
		}
	}
}

func safeFloatToInt(v float64) (int, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < math.MinInt32 || v > math.MaxInt32 {
		return 0, fmt.Errorf("value %v out of int32 range", v)
	}
	return int(math.Round(v)), nil
}

func (s *MSSQLStore) WriteEvent(ctx context.Context, level int, msg string) error {
	const q = `INSERT INTO dbo.EREIGNIS (Ebene, Datum, Benutzer, Nachricht) VALUES (@lvl, GETDATE(), 'Online', @msg)`
	_, err := s.db.ExecContext(ctx, q, sql.Named("lvl", level), sql.Named("msg", msg))
	return err
}

// TableCheck summarizes existence and permission verification for one TimeAccess table.
type TableCheck struct {
	Table    string   `json:"table"`
	Required []string `json:"required"`
	Exists   bool     `json:"exists"`
	OK       bool     `json:"ok"`
	Missing  []string `json:"missing,omitempty"`
	Error    string   `json:"error,omitempty"`
}

var requiredTimeAccessTables = []struct {
	table string
	perms []string
}{
	{"dbo.TERMINALS", []string{"SELECT"}},
	{"dbo.PERSONAL", []string{"SELECT"}},
	{"dbo.ZUTRITT", []string{"SELECT"}},
	{"dbo.ZUTRITTSGRUPPEN", []string{"SELECT"}},
	{"dbo.BUCHUNGSDATEI", []string{"INSERT"}},
	{"dbo.ZUTRITTSDATEN", []string{"INSERT"}},
	{"dbo.FLAGS", []string{"SELECT", "UPDATE"}},
	{"dbo.AUSWEISWARTESCHLANGE", []string{"SELECT", "DELETE"}},
	{"dbo.EREIGNIS", []string{"INSERT"}},
}

// VerifySchema performs a single read-only SQL round-trip verifying that every
// TimeAccess table required by seki exists and that the SQL login holds
// the required privileges.
func (s *MSSQLStore) VerifySchema(ctx context.Context) ([]TableCheck, error) {
	if s.db == nil {
		return nil, errors.New("TimeAccess: sql.DB is nil")
	}
	checkCtx, cancel := context.WithTimeout(ctx, sqlPingTimeout)
	defer cancel()

	const q = `
SELECT
	v.tbl,
	v.perm,
	CASE WHEN OBJECT_ID(v.tbl, 'U') IS NOT NULL THEN 1 ELSE 0 END AS tbl_exists,
	COALESCE(HAS_PERMS_BY_NAME(v.tbl, 'OBJECT', v.perm), 0) AS has_perm
FROM (VALUES
	('dbo.TERMINALS',            'SELECT'),
	('dbo.PERSONAL',             'SELECT'),
	('dbo.ZUTRITT',              'SELECT'),
	('dbo.ZUTRITTSGRUPPEN',      'SELECT'),
	('dbo.BUCHUNGSDATEI',        'INSERT'),
	('dbo.ZUTRITTSDATEN',        'INSERT'),
	('dbo.FLAGS',                'SELECT'),
	('dbo.FLAGS',                'UPDATE'),
	('dbo.AUSWEISWARTESCHLANGE', 'SELECT'),
	('dbo.AUSWEISWARTESCHLANGE', 'DELETE'),
	('dbo.EREIGNIS',             'INSERT')
) AS v(tbl, perm)`

	rows, err := s.db.QueryContext(checkCtx, q)
	if err != nil {
		return nil, fmt.Errorf("verify TimeAccess schema: %w", err)
	}
	defer rows.Close()

	byTable := make(map[string]*TableCheck, len(requiredTimeAccessTables))
	out := make([]TableCheck, len(requiredTimeAccessTables))
	for i, spec := range requiredTimeAccessTables {
		out[i] = TableCheck{
			Table:    spec.table,
			Required: append([]string(nil), spec.perms...),
		}
		byTable[spec.table] = &out[i]
	}

	for rows.Next() {
		var tbl, perm string
		var existsInt, permInt int
		if err := rows.Scan(&tbl, &perm, &existsInt, &permInt); err != nil {
			return nil, fmt.Errorf("scan schema check: %w", err)
		}
		tc, ok := byTable[tbl]
		if !ok {
			continue
		}
		if existsInt != 0 {
			tc.Exists = true
		}
		if existsInt == 0 {
			tc.Error = "table not found"
		} else if permInt == 0 {
			tc.Missing = append(tc.Missing, perm)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate schema checks: %w", err)
	}
	for i := range out {
		out[i].OK = out[i].Exists && len(out[i].Missing) == 0 && out[i].Error == ""
	}
	return out, nil
}

func (s *MSSQLStore) probeBadgeSchema(ctx context.Context) (hasVorname, hasEmail, hasWebUser, hasFirmen, hasAccessGroups bool, err error) {
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	if s.schemaProbed {
		return s.hasVorname, s.hasEmail, s.hasWebUser, s.hasFirmen, s.hasAccessGroups, nil
	}
	var v, e, w, f, zg int
	const probeQ = `SELECT
		CASE WHEN COL_LENGTH('dbo.PERSONAL', 'PEVNAME') IS NOT NULL THEN 1 ELSE 0 END,
		CASE WHEN OBJECT_ID('dbo.WEBBENUTZER', 'U') IS NOT NULL
		      AND COL_LENGTH('dbo.WEBBENUTZER', 'WBEMAIL') IS NOT NULL
		      AND HAS_PERMS_BY_NAME('dbo.WEBBENUTZER', 'OBJECT', 'SELECT') = 1
		     THEN 1 ELSE 0 END,
		CASE WHEN OBJECT_ID('dbo.WEBBENUTZER', 'U') IS NOT NULL
		      AND COL_LENGTH('dbo.WEBBENUTZER', 'WBFINR') IS NOT NULL
		      AND COL_LENGTH('dbo.WEBBENUTZER', 'WBPENR') IS NOT NULL
		      AND COL_LENGTH('dbo.WEBBENUTZER', 'WBNAME') IS NOT NULL
		      AND HAS_PERMS_BY_NAME('dbo.WEBBENUTZER', 'OBJECT', 'SELECT') = 1
		     THEN 1 ELSE 0 END,
		CASE WHEN OBJECT_ID('dbo.FIRMEN', 'U') IS NOT NULL
		      AND COL_LENGTH('dbo.FIRMEN', 'FINR') IS NOT NULL
		      AND COL_LENGTH('dbo.FIRMEN', 'FINAME') IS NOT NULL
		      AND HAS_PERMS_BY_NAME('dbo.FIRMEN', 'OBJECT', 'SELECT') = 1
		     THEN 1 ELSE 0 END,
		CASE WHEN OBJECT_ID('dbo.ZUTRITTSGRUPPEN', 'U') IS NOT NULL
		      AND COL_LENGTH('dbo.ZUTRITTSGRUPPEN', 'ZGLNR') IS NOT NULL
		      AND COL_LENGTH('dbo.ZUTRITTSGRUPPEN', 'ZGNAME') IS NOT NULL
		      AND HAS_PERMS_BY_NAME('dbo.ZUTRITTSGRUPPEN', 'OBJECT', 'SELECT') = 1
		     THEN 1 ELSE 0 END`
	if err := s.db.QueryRowContext(ctx, probeQ).Scan(&v, &e, &w, &f, &zg); err != nil {
		return false, false, false, false, false, fmt.Errorf("probe badge directory schema: %w", err)
	}
	s.hasVorname = v != 0
	s.hasEmail = e != 0
	s.hasWebUser = w != 0
	s.hasFirmen = f != 0
	s.hasAccessGroups = zg != 0
	s.schemaProbed = true
	return s.hasVorname, s.hasEmail, s.hasWebUser, s.hasFirmen, s.hasAccessGroups, nil
}

// LoadBadgeDirectory queries dbo.PERSONAL (and optionally dbo.WEBBENUTZER,
// dbo.FIRMEN, and dbo.ZUTRITTSGRUPPEN when present and readable) to return
// badge-to-user mappings including first name, email, portal login, company
// name, and access-group name.
func (s *MSSQLStore) LoadBadgeDirectory(ctx context.Context) ([]BadgeDirectoryEntry, error) {
	if s.db == nil {
		return nil, errors.New("TimeAccess: sql.DB is nil")
	}
	qCtx, cancel := context.WithTimeout(ctx, sqlPingTimeout)
	defer cancel()

	hasVorname, hasEmail, hasWebUser, hasFirmen, hasAccessGroups, err := s.probeBadgeSchema(qCtx)
	if err != nil {
		return nil, err
	}

	firstExpr := "''"
	if hasVorname {
		firstExpr = "COALESCE(P1.PEVNAME, '')"
	}
	emailExpr := "''"
	loginExpr := "''"
	webJoin := ""
	if hasWebUser {
		loginExpr = "COALESCE(W.WBNAME, '')"
		if hasEmail {
			emailExpr = "COALESCE(W.WBEMAIL, '')"
			webJoin = "OUTER APPLY (SELECT TOP 1 WBNAME, WBEMAIL FROM dbo.WEBBENUTZER W0 WHERE W0.WBFINR = P1.PEFINR AND W0.WBPENR = P1.PENR ORDER BY W0.WBAKTIV DESC, W0.WBNAME) W"
		} else {
			webJoin = "OUTER APPLY (SELECT TOP 1 WBNAME FROM dbo.WEBBENUTZER W0 WHERE W0.WBFINR = P1.PEFINR AND W0.WBPENR = P1.PENR ORDER BY W0.WBAKTIV DESC, W0.WBNAME) W"
		}
	}
	companyExpr := "''"
	firmenJoin := ""
	if hasFirmen {
		companyExpr = "COALESCE(F.FINAME, '')"
		firmenJoin = "OUTER APPLY (SELECT TOP 1 FINAME FROM dbo.FIRMEN F0 WHERE F0.FINR = P1.PEFINR AND F0.FIGUELTIG <= GETDATE() ORDER BY F0.FIGUELTIG DESC) F"
	}
	groupNameExpr := "''"
	groupJoin := ""
	if hasAccessGroups {
		groupNameExpr = "COALESCE(ZG.ZGNAME, '')"
		groupJoin = "LEFT JOIN dbo.ZUTRITTSGRUPPEN ZG ON ZG.ZGLNR = P1.PEZUTRITT"
	}

	q := fmt.Sprintf(`SELECT
		P1.PEFINR,
		%s,
		P1.PENR,
		COALESCE(CONVERT(varchar(32), CAST(P1.PEAUSWEIS AS bigint)), ''),
		COALESCE(CONVERT(varchar(16), P1.PEFOLGE), ''),
		COALESCE(P1.PENAME, ''),
		%s,
		%s,
		%s,
		COALESCE(CONVERT(varchar(16), P1.PEZUTRITT), ''),
		%s
	FROM dbo.PERSONAL P1
	%s
	%s
	%s
	WHERE P1.PEGUELTIG_AB = (
		SELECT MAX(P2.PEGUELTIG_AB) FROM dbo.PERSONAL P2
		WHERE P2.PEFINR = P1.PEFINR AND P2.PENR = P1.PENR AND P2.PEGUELTIG_AB <= GETDATE()
	)
	ORDER BY P1.PEFINR, P1.PENR`, companyExpr, firstExpr, emailExpr, loginExpr, groupNameExpr, webJoin, firmenJoin, groupJoin)

	rows, err := s.db.QueryContext(qCtx, q)
	if err != nil {
		return nil, fmt.Errorf("query badge directory: %w", err)
	}
	defer rows.Close()

	var out []BadgeDirectoryEntry
	for rows.Next() {
		var e BadgeDirectoryEntry
		var penr float64
		if err := rows.Scan(
			&e.CompanyID,
			&e.CompanyName,
			&penr,
			&e.BadgeID,
			&e.SequenceNo,
			&e.DisplayName,
			&e.FirstName,
			&e.Email,
			&e.LoginName,
			&e.AccessGroup,
			&e.AccessGroupName,
		); err != nil {
			return nil, fmt.Errorf("scan badge directory: %w", err)
		}
		empNo, err := safeFloatToInt(penr)
		if err != nil {
			return nil, fmt.Errorf("invalid PENR %v: %w", penr, err)
		}
		e.EmployeeNo = empNo
		e.CompanyName = strings.TrimSpace(e.CompanyName)
		e.BadgeID = strings.TrimSpace(e.BadgeID)
		e.DisplayName = strings.TrimSpace(e.DisplayName)
		e.FirstName = strings.TrimSpace(e.FirstName)
		e.Email = strings.TrimSpace(e.Email)
		e.LoginName = strings.TrimSpace(e.LoginName)
		e.AccessGroup = strings.TrimSpace(e.AccessGroup)
		e.AccessGroupName = strings.TrimSpace(e.AccessGroupName)
		e.SequenceNo = strings.TrimSpace(e.SequenceNo)
		e.Active = e.BadgeID != "" && e.BadgeID != "0"
		out = append(out, e)
	}
	return out, rows.Err()
}
