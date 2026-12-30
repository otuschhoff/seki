package engine

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"
)

const flagTargetCheck = 5

// TargetCheckComponent implements nightly Sollzeitpruefung (ensuring BUCHUNGEN
// and TARIFBEARBEITUNGEN exist for non-swipe days like vacations, sick leave,
// and holidays) plus periodic audit-table deduplication and log pruning.
type TargetCheckComponent struct {
	sql     SQLProvider
	dayCalc *DayCalcComponent
	cfg     TargetCheckConfig
	loc     *time.Location
}

// NewTargetCheckComponent constructs a TargetCheckComponent.
func NewTargetCheckComponent(sqlStore SQLProvider, dayCalc *DayCalcComponent, cfg TargetCheckConfig, loc *time.Location) *TargetCheckComponent {
	if loc == nil {
		loc = time.Local
	}
	return &TargetCheckComponent{sql: sqlStore, dayCalc: dayCalc, cfg: cfg, loc: loc}
}

// ID returns the unique component identifier.
func (c *TargetCheckComponent) ID() string { return ComponentTargetCheck }

// Name returns the human-readable component name.
func (c *TargetCheckComponent) Name() string { return "Nightly Target-Time Check & Housekeeping" }

// Description explains what TargetCheckComponent maintains.
func (c *TargetCheckComponent) Description() string {
	return "Backfills missing BUCHUNGEN/TARIFBEARBEITUNGEN for non-swipe days, syncs holidays, and prunes/deduplicates audit tables"
}

type activeEmpHoliday struct {
	CompanyID    int
	EmployeeNo   int
	HolidayGroup int
}

// Run executes holiday calendar sync, target-time backfill, and table housekeeping.
func (c *TargetCheckComponent) Run(ctx context.Context, dryRun bool, logger *slog.Logger) (RunResult, error) {
	now := time.Now().In(c.loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, c.loc)
	startDay := today.AddDate(0, -c.cfg.LookbackMonths, 0)
	endDay := today.AddDate(0, 0, -1)
	if c.cfg.IncludeToday {
		endDay = today
	}

	emps, err := c.loadActiveEmployeeIDs(ctx, endDay)
	if err != nil {
		return RunResult{}, err
	}
	holDates, err := c.loadHolidayDates(ctx, startDay, endDay)
	if err != nil {
		return RunResult{}, err
	}

	created, holSynced := 0, 0
	for _, emp := range emps {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return RunResult{Items: created + holSynced}, fmt.Errorf("target_check canceled: %w", ctxErr)
		}
		if dates := holDates[emp.HolidayGroup]; len(dates) > 0 {
			hs, hErr := c.syncEmployeeHolidays(ctx, emp.CompanyID, emp.EmployeeNo, dates, dryRun)
			if hErr != nil {
				return RunResult{Items: created + holSynced}, hErr
			}
			holSynced += hs
		}
		n, empErr := c.backfillEmployeeRange(ctx, emp.CompanyID, emp.EmployeeNo, startDay, endDay, dryRun)
		if empErr != nil {
			return RunResult{Items: created + holSynced}, empErr
		}
		created += n
	}

	pruned := int64(0)
	if !dryRun {
		var pErr error
		pruned, pErr = c.runHousekeeping(ctx, now)
		if pErr != nil {
			logger.WarnContext(ctx, "housekeeping query returned warning", "err", pErr)
		}
		if err := c.updateWatermark(ctx, now); err != nil {
			return RunResult{Items: created + holSynced}, err
		}
	}

	verb := "backfilled"
	if dryRun {
		verb = "dry-run found"
	}
	return RunResult{
		Items:   created + holSynced,
		Summary: fmt.Sprintf("%s %d missing booking day(s) and %d holiday(s) across %d employee(s); housekeeping pruned %d row(s)", verb, created, holSynced, len(emps), pruned),
	}, nil
}

