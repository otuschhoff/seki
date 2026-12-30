package timeaccess

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	// Register the pure-Go SQL Server driver ("sqlserver") with database/sql.
	_ "github.com/microsoft/go-mssqldb"
	"github.com/otuschhoff/adkit/adclient"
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

// SQLTracer receives per-statement SQL execution telemetry (operation name,
// parameterized SQL text, elapsed duration, row count, and any error).
type SQLTracer func(op, query string, dur time.Duration, rows int64, err error)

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

	adCache   *adclient.UserIndexCache
	sqlTracer atomic.Pointer[SQLTracer]

	onTimeBooking atomic.Pointer[TimeBookingHook]
	reasonMu      sync.RWMutex
	reasonCache   map[string]ReasonCode
	reasonExp     time.Time
}

// TimeBookingHook is an optional callback invoked after a time booking is
// recorded in dbo.BUZEITEN so modular engines (e.g. DayCalc) can recompute
// daily summaries and statutory breaks on demand.
type TimeBookingHook func(ctx context.Context, companyID, employeeNo int, day time.Time)

// SetTimeBookingHook registers or clears an event-driven hook triggered after
// time bookings are written to dbo.BUZEITEN.
func (s *MSSQLStore) SetTimeBookingHook(fn TimeBookingHook) {
	if s == nil {
		return
	}
	if fn == nil {
		s.onTimeBooking.Store(nil)
		return
	}
	s.onTimeBooking.Store(&fn)
}

// SetSQLTracer installs or clears the callback invoked after every SQL query or
// exec performed by s. Passing nil disables tracing with zero allocations.
func (s *MSSQLStore) SetSQLTracer(fn SQLTracer) {
	if s == nil {
		return
	}
	if fn == nil {
		s.sqlTracer.Store(nil)
		return
	}
	s.sqlTracer.Store(&fn)
}

func (s *MSSQLStore) traceSQL(op, query string, started time.Time, rows int64, err error) {
	if s == nil {
		return
	}
	if ptr := s.sqlTracer.Load(); ptr != nil && *ptr != nil {
		(*ptr)(op, query, time.Since(started), rows, err)
	}
}

// DB exposes the underlying pooled [sql.DB] for modular time-engine components
// sharing the same SQL Server connection pool.
func (s *MSSQLStore) DB() *sql.DB {
	if s == nil {
		return nil
	}
	return s.db
}

// TraceSQL emits a SQL telemetry event through the store's configured SQLTracer.
func (s *MSSQLStore) TraceSQL(op, query string, started time.Time, rows int64, err error) {
	s.traceSQL(op, query, started, rows, err)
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

// OpenMSSQLStoreLazy opens a pooled [sql.DB] handle without requiring SQL Server
// to be reachable at startup (ideal when paired with BufferedStore for offline catch-up).
func OpenMSSQLStoreLazy(dsn string) (*MSSQLStore, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("timeaccess: sql_dsn is required")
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
		adCache:    newADDirectoryCacheFromDSN(dsn),
	}, nil
}

func (s *MSSQLStore) queryCtx(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if s.db == nil {
		return nil, func() {}, errors.New("timeaccess: sql.DB is nil")
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}, nil
	}
	qCtx, cancel := context.WithTimeout(ctx, sqlPingTimeout)
	return qCtx, cancel, nil
}

// Ping verifies live SQL Server connectivity within sqlPingTimeout.
func (s *MSSQLStore) Ping(ctx context.Context) error {
	if s.db == nil {
		return errors.New("timeaccess: sql.DB is nil")
	}
	started := time.Now()
	pingCtx, cancel := context.WithTimeout(ctx, sqlPingTimeout)
	defer cancel()
	err := s.db.PingContext(pingCtx)
	s.traceSQL("Ping", "PING", started, 0, err)
	if err != nil {
		return fmt.Errorf("ping sqlserver: %w", err)
	}
	return nil
}

