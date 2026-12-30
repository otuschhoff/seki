package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	errOutsideEmployment = 10000
	errUnknownBadge      = 10010
	errDuplicatePunch    = 10026
	errTerminalNoTime    = 10030
	errInactiveEmployee  = 10050
	errTerminalMismatch  = 10060
	errUnknownTerminal   = 10070
	maxPCClockBatch      = 100
)

type stagedPunch struct {
	CompanyKey  string
	Badge       int64
	SeqNo       int
	Timestamp   time.Time
	LineNo      int
	TerminalIdx int
	Code        string
	Extension   string
	DST         bool
}

type empMeta struct {
	CompanyID    int
	EmployeeNo   int
	HireDate     sql.NullTime
	TermDate     sql.NullTime
	ActiveFrom   sql.NullTime
	Active       bool
	TerminalRest int
}

// PCClockComponent drains dbo.STEMPELUNGEN (web/PC-clock bookings), validates
// employee and terminal eligibility, writes dbo.STEMPELFEHLER on rejection, and
// feeds valid bookings into BUCHUNGSDATEI, BUZEITEN, and DayCalc.
type PCClockComponent struct {
	sql     SQLProvider
	dayCalc *DayCalcComponent
	cfg     PCClockConfig
	loc     *time.Location
}

// NewPCClockComponent constructs a PCClockComponent.
func NewPCClockComponent(sqlStore SQLProvider, dayCalc *DayCalcComponent, cfg PCClockConfig, loc *time.Location) *PCClockComponent {
	if loc == nil {
		loc = time.Local
	}
	return &PCClockComponent{sql: sqlStore, dayCalc: dayCalc, cfg: cfg, loc: loc}
}

// ID returns the unique component identifier.
func (c *PCClockComponent) ID() string { return ComponentPCClock }

// Name returns the human-readable component name.
func (c *PCClockComponent) Name() string { return "PC-Clock & Portal Punch Poller" }

// Description explains what PCClockComponent maintains.
func (c *PCClockComponent) Description() string {
	return "Drains dbo.STEMPELUNGEN (virtual PC-clock/web punches) through validation, BUCHUNGSDATEI, BUZEITEN, and DayCalc"
}

// Run polls dbo.STEMPELUNGEN and processes any queued punches.
func (c *PCClockComponent) Run(ctx context.Context, dryRun bool, logger *slog.Logger) (RunResult, error) {
	punches, err := c.loadStagedPunches(ctx)
	if err != nil {
		return RunResult{}, err
	}
	if len(punches) == 0 {
		return RunResult{Items: 0, Summary: "dbo.STEMPELUNGEN empty"}, nil
	}

	reasons, rErr := c.loadReasonMap(ctx)
	if rErr != nil {
		logger.WarnContext(ctx, "failed loading FEHLGRUENDE; falling back to default booking keys", "err", rErr)
	}
	processed, rejected := 0, 0
	for _, p := range punches {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return RunResult{Items: processed}, fmt.Errorf("pc_clock canceled: %w", ctxErr)
		}
		rej, pErr := c.processPunch(ctx, p, reasons, dryRun, logger)
		if pErr != nil {
			return RunResult{Items: processed}, pErr
		}
		if rej {
			rejected++
		}
		processed++
	}
	return RunResult{
		Items:   processed,
		Summary: fmt.Sprintf("processed %d staged punch(es) (%d rejected to STEMPELFEHLER)", processed, rejected),
	}, nil
}

