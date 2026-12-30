package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

const (
	workflowLevelToBook  = -1
	workflowLevelExpired = -2
	workflowLevelBooked  = -100
	workflowSystemActor  = -1
)

type absenceRequest struct {
	ID             int64
	CompanyID      int
	EmployeeNo     int
	FromDate       time.Time
	ToDate         time.Time
	BookingKey     string
	TargetLevel    int
	CancelTargetID sql.NullInt64
	Reason         string
	SkipSat        bool
	SkipSun        bool
	SkipHoliday    bool
}

type bookingCorrectionRequest struct {
	ID         int64
	CompanyID  int
	EmployeeNo int
	Day        time.Time
	LastActor  int64
}

type bookingTagEdit struct {
	OrigSeq    int
	Deleted    bool
	NextDay    bool
	CalcIn     string
	CalcOut    string
	Note       string
	BookingKey string
	ManualFlag string
}

type bookingPauseEdit struct {
	OrigSeq    int
	Deleted    bool
	FromHHMM   string
	ToHHMM     string
	Note       string
	ManualFlag string
}

// PortalWorkflowComponent commits approved absence requests (dbo.ANTRAEGE) and
// manual time/break correction requests (dbo.BUCHUNGSANTRAEGE), and auto-expires
// unacted requests older than ExpiryDays.
type PortalWorkflowComponent struct {
	sql     SQLProvider
	dayCalc *DayCalcComponent
	cfg     PortalWorkflowConfig
	loc     *time.Location
}

// NewPortalWorkflowComponent constructs a PortalWorkflowComponent.
func NewPortalWorkflowComponent(sqlStore SQLProvider, dayCalc *DayCalcComponent, cfg PortalWorkflowConfig, loc *time.Location) *PortalWorkflowComponent {
	if loc == nil {
		loc = time.Local
	}
	return &PortalWorkflowComponent{sql: sqlStore, dayCalc: dayCalc, cfg: cfg, loc: loc}
}

// ID returns the unique component identifier.
func (c *PortalWorkflowComponent) ID() string { return ComponentPortalWorkflow }

// Name returns the human-readable component name.
func (c *PortalWorkflowComponent) Name() string { return "Portal Workflow Committer" }

// Description explains what PortalWorkflowComponent maintains.
func (c *PortalWorkflowComponent) Description() string {
	return "Commits approved ANTRAEGE (absences/cancellations) and BUCHUNGSANTRAEGE (time/break corrections) and expires stale requests"
}

// Run executes expiry + absence commit + booking-correction commit.
func (c *PortalWorkflowComponent) Run(ctx context.Context, dryRun bool, logger *slog.Logger) (RunResult, error) {
	expired, err := c.expireStaleRequests(ctx, dryRun, logger)
	if err != nil {
		return RunResult{}, err
	}
	absBooked, err := c.commitAbsenceRequests(ctx, dryRun, logger)
	if err != nil {
		return RunResult{Items: expired}, err
	}
	corrBooked, err := c.commitBookingCorrections(ctx, dryRun, logger)
	if err != nil {
		return RunResult{Items: expired + absBooked}, err
	}
	total := expired + absBooked + corrBooked
	if total == 0 {
		return RunResult{Items: 0, Summary: "no pending portal workflow actions"}, nil
	}
	verb := "committed"
	if dryRun {
		verb = "dry-run found"
	}
	return RunResult{
		Items:   total,
		Summary: fmt.Sprintf("%s %d absence(s), %d time correction(s), %d expired", verb, absBooked, corrBooked, expired),
	}, nil
}