// Close invalidates any cached AD directory snapshot and closes the underlying
// SQL Server connection pool.
func (s *MSSQLStore) Close() error {
	if s.adCache != nil {
		s.adCache.Invalidate()
	}
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// LoadActiveTerminals queries active rows from dbo.TERMINALS ordered by TEINDEX.
func (s *MSSQLStore) LoadActiveTerminals(ctx context.Context) ([]Terminal, error) {
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT TEINDEX, COALESCE(TEBEZ,''), COALESCE(TELINIE,''), COALESCE(TENR,''),
		COALESCE(TEART,''), TEAKTIV, COALESCE(TESTAMM,0), COALESCE(TEZUTRITT,0),
		COALESCE(TECOM,''), COALESCE(TEGRUPPE,'')
		FROM dbo.TERMINALS WHERE TEAKTIV <> 0 ORDER BY TEINDEX`
	rows, err := s.db.QueryContext(qCtx, q)
	if err != nil {
		s.traceSQL("LoadActiveTerminals", q, started, 0, err)
		return nil, fmt.Errorf("query TERMINALS: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Terminal
	for rows.Next() {
		var t Terminal
		var aktiv, stamm, zutritt int
		if err := rows.Scan(&t.Index, &t.Name, &t.Line, &t.Number, &t.Type, &aktiv, &stamm, &zutritt, &t.Com, &t.GroupMembers); err != nil {
			return nil, fmt.Errorf("scan TERMINALS: %w", err)
		}
		t.Active = aktiv != 0
		t.MasterRecords = stamm != 0
		t.AccessEnabled = zutritt != 0
		out = append(out, t)
	}
	rerr := rows.Err()
	s.traceSQL("LoadActiveTerminals", q, started, int64(len(out)), rerr)
	return out, rerr
}

// LoadActiveEmployees queries current dbo.PERSONAL badge records, chunking
// large badge-queue filters below SQL Server's 2,100-parameter limit.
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
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()

	// Latest valid-from record per employee matching LegacyBridge's active-employee query.
	// Joins dbo.ZUTRITTSGRUPPEN so AccessGroup holds ZGBEZGR (2-digit hardware profile code)
	// rather than internal ZGLNR, and loads PEAKTIV / PETERMINAL / PETARIF for per-controller Y0/Y1 routing.
	q := `SELECT P1.PEFINR, P1.PENR, COALESCE(CONVERT(varchar(32), CAST(P1.PEAUSWEIS AS bigint)), ''),
		COALESCE(CONVERT(varchar(16), P1.PEFOLGE), ''),
		COALESCE(P1.PENAME, ''),
		COALESCE(CONVERT(varchar(16), G.ZGBEZGR), CONVERT(varchar(16), P1.PEZUTRITT), ''),
		COALESCE(CONVERT(varchar(16), P1.PEPIN), ''),
		COALESCE(P1.PEAKTIV, 0),
		COALESCE(P1.PETERMINAL, 0),
		COALESCE(P1.PETARIF, 0)
		FROM dbo.PERSONAL P1
		LEFT JOIN dbo.ZUTRITTSGRUPPEN G ON P1.PEZUTRITT = G.ZGLNR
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
		//nolint:gosec // G202: all filter values are bound via parameterized @fN/@pN sql.Named placeholders
		q += " AND (" + strings.Join(clauses, " OR ") + ")"
	} else {
		q += " AND (COALESCE(P1.PEAKTIV, 0) <> 0 OR COALESCE(P1.PEAUSWEIS, 0) <> 0)"
	}
	q += " ORDER BY P1.PEFINR, P1.PENR"

	started := time.Now()
	rows, err := s.db.QueryContext(qCtx, q, args...)
	if err != nil {
		s.traceSQL("LoadActiveEmployees", q, started, 0, err)
		return nil, fmt.Errorf("query PERSONAL: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []Employee
	for rows.Next() {
		var e Employee
		var penr float64
		var aktiv, tarif int
		if err := rows.Scan(&e.CompanyID, &penr, &e.BadgeID, &e.SequenceNo, &e.DisplayName, &e.AccessGroup, &e.PIN, &aktiv, &e.TerminalGroupID, &tarif); err != nil {
			s.traceSQL("LoadActiveEmployees", q, started, int64(len(out)), err)
			return nil, fmt.Errorf("scan PERSONAL: %w", err)
		}
		empNo, err := safeFloatToInt(penr)
		if err != nil {
			return nil, fmt.Errorf("invalid PENR %v: %w", penr, err)
		}
		e.EmployeeNo = empNo
		e.HasTariff = tarif != 0
		hasBadge := strings.TrimSpace(e.BadgeID) != "" && strings.TrimSpace(e.BadgeID) != "0"
		e.Active = aktiv != 0 && hasBadge
		e.DeletedBadge = aktiv == 0 && hasBadge
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		s.traceSQL("LoadActiveEmployees", q, started, int64(len(out)), err)
		return nil, err
	}
	s.traceSQL("LoadActiveEmployees", q, started, int64(len(out)), nil)
	s.refreshBadgeCache(out, len(filter) == 0)
	return out, nil
}

// LoadAccessRules queries effective access rules from dbo.ZUTRITT joined with dbo.ZUTRITTSGRUPPEN.
func (s *MSSQLStore) LoadAccessRules(ctx context.Context) ([]AccessRule, error) {
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()

	const q = `SELECT COALESCE(Z.ZULFD, 0), Z.ZULNR, COALESCE(CONVERT(varchar(16), G.ZGBEZGR), ''), Z.ZUTERMINAL,
		COALESCE(Z.ZUVON, '00:00'), COALESCE(Z.ZUBIS, '23:59'),
		CONCAT(COALESCE(Z.ZU1,0), COALESCE(Z.ZU2,0), COALESCE(Z.ZU3,0), COALESCE(Z.ZU4,0),
		       COALESCE(Z.ZU5,0), COALESCE(Z.ZU6,0), COALESCE(Z.ZU7,0)),
		CONCAT(COALESCE(Z.ZUS1,0), COALESCE(Z.ZUS2,0), COALESCE(Z.ZUS3,0), COALESCE(Z.ZUS4,0),
		       COALESCE(Z.ZUS5,0), COALESCE(Z.ZUS6,0), COALESCE(Z.ZUS7,0), COALESCE(Z.ZUS8,0), COALESCE(Z.ZUS9,0)),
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
	started := time.Now()
	rows, err := s.db.QueryContext(qCtx, q)
	if err != nil {
		s.traceSQL("LoadAccessRules", q, started, 0, err)
		return nil, fmt.Errorf("query ZUTRITT: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []AccessRule
	for rows.Next() {
		var r AccessRule
		if err := rows.Scan(&r.RuleID, &r.GroupID, &r.GroupCode, &r.TerminalIdx, &r.FromHHMM, &r.ToHHMM, &r.DayMask, &r.SpecialMask, &r.SubReader, &r.ValidFrom); err != nil {
			s.traceSQL("LoadAccessRules", q, started, int64(len(out)), err)
			return nil, fmt.Errorf("scan ZUTRITT: %w", err)
		}
		r.GroupCode = strings.TrimSpace(r.GroupCode)
		r.FromHHMM = strings.TrimSpace(r.FromHHMM)
		r.ToHHMM = strings.TrimSpace(r.ToHHMM)
		r.SpecialMask = strings.TrimSpace(r.SpecialMask)
		r.SubReader = strings.TrimSpace(r.SubReader)
		r.ValidFrom = strings.TrimSpace(r.ValidFrom)
		out = append(out, r)
	}
	rerr := rows.Err()
	s.traceSQL("LoadAccessRules", q, started, int64(len(out)), rerr)
	return out, rerr
}

// LoadAccessGroups queries dbo.ZUTRITTSGRUPPEN for all defined access groups.
func (s *MSSQLStore) LoadAccessGroups(ctx context.Context) ([]AccessGroup, error) {
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT ZGLNR, COALESCE(CONVERT(varchar(16), ZGBEZGR), ''), COALESCE(ZGNAME, ''), COALESCE(ZGLKZ, 0)
		FROM dbo.ZUTRITTSGRUPPEN
		ORDER BY ZGLNR`
	rows, err := s.db.QueryContext(qCtx, q)
	if err != nil {
		s.traceSQL("LoadAccessGroups", q, started, 0, err)
		return nil, fmt.Errorf("query ZUTRITTSGRUPPEN: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []AccessGroup
	for rows.Next() {
		var g AccessGroup
		if err := rows.Scan(&g.ID, &g.Code, &g.Name, &g.Deleted); err != nil {
			s.traceSQL("LoadAccessGroups", q, started, int64(len(out)), err)
			return nil, fmt.Errorf("scan ZUTRITTSGRUPPEN: %w", err)
		}
		g.Code = strings.TrimSpace(g.Code)
		g.Name = strings.TrimSpace(g.Name)
		out = append(out, g)
	}
	rerr := rows.Err()
	s.traceSQL("LoadAccessGroups", q, started, int64(len(out)), rerr)
	return out, rerr
}

// PopBadgeQueue atomically drains dbo.AUSWEISWARTESCHLANGE using SQL Server
// DELETE ... OUTPUT DELETED so concurrently inserted badge updates are never lost.
func (s *MSSQLStore) PopBadgeQueue(ctx context.Context) ([]BadgeQueueItem, error) {
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `DELETE FROM dbo.AUSWEISWARTESCHLANGE OUTPUT DELETED.AWFINR, DELETED.AWPENR`
	rows, err := s.db.QueryContext(qCtx, q)
	if err != nil {
		s.traceSQL("PopBadgeQueue", q, started, 0, err)
		return nil, fmt.Errorf("pop AUSWEISWARTESCHLANGE: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []BadgeQueueItem
	for rows.Next() {
		var finr int
		var penr float64
		if err := rows.Scan(&finr, &penr); err != nil {
			s.traceSQL("PopBadgeQueue", q, started, int64(len(out)), err)
			return nil, fmt.Errorf("scan AUSWEISWARTESCHLANGE: %w", err)
		}
		empNo, err := safeFloatToInt(penr)
		if err != nil {
			return nil, fmt.Errorf("invalid AWPENR %v: %w", penr, err)
		}
		out = append(out, BadgeQueueItem{CompanyID: finr, EmployeeNo: empNo})
	}
	rerr := rows.Err()
	s.traceSQL("PopBadgeQueue", q, started, int64(len(out)), rerr)
	return out, rerr
}

// PollAndClearFlag atomically clears dbo.FLAGS row flnr if currently TRUE and reports whether it was set.
func (s *MSSQLStore) PollAndClearFlag(ctx context.Context, flnr int) (bool, error) {
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return false, err
	}
	defer cancel()

	started := time.Now()
	const q = `UPDATE dbo.FLAGS SET FLW = 'FALSE' WHERE FLNR = @flnr AND UPPER(FLW) = 'TRUE'`
	res, err := s.db.ExecContext(qCtx, q, sql.Named("flnr", flnr))
	if err != nil {
		s.traceSQL("PollAndClearFlag", q, started, 0, err)
		return false, fmt.Errorf("poll FLAGS %d: %w", flnr, err)
	}
	n, err := res.RowsAffected()
	s.traceSQL("PollAndClearFlag", q, started, n, err)
	if err != nil {
		return false, fmt.Errorf("poll FLAGS %d rows affected: %w", flnr, err)
	}
	return n > 0, nil
}

// InsertBooking persists a parsed time or access booking into BUCHUNGSDATEI
// (and ZUTRITTSDATEN for access swipes), matching TimeAccess legacy bridge output.
func (s *MSSQLStore) InsertBooking(ctx context.Context, b ParsedBooking) error {
	if b.Kind == BookingKindStatus {
		return nil
	}
	// Parse badge ID as an exact non-negative base-10 int64 rather than float64
	// so badge IDs > 2^53 never lose precision and NaN/Inf/scientific/negative
	// inputs fail closed; SQL Server implicitly converts bigint to numeric/float.
	badgeNum, err := strconv.ParseInt(strings.TrimSpace(b.BadgeID), 10, 64)
	if err != nil || badgeNum < 0 {
		return fmt.Errorf("parse numeric badge ID %q for BUCHUNGSDATEI: expected non-negative integer", b.BadgeID)
	}

	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return err
	}
	defer cancel()

	finr, penr, err := s.lookupEmployeeByBadge(qCtx, b.CompanyID, b.BadgeID)
	if err != nil {
		return err
	}

	if b.Kind == BookingKindAccess {
		if err := s.insertAccessBooking(qCtx, finr, penr, b); err != nil {
			return err
		}
		errByte := strings.TrimSpace(b.ErrorByte)
		if errByte == "" {
			errByte = "0"
		}
		return s.insertBuchungsdatei(qCtx, finr, penr, badgeNum, b, errByte+";", "InsertBooking.AccessLog")
	}

	if err := s.insertBuchungsdatei(qCtx, finr, penr, badgeNum, b, timeBookingText(b.Code), "InsertBooking.Time"); err != nil {
		return err
	}
	return s.recordTimeBookingInBuzeiten(qCtx, finr, penr, b)
}

func (s *MSSQLStore) insertBuchungsdatei(ctx context.Context, finr, penr int, badgeNum int64, b ParsedBooking, bdText, traceOp string) error {
	started := time.Now()
	const q = `INSERT INTO dbo.BUCHUNGSDATEI (BDFINR, BDAUS, BDPENR, BDDATUM, BDKZ, BDTERMINAL, BDTEXT)
		VALUES (@finr, @aus, @penr, @datum, @kz, @term, @text)`
	_, err := s.db.ExecContext(ctx, q,
		sql.Named("finr", finr),
		sql.Named("aus", badgeNum),
		sql.Named("penr", penr),
		sql.Named("datum", b.Timestamp),
		sql.Named("kz", b.Code),
		sql.Named("term", b.TerminalIdx),
		sql.Named("text", bdText),
	)
	s.traceSQL(traceOp, q, started, 1, err)
	if err != nil {
		return fmt.Errorf("insert BUCHUNGSDATEI: %w", err)
	}
	return nil
}

const (
	// maxZDLNRRetries bounds per-(ZDFINR, ZDPENR, ZDZEIT) sequence probing on
	// dbo.ZUTRITTSDATEN primary-key collisions (same employee swiping multiple
	// times within the same minute) without requiring SELECT permission.
	maxZDLNRRetries      = 64
	mssqlErrPKViolation  = 2627
	mssqlErrDupKeyIndex  = 2601
	accessGrantedSQLFlag = -1
	accessCodeErr1       = 1
	accessCodeErr3       = 3
	accessCodeErr4       = 4
	accessCodeErr9       = 9
	accessCodeErr10      = 10
)

func accessZDBValue(code, errorByte string) int {
	if code == "a0" {
		return 0
	}
	switch strings.TrimSpace(errorByte) {
	case "", "0":
		return accessGrantedSQLFlag
	case "2":
		return accessCodeErr3
	case "4", "5":
		return accessCodeErr4
	case "8":
		return accessCodeErr1
	case ":":
		return accessCodeErr9
	case ">":
		return accessCodeErr10
	default:
		return 0
	}
}

func isSQLDuplicateKeyError(err error) bool {
	if err == nil {
		return false
	}
	var sqlNumErr interface{ SQLErrorNumber() int32 }
	if errors.As(err, &sqlNumErr) {
		n := sqlNumErr.SQLErrorNumber()
		return n == mssqlErrPKViolation || n == mssqlErrDupKeyIndex
	}
	msg := err.Error()
	return strings.Contains(msg, "PRIMARY KEY") || strings.Contains(msg, "duplicate key")
}

func (s *MSSQLStore) insertAccessBooking(ctx context.Context, finr, penr int, b ParsedBooking) error {
	const q = `INSERT INTO dbo.ZUTRITTSDATEN (ZDFINR, ZDPENR, ZDZEIT, ZDLNR, ZDTI, ZDB, ZDSUB)
			VALUES (@finr, @penr, @zeit, @lnr, @ti, @zdb, NULL)`
	// TimeAccess stores VB6/Access booleans in ZDB: -1 indicates access granted,
	// errorByte '3'/'4' pass through as 3/4, and 'a0' or other non-'0' bytes set 0.
	zdb := accessZDBValue(b.Code, b.ErrorByte)
	var lastErr error
	for lnr := 1; lnr <= maxZDLNRRetries; lnr++ {
		started := time.Now()
		_, err := s.db.ExecContext(ctx, q,
			sql.Named("finr", finr),
			sql.Named("penr", penr),
			sql.Named("zeit", b.Timestamp),
			sql.Named("lnr", lnr),
			sql.Named("ti", b.TerminalIdx),
			sql.Named("zdb", zdb),
		)
		s.traceSQL("InsertBooking.Access", q, started, 1, err)
		if err == nil {
			return nil
		}
		lastErr = err
		if !isSQLDuplicateKeyError(err) {
			return fmt.Errorf("insert ZUTRITTSDATEN: %w", err)
		}
	}
	return fmt.Errorf("insert ZUTRITTSDATEN after %d ZDLNR attempts: %w", maxZDLNRRetries, lastErr)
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

	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer cancel()

	started := time.Now()
	const badgeQ = `SELECT TOP 1 PEFINR, PENR FROM dbo.PERSONAL
		 WHERE LTRIM(RTRIM(CONVERT(varchar(32), CAST(PEAUSWEIS AS bigint)))) IN (@b1, @b2)
		 ORDER BY PEGUELTIG_AB DESC`
	var finr int
	var penr float64
	err = s.db.QueryRowContext(qCtx, badgeQ,
		sql.Named("b1", strings.TrimSpace(badgeID)),
		sql.Named("b2", badge),
	).Scan(&finr, &penr)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.traceSQL("LookupEmployeeByBadge", badgeQ, started, 0, nil)
			if c, convErr := strconv.Atoi(strings.TrimSpace(companyID)); convErr == nil {
				return c, 0, nil
			}
			return 0, 0, nil
		}
		s.traceSQL("LookupEmployeeByBadge", badgeQ, started, 0, err)
		return 0, 0, fmt.Errorf("lookup PERSONAL by badge: %w", err)
	}
	s.traceSQL("LookupEmployeeByBadge", badgeQ, started, 1, nil)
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

// WriteEvent records an operational event row in dbo.EREIGNIS.
func (s *MSSQLStore) WriteEvent(ctx context.Context, level int, msg string) error {
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return err
	}
	defer cancel()

	started := time.Now()
	const q = `INSERT INTO dbo.EREIGNIS (Ebene, Datum, Benutzer, Nachricht) VALUES (@lvl, GETDATE(), 'Online', @msg)`
	_, err = s.db.ExecContext(qCtx, q, sql.Named("lvl", level), sql.Named("msg", msg))
	s.traceSQL("WriteEvent", q, started, 1, err)
	if err != nil {
		return fmt.Errorf("insert EREIGNIS: %w", err)
	}
	return nil
}