func (c *PCClockComponent) loadStagedPunches(ctx context.Context) ([]stagedPunch, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT TOP 100 LTRIM(RTRIM(STFK)), STAUS, STFO, STZEIT, STLNR,
		COALESCE(STTI, 0), COALESCE(LTRIM(RTRIM(STKZ)), ''), COALESCE(LTRIM(RTRIM(STKST)), ''), COALESCE(STSZ, 0)
		FROM dbo.STEMPELUNGEN
		ORDER BY STFK, STAUS, STFO, STSZ DESC, STZEIT, STLNR`
	rows, err := db.QueryContext(qCtx, q)
	if err != nil {
		c.sql.TraceSQL("PCClock.LoadStaged", q, started, 0, err)
		return nil, fmt.Errorf("query STEMPELUNGEN: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []stagedPunch
	for rows.Next() {
		var p stagedPunch
		var badgeFloat float64
		if err := rows.Scan(&p.CompanyKey, &badgeFloat, &p.SeqNo, &p.Timestamp, &p.LineNo, &p.TerminalIdx, &p.Code, &p.Extension, &p.DST); err != nil {
			return nil, fmt.Errorf("scan STEMPELUNGEN: %w", err)
		}
		p.Badge = int64(math.Round(badgeFloat))
		out = append(out, p)
	}
	rerr := rows.Err()
	c.sql.TraceSQL("PCClock.LoadStaged", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate STEMPELUNGEN: %w", rerr)
	}
	if len(out) > maxPCClockBatch {
		out = out[:maxPCClockBatch]
	}
	return out, nil
}

func (c *PCClockComponent) loadReasonMap(ctx context.Context) (map[string]string, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT LTRIM(RTRIM(FGNR)), COALESCE(LTRIM(RTRIM(FGBS)), '') FROM dbo.FEHLGRUENDE`
	rows, err := db.QueryContext(qCtx, q)
	if err != nil {
		c.sql.TraceSQL("PCClock.LoadReasons", q, started, 0, err)
		return nil, fmt.Errorf("query FEHLGRUENDE: %w", err)
	}
	defer func() { _ = rows.Close() }()

	m := make(map[string]string)
	for rows.Next() {
		var nr, bs string
		if err := rows.Scan(&nr, &bs); err != nil {
			return nil, fmt.Errorf("scan FEHLGRUENDE: %w", err)
		}
		if nr != "" && bs != "" {
			m[nr] = bs
		}
	}
	c.sql.TraceSQL("PCClock.LoadReasons", q, started, int64(len(m)), rows.Err())
	return m, rows.Err()
}

func (c *PCClockComponent) processPunch(ctx context.Context, p stagedPunch, reasons map[string]string, dryRun bool, logger *slog.Logger) (bool, error) {
	emp, found, err := c.lookupEmployee(ctx, p.Badge, p.Timestamp)
	if err != nil {
		return false, err
	}
	isAccess := p.Code == "A0" || p.Code == "a0"
	errCode, valErr := c.validatePunch(ctx, p, emp, found, isAccess)
	if valErr != nil {
		return false, valErr
	}
	if errCode != 0 {
		if dryRun {
			logger.InfoContext(ctx, "pc_clock dry-run would reject punch", "badge", p.Badge, "code", p.Code, "err_code", errCode)
			return true, nil
		}
		if err := c.writeErrorAndDelete(ctx, p, errCode); err != nil {
			return true, err
		}
		return true, nil
	}
	if dryRun {
		logger.DebugContext(ctx, "pc_clock dry-run would accept punch", "finr", emp.CompanyID, "penr", emp.EmployeeNo, "code", p.Code, "ts", p.Timestamp)
		return false, nil
	}

	if err := c.commitPunch(ctx, emp, p, reasons, isAccess, logger); err != nil {
		return false, err
	}
	return false, c.deleteStagedPunch(ctx, p)
}

