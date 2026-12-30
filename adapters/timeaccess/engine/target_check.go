package engine

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"math"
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

// Run executes target-time backfill and table housekeeping.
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

	created := 0
	for _, emp := range emps {
		n, empErr := c.backfillEmployeeRange(ctx, emp.CompanyID, emp.EmployeeNo, startDay, endDay, dryRun)
		if empErr != nil {
			return RunResult{Items: created}, empErr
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
			return RunResult{Items: created}, err
		}
	}

	verb := "backfilled"
	if dryRun {
		verb = "dry-run found"
	}
	return RunResult{
		Items:   created,
		Summary: fmt.Sprintf("%s %d missing booking day(s) across %d employee(s); housekeeping pruned %d row(s)", verb, created, len(emps), pruned),
	}, nil
}

func (c *TargetCheckComponent) loadActiveEmployeeIDs(ctx context.Context, asOf time.Time) ([]BadgeTarget, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT P1.PEFINR, P1.PENR
		FROM dbo.PERSONAL P1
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

	var out []BadgeTarget
	for rows.Next() {
		var finr int
		var penr float64
		if err := rows.Scan(&finr, &penr); err != nil {
			return nil, fmt.Errorf("scan active employee: %w", err)
		}
		out = append(out, BadgeTarget{CompanyID: finr, EmployeeNo: int(math.Round(penr))})
	}
	rerr := rows.Err()
	c.sql.TraceSQL("TargetCheck.LoadEmployees", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate active employees: %w", rerr)
	}
	return out, nil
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