func (c *TargetCheckComponent) loadActiveEmployeeIDs(ctx context.Context, asOf time.Time) ([]activeEmpHoliday, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT P1.PEFINR, P1.PENR, COALESCE(NULLIF(P1.PEFEIER, 0), F.FIFEIER, 0)
		FROM dbo.PERSONAL P1
		LEFT JOIN dbo.FIRMEN F ON F.FINR = P1.PEFINR
		WHERE P1.PEGUELTIG_AB = (
			SELECT MAX(P2.PEGUELTIG_AB) FROM dbo.PERSONAL P2
			WHERE P2.PEFINR = P1.PEFINR AND P2.PENR = P1.PENR AND P2.PEGUELTIG_AB <= @asof
		)
		AND COALESCE(P1.PEAKTIV, 0) <> 0
		AND (P1.PEAUS IS NULL OR P1.PEAUS = '1900-01-01' OR P1.PEAUS >= @asof)
		ORDER BY P1.PEFINR, P1.PENR`
	rows, err := db.QueryContext(qCtx, q, sql.Named("asof", asOf))
	if err != nil {
		c.sql.TraceSQL("TargetCheck.LoadEmployees", q, started, 0, err)
		return nil, fmt.Errorf("query active employees: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []activeEmpHoliday
	for rows.Next() {
		var finr, holGrp int
		var penr float64
		if err := rows.Scan(&finr, &penr, &holGrp); err != nil {
			return nil, fmt.Errorf("scan active employee: %w", err)
		}
		out = append(out, activeEmpHoliday{CompanyID: finr, EmployeeNo: int(math.Round(penr)), HolidayGroup: holGrp})
	}
	rerr := rows.Err()
	c.sql.TraceSQL("TargetCheck.LoadEmployees", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate active employees: %w", rerr)
	}
	return out, nil
}

func (c *TargetCheckComponent) loadHolidayDates(ctx context.Context, from, to time.Time) (map[int][]time.Time, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT FELNR, FEDATUM FROM dbo.FEIERTAGE WHERE FEDATUM >= @from AND FEDATUM <= @to ORDER BY FELNR, FEDATUM`
	rows, err := db.QueryContext(qCtx, q, sql.Named("from", from), sql.Named("to", to))
	if err != nil {
		c.sql.TraceSQL("TargetCheck.LoadHolidays", q, started, 0, err)
		return nil, fmt.Errorf("query FEIERTAGE: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[int][]time.Time)
	var cnt int64
	for rows.Next() {
		var grp int
		var d time.Time
		if scanErr := rows.Scan(&grp, &d); scanErr != nil {
			return nil, fmt.Errorf("scan FEIERTAGE: %w", scanErr)
		}
		out[grp] = append(out[grp], d)
		cnt++
	}
	c.sql.TraceSQL("TargetCheck.LoadHolidays", q, started, cnt, rows.Err())
	return out, rows.Err()
}

func (c *TargetCheckComponent) syncEmployeeHolidays(ctx context.Context, finr, penr int, dates []time.Time, dryRun bool) (int, error) {
	if len(dates) == 0 {
		return 0, nil
	}
	fromStr := dates[0].Format(dayDateLayout)
	toStr := dates[len(dates)-1].Format(dayDateLayout)
	existing, err := c.loadOccupiedCalendarDays(ctx, finr, penr, fromStr, toStr)
	if err != nil {
		return 0, err
	}

	synced := 0
	const insQ = `UPDATE dbo.PERSONENKALENDER SET PKBS1 = 'FG'
		WHERE PKFINR = @finr AND PKPENR = @penr AND PKDATUM = @datum AND COALESCE(LTRIM(RTRIM(PKBS1)), '') = '';
		IF @@ROWCOUNT = 0 AND NOT EXISTS (SELECT 1 FROM dbo.PERSONENKALENDER WHERE PKFINR = @finr AND PKPENR = @penr AND PKDATUM = @datum)
			INSERT INTO dbo.PERSONENKALENDER (PKFINR, PKPENR, PKDATUM, PKBS1, PKBS2, PKWF1, PKWF2)
			VALUES (@finr, @penr, @datum, 'FG', '', '', '');`
	for _, d := range dates {
		datum := d.Format(dayDateLayout)
		if existing[datum] {
			continue
		}
		if dryRun {
			synced++
			continue
		}
		if err := execTraced(ctx, c.sql, "TargetCheck.SyncHoliday", insQ,
			sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("datum", datum),
		); err != nil {
			return synced, err
		}
		synced++
	}
	return synced, nil
}

func (c *TargetCheckComponent) loadOccupiedCalendarDays(ctx context.Context, finr, penr int, fromStr, toStr string) (map[string]bool, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT PKDATUM FROM dbo.PERSONENKALENDER
		WHERE PKFINR = @finr AND PKPENR = @penr AND PKDATUM >= @from AND PKDATUM <= @to
		  AND COALESCE(LTRIM(RTRIM(PKBS1)), '') <> ''`
	rows, err := db.QueryContext(qCtx, q,
		sql.Named("finr", finr), sql.Named("penr", penr),
		sql.Named("from", fromStr), sql.Named("to", toStr),
	)
	if err != nil {
		c.sql.TraceSQL("TargetCheck.OccupiedCalDays", q, started, 0, err)
		return nil, fmt.Errorf("query PERSONENKALENDER range: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]bool)
	for rows.Next() {
		var datum string
		if scanErr := rows.Scan(&datum); scanErr != nil {
			return nil, fmt.Errorf("scan PKDATUM: %w", scanErr)
		}
		out[strings.TrimSpace(datum)] = true
	}
	c.sql.TraceSQL("TargetCheck.OccupiedCalDays", q, started, int64(len(out)), rows.Err())
	return out, rows.Err()
}

func (c *TargetCheckComponent) backfillEmployeeRange(ctx context.Context, finr, penr int, startDay, endDay time.Time, dryRun bool) (int, error) {
	if c.dayCalc == nil {
		return 0, nil
	}
	existing, err := c.loadExistingBookingDays(ctx, finr, penr, startDay, endDay)
	if err != nil {
		return 0, err
	}

	created := 0
	for d := startDay; !d.After(endDay); d = d.AddDate(0, 0, 1) {
		if existing[d.Format(dayDateLayout)] {
			continue
		}
		_, _, inserted, ensErr := c.dayCalc.EnsureBookingDay(ctx, finr, penr, d, dryRun)
		if ensErr != nil {
			return created, ensErr
		}
		if inserted {
			created++
			if !dryRun && c.cfg.QueueTariff {
				if qErr := c.dayCalc.queueTarifDay(ctx, finr, penr, d); qErr != nil {
					return created, qErr
				}
			}
		}
	}
	return created, nil
}

func (c *TargetCheckComponent) loadExistingBookingDays(ctx context.Context, finr, penr int, startDay, endDay time.Time) (map[string]bool, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT BUTAG FROM dbo.BUCHUNGEN
		WHERE BUFINR = @finr AND BUPENR = @penr AND BUTAG >= @from AND BUTAG <= @to`
	rows, err := db.QueryContext(qCtx, q,
		sql.Named("finr", finr), sql.Named("penr", penr),
		sql.Named("from", startDay), sql.Named("to", endDay),
	)
	if err != nil {
		c.sql.TraceSQL("TargetCheck.ExistingDays", q, started, 0, err)
		return nil, fmt.Errorf("query existing BUCHUNGEN days: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]bool)
	for rows.Next() {
		var tag time.Time
		if err := rows.Scan(&tag); err != nil {
			return nil, fmt.Errorf("scan existing BUTAG: %w", err)
		}
		out[tag.Format(dayDateLayout)] = true
	}
	c.sql.TraceSQL("TargetCheck.ExistingDays", q, started, int64(len(out)), rows.Err())
	return out, rows.Err()
}

func (c *TargetCheckComponent) runHousekeeping(ctx context.Context, now time.Time) (int64, error) {
	var total int64
	notifCutoff := now.AddDate(0, 0, -c.cfg.NotificationRetentionDays)
	logCutoff := now.AddDate(0, 0, -c.cfg.LogRetentionDays)

	queries := []struct {
		op   string
		sql  string
		args []any
	}{
		{
			op:   "TargetCheck.PruneAntragNotif",
			sql:  `DELETE FROM dbo.ANTRAGSNOTIFICATION WHERE NOTDATUM < @cutoff`,
			args: []any{sql.Named("cutoff", notifCutoff)},
		},
		{
			op:   "TargetCheck.PruneBookingNotif",
			sql:  `DELETE FROM dbo.BUCHUNGSANTRAGNOTIFICATION WHERE NOTDATUM < @cutoff`,
			args: []any{sql.Named("cutoff", notifCutoff)},
		},
		{
			op:   "TargetCheck.PruneSettingsLog",
			sql:  `DELETE FROM dbo.EINSTELLUNG_LOG WHERE ELOGTIME < @cutoff`,
			args: []any{sql.Named("cutoff", logCutoff)},
		},
		{
			op:   "TargetCheck.PruneOrgLog",
			sql:  `DELETE FROM dbo.ORDNUNGSMERKMALEBESCHRAENKUNG_LOG WHERE LogTime < @cutoff`,
			args: []any{sql.Named("cutoff", logCutoff)},
		},
		{
			op: "TargetCheck.DedupLaenderungen",
			sql: `WITH Dupes AS (
				SELECT LALNR, ROW_NUMBER() OVER (
					PARTITION BY LABZFINR, LABZPENR, LABZTAG, LABZLKZ, LABZAK, LABZAG, LABZBS, LABZLNR
					ORDER BY LALNR
				) AS rn
				FROM dbo.LAENDERUNGEN WHERE LABZBS = 'FG'
			)
			DELETE TOP (@lim) FROM Dupes WHERE rn > 1`,
			args: []any{sql.Named("lim", c.cfg.DeduplicateLimit)},
		},
		{
			op: "TargetCheck.DedupLaenderungenPausen",
			sql: `WITH Dupes AS (
				SELECT LALNR, ROW_NUMBER() OVER (
					PARTITION BY LABPFINR, LABPPENR, LABPTAG, LABPLKZ, LABPVON, LABPBIS, LABPLNR
					ORDER BY LALNR
				) AS rn
				FROM dbo.LAENDERUNGENPAUSEN WHERE COALESCE(LABPAEND, '') = ''
			)
			DELETE TOP (@lim) FROM Dupes WHERE rn > 1`,
			args: []any{sql.Named("lim", c.cfg.DeduplicateLimit)},
		},
	}

	var firstErr error
	for _, q := range queries {
		n, err := execTracedCount(ctx, c.sql, q.op, q.sql, q.args...)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		total += n
	}
	return total, firstErr
}

func (c *TargetCheckComponent) updateWatermark(ctx context.Context, now time.Time) error {
	const q = `UPDATE dbo.FLAGS SET FLW = @val WHERE FLNR = @nr`
	return execTraced(ctx, c.sql, "TargetCheck.UpdateFlag", q,
		sql.Named("val", now.Format("200601021504")),
		sql.Named("nr", flagTargetCheck),
	)
}