func (c *PCClockComponent) validatePunch(ctx context.Context, p stagedPunch, emp empMeta, found, isAccess bool) (int, error) {
	if !found {
		return errUnknownBadge, nil
	}
	day := time.Date(p.Timestamp.Year(), p.Timestamp.Month(), p.Timestamp.Day(), 0, 0, 0, 0, c.loc)
	if emp.HireDate.Valid && day.Before(emp.HireDate.Time) {
		return errOutsideEmployment, nil
	}
	if emp.TermDate.Valid && emp.TermDate.Time.Year() > 1900 && day.After(emp.TermDate.Time) {
		return errOutsideEmployment, nil
	}
	if isAccess {
		return 0, nil
	}
	if !emp.Active || (emp.ActiveFrom.Valid && day.Before(emp.ActiveFrom.Time)) {
		return errInactiveEmployee, nil
	}
	termErr, err := c.validateTerminal(ctx, p.TerminalIdx, emp.TerminalRest)
	if err != nil || termErr != 0 {
		return termErr, err
	}
	if c.cfg.RejectDuplicates {
		dup, dupErr := c.hasDuplicatePunch(ctx, emp.CompanyID, emp.EmployeeNo, day, p.Timestamp.Format("15:04"))
		if dupErr != nil {
			return 0, dupErr
		}
		if dup {
			return errDuplicatePunch, nil
		}
	}
	return 0, nil
}

func (c *PCClockComponent) lookupEmployee(ctx context.Context, badge int64, ts time.Time) (empMeta, bool, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return empMeta{}, false, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT TOP 1 PEFINR, PENR, PEEIN, PEAUS, PEAKAB, COALESCE(PEAKTIV, 0), COALESCE(PETERMINAL, 0)
		FROM dbo.PERSONAL
		WHERE CAST(PEAUSWEIS AS bigint) = @badge AND PEGUELTIG_AB <= @ts
		ORDER BY PEGUELTIG_AB DESC`
	var e empMeta
	var penr float64
	var akt int
	err = db.QueryRowContext(qCtx, q, sql.Named("badge", badge), sql.Named("ts", ts)).Scan(
		&e.CompanyID, &penr, &e.HireDate, &e.TermDate, &e.ActiveFrom, &akt, &e.TerminalRest,
	)
	if errors.Is(err, sql.ErrNoRows) {
		c.sql.TraceSQL("PCClock.LookupEmployee", q, started, 0, nil)
		return empMeta{}, false, nil
	}
	c.sql.TraceSQL("PCClock.LookupEmployee", q, started, 1, err)
	if err != nil {
		return empMeta{}, false, fmt.Errorf("lookup PERSONAL by badge: %w", err)
	}
	e.EmployeeNo = int(math.Round(penr))
	e.Active = akt != 0
	return e, true, nil
}

func (c *PCClockComponent) validateTerminal(ctx context.Context, termIdx, empTermRest int) (int, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return 0, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT COALESCE(TESTAMM, 0) FROM dbo.TERMINALS WHERE TEINDEX = @idx`
	var stamm int
	err = db.QueryRowContext(qCtx, q, sql.Named("idx", termIdx)).Scan(&stamm)
	if errors.Is(err, sql.ErrNoRows) {
		c.sql.TraceSQL("PCClock.ValidateTerm", q, started, 0, nil)
		return errUnknownTerminal, nil
	}
	c.sql.TraceSQL("PCClock.ValidateTerm", q, started, 1, err)
	if err != nil {
		return 0, fmt.Errorf("query TERMINALS %d: %w", termIdx, err)
	}
	if stamm == 0 {
		return errTerminalNoTime, nil
	}
	if empTermRest > 0 && empTermRest != termIdx {
		return c.checkTerminalGroupRestriction(ctx, termIdx, empTermRest)
	}
	return 0, nil
}

func (c *PCClockComponent) checkTerminalGroupRestriction(ctx context.Context, termIdx, empTermRest int) (int, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return 0, err
	}
	defer cancel()

	const q = `SELECT COALESCE(TEART,''), COALESCE(TEGRUPPE,'') FROM dbo.TERMINALS WHERE TEINDEX = @idx`
	var art, grp string
	if scanErr := db.QueryRowContext(qCtx, q, sql.Named("idx", empTermRest)).Scan(&art, &grp); scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("query terminal group %d: %w", empTermRest, scanErr)
	}
	if !strings.EqualFold(strings.TrimSpace(art), "Gruppe") {
		return errTerminalMismatch, nil
	}
	target := strconv.Itoa(termIdx)
	for tok := range strings.SplitSeq(grp, ",") {
		if strings.TrimSpace(tok) == target {
			return 0, nil
		}
	}
	return errTerminalMismatch, nil
}