func (c *PortalWorkflowComponent) expireStaleRequests(ctx context.Context, dryRun bool, logger *slog.Logger) (int, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return 0, err
	}
	defer cancel()

	cutoff := time.Now().In(c.loc).AddDate(0, 0, -c.cfg.ExpiryDays)
	started := time.Now()
	const q = `SELECT A.ANID FROM dbo.ANTRAEGE A
		WHERE A.ANAKTUELLEEBENE >= 0
		  AND EXISTS (
			SELECT 1 FROM dbo.ANTRAGBEARBEITUNGHISTORY H
			WHERE H.ABHANTRAGSID = A.ANID
			GROUP BY H.ABHANTRAGSID
			HAVING MAX(H.ABHDATUM) <= @cutoff
		  )`
	rows, err := db.QueryContext(qCtx, q, sql.Named("cutoff", cutoff))
	if err != nil {
		c.sql.TraceSQL("Workflow.FindExpired", q, started, 0, err)
		return 0, fmt.Errorf("query expired ANTRAEGE: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var ids []int64
	for rows.Next() {
		var id int64
		if scanErr := rows.Scan(&id); scanErr != nil {
			return 0, fmt.Errorf("scan expired ANID: %w", scanErr)
		}
		ids = append(ids, id)
	}
	if rerr := rows.Err(); rerr != nil {
		return 0, fmt.Errorf("iterate expired ANTRAEGE: %w", rerr)
	}
	c.sql.TraceSQL("Workflow.FindExpired", q, started, int64(len(ids)), nil)

	if dryRun {
		if len(ids) > 0 {
			logger.InfoContext(ctx, "portal_workflow dry-run would expire requests", "count", len(ids))
		}
		return len(ids), nil
	}
	for _, id := range ids {
		const updQ = `UPDATE dbo.ANTRAEGE SET ANAKTUELLEEBENE = @lvl WHERE ANID = @id`
		if err := execTraced(ctx, c.sql, "Workflow.ExpireAntrag", updQ,
			sql.Named("lvl", workflowLevelExpired), sql.Named("id", id),
		); err != nil {
			return 0, err
		}
		if err := c.insertAbsenceHistory(ctx, id, workflowLevelExpired, "Expired automatically"); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

func (c *PortalWorkflowComponent) commitAbsenceRequests(ctx context.Context, dryRun bool, logger *slog.Logger) (int, error) {
	reqs, err := c.loadReadyAbsenceRequests(ctx)
	if err != nil {
		return 0, err
	}
	if dryRun {
		if len(reqs) > 0 {
			logger.InfoContext(ctx, "portal_workflow dry-run would commit absence requests", "count", len(reqs))
		}
		return len(reqs), nil
	}
	for _, r := range reqs {
		if err := c.applyOneAbsenceRequest(ctx, r, logger); err != nil {
			return 0, err
		}
	}
	return len(reqs), nil
}

func (c *PortalWorkflowComponent) loadReadyAbsenceRequests(ctx context.Context) ([]absenceRequest, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT ANID, ANFINR, ANPENR, ANDATUMVON, ANDATUMBIS,
		COALESCE(LTRIM(RTRIM(ANBUCHUNGSSCHLUESSEL)), ''), COALESCE(ANZIELEBENE, -100),
		ANSTORNID, COALESCE(ANGRUND, ''), COALESCE(ANSAMSTAG, 0), COALESCE(ANSONNTAG, 0), COALESCE(ANFEIERTAG, 0)
		FROM dbo.ANTRAEGE
		WHERE ANAKTUELLEEBENE = @lvl
		ORDER BY ANID`
	rows, err := db.QueryContext(qCtx, q, sql.Named("lvl", workflowLevelToBook))
	if err != nil {
		c.sql.TraceSQL("Workflow.LoadAbsences", q, started, 0, err)
		return nil, fmt.Errorf("query ANTRAEGE to book: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []absenceRequest
	for rows.Next() {
		var r absenceRequest
		var penr int64
		var incSat, incSun, incHol bool
		if err := rows.Scan(
			&r.ID, &r.CompanyID, &penr, &r.FromDate, &r.ToDate,
			&r.BookingKey, &r.TargetLevel, &r.CancelTargetID, &r.Reason, &incSat, &incSun, &incHol,
		); err != nil {
			return nil, fmt.Errorf("scan ANTRAEGE: %w", err)
		}
		r.EmployeeNo = int(penr)
		r.SkipSat = !incSat
		r.SkipSun = !incSun
		r.SkipHoliday = !incHol
		out = append(out, r)
	}
	rerr := rows.Err()
	c.sql.TraceSQL("Workflow.LoadAbsences", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate ANTRAEGE: %w", rerr)
	}
	return out, nil
}

func (c *PortalWorkflowComponent) shouldSkipAbsenceDay(ctx context.Context, r absenceRequest, d time.Time, isCancel bool) (bool, error) {
	if (d.Weekday() == time.Saturday && r.SkipSat) || (d.Weekday() == time.Sunday && r.SkipSun) {
		return true, nil
	}
	if !isCancel && r.SkipHoliday {
		return c.isCalendarHoliday(ctx, r.CompanyID, r.EmployeeNo, d)
	}
	return false, nil
}

func (c *PortalWorkflowComponent) applyOneAbsenceRequest(ctx context.Context, r absenceRequest, logger *slog.Logger) error {
	isCancel := r.CancelTargetID.Valid && r.CancelTargetID.Int64 > 0
	from := time.Date(r.FromDate.Year(), r.FromDate.Month(), r.FromDate.Day(), 0, 0, 0, 0, c.loc)
	to := time.Date(r.ToDate.Year(), r.ToDate.Month(), r.ToDate.Day(), 0, 0, 0, 0, c.loc)

	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("portal_workflow canceled: %w", ctxErr)
		}
		skip, skipErr := c.shouldSkipAbsenceDay(ctx, r, d, isCancel)
		if skipErr != nil {
			return skipErr
		}
		if skip {
			continue
		}
		pkKey := r.BookingKey
		if isCancel {
			pkKey = ""
		}
		if err := c.upsertCalendarKey(ctx, r.CompanyID, r.EmployeeNo, d, pkKey); err != nil {
			return err
		}
		if c.dayCalc != nil {
			if err := c.dayCalc.RecalculateDay(ctx, r.CompanyID, r.EmployeeNo, d, false, logger); err != nil {
				return err
			}
		}
	}

	targetLvl := r.TargetLevel
	if targetLvl == 0 {
		targetLvl = workflowLevelBooked
	}
	const updQ = `UPDATE dbo.ANTRAEGE SET ANAKTUELLEEBENE = @lvl WHERE ANID = @id`
	if err := execTraced(ctx, c.sql, "Workflow.MarkAbsenceBooked", updQ,
		sql.Named("lvl", targetLvl), sql.Named("id", r.ID),
	); err != nil {
		return err
	}
	return c.insertAbsenceHistory(ctx, r.ID, targetLvl, "Booked")
}

func (c *PortalWorkflowComponent) isCalendarHoliday(ctx context.Context, finr, penr int, day time.Time) (bool, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return false, err
	}
	defer cancel()
	const q = `SELECT COALESCE(LTRIM(RTRIM(PKBS1)), '') FROM dbo.PERSONENKALENDER
		WHERE PKFINR = @finr AND PKPENR = @penr AND PKDATUM = @datum`
	var bs string
	if scanErr := db.QueryRowContext(qCtx, q,
		sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("datum", day.Format(dayDateLayout)),
	).Scan(&bs); scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("query PERSONENKALENDER holiday: %w", scanErr)
	}
	return strings.EqualFold(bs, "FG"), nil
}

func (c *PortalWorkflowComponent) upsertCalendarKey(ctx context.Context, finr, penr int, day time.Time, key string) error {
	const q = `UPDATE dbo.PERSONENKALENDER SET PKBS1 = @bs
		WHERE PKFINR = @finr AND PKPENR = @penr AND PKDATUM = @datum;
		IF @@ROWCOUNT = 0
			INSERT INTO dbo.PERSONENKALENDER (PKFINR, PKPENR, PKDATUM, PKBS1, PKBS2, PKWF1, PKWF2)
			VALUES (@finr, @penr, @datum, @bs, '', '', '');`
	return execTraced(ctx, c.sql, "Workflow.UpsertCalendar", q,
		sql.Named("bs", strings.TrimSpace(key)),
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("datum", day.Format(dayDateLayout)),
	)
}

func (c *PortalWorkflowComponent) insertAbsenceHistory(ctx context.Context, reqID int64, level int, note string) error {
	const q = `INSERT INTO dbo.ANTRAGBEARBEITUNGHISTORY
		(ABHANTRAGSID, ABHBEARBEITERWBID, ABHGRUND, ABHDATUM, ABHEBENE)
		VALUES (@id, @actor, @note, GETDATE(), @lvl)`
	return execTraced(ctx, c.sql, "Workflow.InsertAbsenceHist", q,
		sql.Named("id", reqID), sql.Named("actor", workflowSystemActor),
		sql.Named("note", note), sql.Named("lvl", level),
	)
}

func (c *PortalWorkflowComponent) commitBookingCorrections(ctx context.Context, dryRun bool, logger *slog.Logger) (int, error) {
	reqs, err := c.loadReadyBookingCorrections(ctx)
	if err != nil {
		return 0, err
	}
	if dryRun {
		if len(reqs) > 0 {
			logger.InfoContext(ctx, "portal_workflow dry-run would commit booking corrections", "count", len(reqs))
		}
		return len(reqs), nil
	}
	for _, r := range reqs {
		if err := c.applyOneBookingCorrection(ctx, r, logger); err != nil {
			return 0, err
		}
	}
	return len(reqs), nil
}

func (c *PortalWorkflowComponent) loadReadyBookingCorrections(ctx context.Context) ([]bookingCorrectionRequest, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT BAID, BAFINR, BAPENR, BATAG, COALESCE(BALETZTEBEARBEITUNG, -1)
		FROM dbo.BUCHUNGSANTRAEGE
		WHERE BAAKTUELLEEBENE = @lvl
		ORDER BY BAID`
	rows, err := db.QueryContext(qCtx, q, sql.Named("lvl", workflowLevelToBook))
	if err != nil {
		c.sql.TraceSQL("Workflow.LoadCorrections", q, started, 0, err)
		return nil, fmt.Errorf("query BUCHUNGSANTRAEGE: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []bookingCorrectionRequest
	for rows.Next() {
		var r bookingCorrectionRequest
		var penr int64
		if err := rows.Scan(&r.ID, &r.CompanyID, &penr, &r.Day, &r.LastActor); err != nil {
			return nil, fmt.Errorf("scan BUCHUNGSANTRAEGE: %w", err)
		}
		r.EmployeeNo = int(penr)
		r.Day = time.Date(r.Day.Year(), r.Day.Month(), r.Day.Day(), 0, 0, 0, 0, c.loc)
		out = append(out, r)
	}
	rerr := rows.Err()
	c.sql.TraceSQL("Workflow.LoadCorrections", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate BUCHUNGSANTRAEGE: %w", rerr)
	}
	return out, nil
}

func (c *PortalWorkflowComponent) applyOneBookingCorrection(ctx context.Context, r bookingCorrectionRequest, logger *slog.Logger) error {
	tags, err := c.loadCorrectionTagEdits(ctx, r.ID)
	if err != nil {
		return err
	}
	pauses, err := c.loadCorrectionPauseEdits(ctx, r.ID)
	if err != nil {
		return err
	}
	stamp := "portal / " + time.Now().In(c.loc).Format("02.01.2006 15:04:05")

	for _, te := range tags {
		if err := c.applyTagEdit(ctx, r, te, stamp); err != nil {
			return err
		}
	}
	for _, pe := range pauses {
		if err := c.applyPauseEdit(ctx, r, pe, stamp); err != nil {
			return err
		}
	}
	if c.dayCalc != nil {
		if err := c.dayCalc.RecalculateDay(ctx, r.CompanyID, r.EmployeeNo, r.Day, false, logger); err != nil {
			return err
		}
	}
	const clearErrQ = `UPDATE dbo.BUCHUNGEN SET BUFEHLER = 0
		WHERE BUFINR = @finr AND BUPENR = @penr AND BUTAG = @tag
		  AND NOT EXISTS (
			SELECT 1 FROM dbo.BUCHUNGSANTRAEGE
			WHERE BAFINR = @finr AND BAPENR = @penr AND BATAG = @tag
			  AND BAAKTUELLEEBENE >= 0 AND BAID <> @id
		  )`
	if err := execTraced(ctx, c.sql, "Workflow.ClearDayError", clearErrQ,
		sql.Named("finr", r.CompanyID), sql.Named("penr", r.EmployeeNo),
		sql.Named("tag", r.Day), sql.Named("id", r.ID),
	); err != nil {
		return err
	}

	const updQ = `UPDATE dbo.BUCHUNGSANTRAEGE SET BAAKTUELLEEBENE = @lvl WHERE BAID = @id`
	if err := execTraced(ctx, c.sql, "Workflow.MarkCorrectionBooked", updQ,
		sql.Named("lvl", workflowLevelBooked), sql.Named("id", r.ID),
	); err != nil {
		return err
	}
	const histQ = `INSERT INTO dbo.BUCHUNGSANTRAEGEHISTORY
		(BUHANTRAGSID, BUHBEARBEITERWBID, BUHDATUM, BUHEBENE)
		VALUES (@id, @actor, GETDATE(), @lvl)`
	return execTraced(ctx, c.sql, "Workflow.InsertCorrectionHist", histQ,
		sql.Named("id", r.ID), sql.Named("actor", workflowSystemActor), sql.Named("lvl", workflowLevelBooked),
	)
}

func (c *PortalWorkflowComponent) loadCorrectionTagEdits(ctx context.Context, reqID int64) ([]bookingTagEdit, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	const q = `SELECT BATURSPRUNG, COALESCE(BATLOESCHEN,0), COALESCE(BATFOLGETAG,0),
		COALESCE(BATABRKOMMEN,''), COALESCE(BATABRGEHEN,''), COALESCE(CAST(BATBEMERKUNG AS nvarchar(255)),''),
		COALESCE(LTRIM(RTRIM(BATBS)),'A'), COALESCE(BATM,'M')
		FROM dbo.BUCHUNGSANTRAEGETAG
		WHERE BATBAID = @id AND COALESCE(BATABGELEHNT,0) = 0
		ORDER BY BATURSPRUNG`
	rows, err := db.QueryContext(qCtx, q, sql.Named("id", reqID))
	if err != nil {
		return nil, fmt.Errorf("query BUCHUNGSANTRAEGETAG: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []bookingTagEdit
	for rows.Next() {
		var e bookingTagEdit
		if err := rows.Scan(&e.OrigSeq, &e.Deleted, &e.NextDay, &e.CalcIn, &e.CalcOut, &e.Note, &e.BookingKey, &e.ManualFlag); err != nil {
			return nil, fmt.Errorf("scan BUCHUNGSANTRAEGETAG: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (c *PortalWorkflowComponent) loadCorrectionPauseEdits(ctx context.Context, reqID int64) ([]bookingPauseEdit, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	const q = `SELECT BAPURSPRUNG, COALESCE(BAPLOESCHEN,0), COALESCE(BAPVON,''), COALESCE(BAPBIS,''),
		COALESCE(CAST(BAPBEMERKUNG AS nvarchar(255)),''), COALESCE(BAPM,'M')
		FROM dbo.BUCHUNGSANTRAEGEPAUSE
		WHERE BAPBAID = @id AND COALESCE(BAPABGELEHNT,0) = 0
		ORDER BY BAPURSPRUNG`
	rows, err := db.QueryContext(qCtx, q, sql.Named("id", reqID))
	if err != nil {
		return nil, fmt.Errorf("query BUCHUNGSANTRAEGEPAUSE: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []bookingPauseEdit
	for rows.Next() {
		var e bookingPauseEdit
		if err := rows.Scan(&e.OrigSeq, &e.Deleted, &e.FromHHMM, &e.ToHHMM, &e.Note, &e.ManualFlag); err != nil {
			return nil, fmt.Errorf("scan BUCHUNGSANTRAEGEPAUSE: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (c *PortalWorkflowComponent) applyTagEdit(ctx context.Context, r bookingCorrectionRequest, te bookingTagEdit, stamp string) error {
	lkz := 0
	if te.Deleted {
		lkz = 1
	}
	ft := 0
	if te.NextDay {
		ft = 1
	}
	if te.OrigSeq > 0 {
		const updQ = `UPDATE dbo.BUZEITEN
			SET BZAK = @ak, BZAG = @ag, BZBS = @bs, BZLKZ = @lkz, BZFT = @ft, BZM = @m, BZBEM = @bem, BZAEND = @aend
			WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag AND BZLNR = @lnr`
		return execTraced(ctx, c.sql, "Workflow.UpdateBuzeiten", updQ,
			sql.Named("ak", te.CalcIn), sql.Named("ag", te.CalcOut), sql.Named("bs", te.BookingKey),
			sql.Named("lkz", lkz), sql.Named("ft", ft), sql.Named("m", te.ManualFlag),
			sql.Named("bem", te.Note), sql.Named("aend", stamp),
			sql.Named("finr", r.CompanyID), sql.Named("penr", r.EmployeeNo), sql.Named("tag", r.Day), sql.Named("lnr", te.OrigSeq),
		)
	}
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return err
	}
	defer cancel()
	const nextQ = `SELECT COALESCE(MAX(BZLNR), 0) + 1 FROM dbo.BUZEITEN WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag`
	const insQ = `INSERT INTO dbo.BUZEITEN
		(BZFINR, BZPENR, BZTAG, BZLNR, BZUK, BZUG, BZAK, BZAG, BZIST, BZBS, BZLKZ, BZTP2, BZPAUSE, BZNV, BZM, BZFT, BZBEM, BZAEND, BZDGE, BZAGP, BZGAZ, BZPRO, BZTERMINAL)
		VALUES (@finr, @penr, @tag, @lnr, '', '', @ak, @ag, '', @bs, @lkz, 0, '00:00', '00:00', @m, @ft, @bem, @aend, 0, 0, 0, 0, 0)`
	return retrySeqInsert(ctx, "Workflow.InsertBuzeiten",
		func() (int, error) {
			var nextLnr int
			if scanErr := db.QueryRowContext(qCtx, nextQ,
				sql.Named("finr", r.CompanyID), sql.Named("penr", r.EmployeeNo), sql.Named("tag", r.Day),
			).Scan(&nextLnr); scanErr != nil {
				return 0, fmt.Errorf("next BZLNR for workflow: %w", scanErr)
			}
			return nextLnr, nil
		},
		func(seq int) error {
			return execTraced(ctx, c.sql, "Workflow.InsertBuzeiten", insQ,
				sql.Named("finr", r.CompanyID), sql.Named("penr", r.EmployeeNo), sql.Named("tag", r.Day), sql.Named("lnr", seq),
				sql.Named("ak", te.CalcIn), sql.Named("ag", te.CalcOut), sql.Named("bs", te.BookingKey),
				sql.Named("lkz", lkz), sql.Named("m", te.ManualFlag), sql.Named("ft", ft),
				sql.Named("bem", te.Note), sql.Named("aend", stamp),
			)
		},
	)
}

func (c *PortalWorkflowComponent) applyPauseEdit(ctx context.Context, r bookingCorrectionRequest, pe bookingPauseEdit, stamp string) error {
	lkz := 0
	if pe.Deleted {
		lkz = 1
	}
	dur := zeroHHMM
	if fMin, ok1 := ParseHHMM(pe.FromHHMM); ok1 {
		if tMin, ok2 := ParseHHMM(pe.ToHHMM); ok2 && tMin >= fMin {
			dur = FormatHHMM(tMin - fMin)
		}
	}
	if pe.OrigSeq > 0 {
		const updQ = `UPDATE dbo.BUPAUSEN
			SET BPVON = @von, BPBIS = @bis, BPZEIT = @zeit, BPLKZ = @lkz, BPM = @m, BPBEM = @bem, BPAEND = @aend
			WHERE BPFINR = @finr AND BPPENR = @penr AND BPTAG = @tag AND BPLNR = @lnr`
		return execTraced(ctx, c.sql, "Workflow.UpdateBupausen", updQ,
			sql.Named("von", pe.FromHHMM), sql.Named("bis", pe.ToHHMM), sql.Named("zeit", dur),
			sql.Named("lkz", lkz), sql.Named("m", pe.ManualFlag), sql.Named("bem", pe.Note), sql.Named("aend", stamp),
			sql.Named("finr", r.CompanyID), sql.Named("penr", r.EmployeeNo), sql.Named("tag", r.Day), sql.Named("lnr", pe.OrigSeq),
		)
	}
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return err
	}
	defer cancel()
	const nextQ = `SELECT COALESCE(MAX(BPLNR), 0) + 1 FROM dbo.BUPAUSEN WHERE BPFINR = @finr AND BPPENR = @penr AND BPTAG = @tag`
	const insQ = `INSERT INTO dbo.BUPAUSEN
		(BPFINR, BPPENR, BPTAG, BPLNR, BPVON, BPBIS, BPZEIT, BPTP2, BPM, BPBEM, BPAEND, BPLKZ, BPBZID, BPZUS)
		VALUES (@finr, @penr, @tag, @lnr, @von, @bis, @zeit, 0, @m, @bem, @aend, @lkz, 0, 0)`
	return retrySeqInsert(ctx, "Workflow.InsertBupausen",
		func() (int, error) {
			var nextLnr int
			if scanErr := db.QueryRowContext(qCtx, nextQ,
				sql.Named("finr", r.CompanyID), sql.Named("penr", r.EmployeeNo), sql.Named("tag", r.Day),
			).Scan(&nextLnr); scanErr != nil {
				return 0, fmt.Errorf("next BPLNR for workflow: %w", scanErr)
			}
			return nextLnr, nil
		},
		func(seq int) error {
			return execTraced(ctx, c.sql, "Workflow.InsertBupausen", insQ,
				sql.Named("finr", r.CompanyID), sql.Named("penr", r.EmployeeNo), sql.Named("tag", r.Day), sql.Named("lnr", seq),
				sql.Named("von", pe.FromHHMM), sql.Named("bis", pe.ToHHMM), sql.Named("zeit", dur),
				sql.Named("m", pe.ManualFlag), sql.Named("bem", pe.Note), sql.Named("aend", stamp), sql.Named("lkz", lkz),
			)
		},
	)
}