func (c *PCClockComponent) hasDuplicatePunch(ctx context.Context, finr, penr int, day time.Time, hhmm string) (bool, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return false, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT COUNT(*) FROM dbo.BUZEITEN
		WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag AND COALESCE(BZLKZ,0) = 0
		  AND (COALESCE(BZUK,'') = @hhmm OR COALESCE(BZUG,'') = @hhmm)`
	var cnt int
	err = db.QueryRowContext(qCtx, q,
		sql.Named("finr", finr), sql.Named("penr", penr),
		sql.Named("tag", day), sql.Named("hhmm", hhmm),
	).Scan(&cnt)
	c.sql.TraceSQL("PCClock.CheckDup", q, started, int64(cnt), err)
	if err != nil {
		return false, fmt.Errorf("check duplicate punch: %w", err)
	}
	return cnt > 0, nil
}

func (c *PCClockComponent) commitPunch(ctx context.Context, emp empMeta, p stagedPunch, reasons map[string]string, isAccess bool, logger *slog.Logger) error {
	const bdQ = `INSERT INTO dbo.BUCHUNGSDATEI (BDFINR, BDAUS, BDPENR, BDDATUM, BDKZ, BDTERMINAL, BDTEXT)
		VALUES (@finr, @aus, @penr, @datum, @kz, @term, @text)`
	if err := execTraced(ctx, c.sql, "PCClock.InsertBuchungsdatei", bdQ,
		sql.Named("finr", emp.CompanyID), sql.Named("aus", p.Badge), sql.Named("penr", emp.EmployeeNo),
		sql.Named("datum", p.Timestamp), sql.Named("kz", p.Code), sql.Named("term", p.TerminalIdx),
		sql.Named("text", p.Extension),
	); err != nil {
		return err
	}
	if isAccess {
		return c.insertAccessRow(ctx, emp.CompanyID, emp.EmployeeNo, p)
	}

	day := time.Date(p.Timestamp.Year(), p.Timestamp.Month(), p.Timestamp.Day(), 0, 0, 0, 0, c.loc)
	hhmm := p.Timestamp.Format("15:04")
	bzbs := "A"
	if mapped, ok := reasons[p.Code]; ok && mapped != "" {
		bzbs = mapped
	}
	if err := c.upsertBuzeiten(ctx, emp.CompanyID, emp.EmployeeNo, day, hhmm, p.Code, bzbs, p.TerminalIdx); err != nil {
		return err
	}
	if p.Code == "B1" {
		// Clear expired active absence-reason records when employee clocks back in.
		const clrQ = `DELETE FROM dbo.FEHLGRUENDEAKTIV
			WHERE FAFINR = @finr AND FAPENR = @penr AND (FADAT <= @tag OR FADATX <= @tag)`
		_ = execTraced(ctx, c.sql, "PCClock.ClearActiveReason", clrQ,
			sql.Named("finr", emp.CompanyID), sql.Named("penr", emp.EmployeeNo), sql.Named("tag", day),
		)
	}
	if c.dayCalc != nil {
		return c.dayCalc.RecalculateDay(ctx, emp.CompanyID, emp.EmployeeNo, day, false, logger)
	}
	return nil
}

func (c *PCClockComponent) insertAccessRow(ctx context.Context, finr, penr int, p stagedPunch) error {
	zdb := AccessZDBValue(p.Code, p.Extension)
	const insQ = `INSERT INTO dbo.ZUTRITTSDATEN (ZDFINR, ZDPENR, ZDZEIT, ZDLNR, ZDTI, ZDB, ZDSUB)
		VALUES (@finr, @penr, @zeit, @lnr, @ti, @zdb, NULL)`
	var lastErr error
	for lnr := 1; lnr <= maxSeqInsertRetries; lnr++ {
		err := execTraced(ctx, c.sql, "PCClock.InsertZutritt", insQ,
			sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("zeit", p.Timestamp),
			sql.Named("lnr", lnr), sql.Named("ti", p.TerminalIdx), sql.Named("zdb", zdb),
		)
		if err == nil {
			if zdb == zdbGranted {
				return c.updateAccessPresence(ctx, finr, penr, p.TerminalIdx, p.Timestamp)
			}
			return nil
		}
		lastErr = err
		if !isDuplicateKeyErr(err) {
			return err
		}
	}
	return fmt.Errorf("insert ZUTRITTSDATEN after %d retries: %w", maxSeqInsertRetries, lastErr)
}

func (c *PCClockComponent) updateAccessPresence(ctx context.Context, finr, penr, termIdx int, ts time.Time) error {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return err
	}
	defer cancel()

	const roleQ = `SELECT COALESCE(LTRIM(RTRIM(TEZAULESER)), '') FROM dbo.TERMINALS WHERE TEINDEX = @idx`
	var role string
	if scanErr := db.QueryRowContext(qCtx, roleQ, sql.Named("idx", termIdx)).Scan(&role); scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("query TEZAULESER %d: %w", termIdx, scanErr)
	}
	switch strings.ToUpper(role) {
	case "A":
		return execTraced(ctx, c.sql, "PCClock.PresenceExit",
			`DELETE FROM dbo.ZKTAUE_ANWESEND WHERE ZSFINR = @finr AND ZSPENR = @penr`,
			sql.Named("finr", finr), sql.Named("penr", penr),
		)
	case "E":
		const upQ = `UPDATE dbo.ZKTAUE_ANWESEND SET ZSLAE = @ts, ZSTE = @te WHERE ZSFINR = @finr AND ZSPENR = @penr;
			IF @@ROWCOUNT = 0
				INSERT INTO dbo.ZKTAUE_ANWESEND (ZSFINR, ZSPENR, ZSLAE, ZSTE) VALUES (@finr, @penr, @ts, @te);`
		return execTraced(ctx, c.sql, "PCClock.PresenceEntry", upQ,
			sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("ts", ts), sql.Named("te", termIdx),
		)
	default:
		return nil
	}
}

func (c *PCClockComponent) upsertBuzeiten(ctx context.Context, finr, penr int, day time.Time, hhmm, code, bzbs string, termIdx int) error {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return err
	}
	defer cancel()

	const findQ = `SELECT TOP 1 BZLNR, COALESCE(BZAK, COALESCE(BZUK, ''))
		FROM dbo.BUZEITEN
		WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag AND COALESCE(BZLKZ,0) = 0
		  AND COALESCE(BZUG,'') = '' AND COALESCE(BZAG,'') = ''
		ORDER BY BZLNR DESC`
	var openLnr int
	var openAK string
	hasOpen := db.QueryRowContext(qCtx, findQ,
		sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("tag", day),
	).Scan(&openLnr, &openAK) == nil

	if (code == "B2" || code == "B0") && hasOpen {
		inM, ok1 := ParseHHMM(openAK)
		outM, ok2 := ParseHHMM(hhmm)
		ist := ""
		if ok1 && ok2 && outM >= inM {
			ist = FormatHHMM(outM - inM)
		}
		const updQ = `UPDATE dbo.BUZEITEN SET BZUG = @out, BZAG = @out, BZIST = @ist
			WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag AND BZLNR = @lnr`
		return execTraced(ctx, c.sql, "PCClock.CloseBuzeiten", updQ,
			sql.Named("out", hhmm), sql.Named("ist", ist),
			sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("tag", day), sql.Named("lnr", openLnr),
		)
	}

	if hasOpen && code != "B1" && code != "B0" {
		inM, ok1 := ParseHHMM(openAK)
		outM, ok2 := ParseHHMM(hhmm)
		ist := ""
		if ok1 && ok2 && outM >= inM {
			ist = FormatHHMM(outM - inM)
		}
		const updQ = `UPDATE dbo.BUZEITEN SET BZUG = @out, BZAG = @out, BZIST = @ist
			WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag AND BZLNR = @lnr`
		if closeErr := execTraced(ctx, c.sql, "PCClock.CloseBeforeReason", updQ,
			sql.Named("out", hhmm), sql.Named("ist", ist),
			sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("tag", day), sql.Named("lnr", openLnr),
		); closeErr != nil {
			return closeErr
		}
	}

	const nextQ = `SELECT COALESCE(MAX(BZLNR), 0) + 1 FROM dbo.BUZEITEN WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag`
	inStr, outStr := hhmm, ""
	if code == "B2" {
		inStr, outStr = "", hhmm
	}
	const insQ = `INSERT INTO dbo.BUZEITEN
		(BZFINR, BZPENR, BZTAG, BZLNR, BZUK, BZUG, BZAK, BZAG, BZIST, BZBS, BZLKZ, BZTP2, BZPAUSE, BZNV, BZM, BZFT, BZBEM, BZAEND, BZDGE, BZAGP, BZGAZ, BZPRO, BZTERMINAL)
		VALUES (@finr, @penr, @tag, @lnr, @uk, @ug, @ak, @ag, '', @bs, 0, 0, '00:00', '00:00', 'A', 0, '', '', 0, 0, 0, 0, @term)`
	return retrySeqInsert(ctx, "PCClock.InsertBuzeiten",
		func() (int, error) {
			var nextLnr int
			if scanErr := db.QueryRowContext(qCtx, nextQ,
				sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("tag", day),
			).Scan(&nextLnr); scanErr != nil {
				return 0, fmt.Errorf("next BZLNR: %w", scanErr)
			}
			return nextLnr, nil
		},
		func(seq int) error {
			return execTraced(ctx, c.sql, "PCClock.InsertBuzeiten", insQ,
				sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("tag", day), sql.Named("lnr", seq),
				sql.Named("uk", inStr), sql.Named("ug", outStr), sql.Named("ak", inStr), sql.Named("ag", outStr),
				sql.Named("bs", bzbs), sql.Named("term", termIdx),
			)
		},
	)
}

func (c *PCClockComponent) writeErrorAndDelete(ctx context.Context, p stagedPunch, errCode int) error {
	const insQ = `INSERT INTO dbo.STEMPELFEHLER
		(SFOK, SFFK, SFAUS, SFFO, SFZEIT, SFLNR, SFTI, SFKZ, SFKST, SFFENR, SFSZ)
		VALUES (0, @fk, @aus, @fo, @zeit, @lnr, @ti, @kz, @kst, @fenr, @sz)`
	seq := p.LineNo
	if seq <= 0 {
		seq = 1
	}
	if err := retrySeqInsert(ctx, "PCClock.InsertStempelfehler",
		func() (int, error) {
			cur := seq
			seq++
			return cur, nil
		},
		func(lnr int) error {
			return execTraced(ctx, c.sql, "PCClock.InsertStempelfehler", insQ,
				sql.Named("fk", p.CompanyKey), sql.Named("aus", p.Badge), sql.Named("fo", p.SeqNo),
				sql.Named("zeit", p.Timestamp), sql.Named("lnr", lnr), sql.Named("ti", p.TerminalIdx),
				sql.Named("kz", p.Code), sql.Named("kst", p.Extension), sql.Named("fenr", errCode), sql.Named("sz", p.DST),
			)
		},
	); err != nil {
		return err
	}
	return c.deleteStagedPunch(ctx, p)
}

func (c *PCClockComponent) deleteStagedPunch(ctx context.Context, p stagedPunch) error {
	const delQ = `DELETE FROM dbo.STEMPELUNGEN
		WHERE STFK = @fk AND STAUS = @aus AND STFO = @fo AND STZEIT = @zeit AND STLNR = @lnr`
	return execTraced(ctx, c.sql, "PCClock.DeleteStaged", delQ,
		sql.Named("fk", p.CompanyKey), sql.Named("aus", p.Badge), sql.Named("fo", p.SeqNo),
		sql.Named("zeit", p.Timestamp), sql.Named("lnr", p.LineNo),
	)
}
