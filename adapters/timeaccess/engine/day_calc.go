package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	dayDateLayout    = "20060102"
	daySweepLookback = 2
	maxQueuedDays    = 2048
	halfDayDivisor   = 2
)

// WorkInterval models one active row from dbo.BUZEITEN.
type WorkInterval struct {
	SeqNo      int
	RawIn      string
	RawOut     string
	CalcIn     string
	CalcOut    string
	Actual     string
	BookingKey string
	NextDay    bool
	NoBreak    bool
	NoActual   bool
	NoFrame    bool
	NoRounding bool
}

// BreakRule models one threshold break rule from dbo.PAUSEN.
type BreakRule struct {
	Name        string
	DurationMin int
	Threshold   int // work minutes required before deducting DurationMin
	WindowStart int // -1 if unconstrained
	WindowEnd   int // -1 if unconstrained
}

// RoundingRule models a daily rounding/cap rule from dbo.RUNDUNGEN.
type RoundingRule struct {
	Target   string // "I" = Istzeit (daily actual time)
	FromMin  int
	ToMin    int
	Action   string // "B" = Begrenzen (cap at FromMin)
	NewMode  int
	GraceMin int
}

// DayPlan models an active row from dbo.TAGESPLAENE.
type DayPlan struct {
	ID            int
	TargetMin     int
	FrameStartMin int // -1 if unset
	FrameEndMin   int // -1 if unset
	BreakGroupID  int
	RoundingID    int
	TripStartHHMM string
	TripEndHHMM   string
}

// DayKey identifies a single employee-day needing daily recalculation.
type DayKey struct {
	CompanyID  int
	EmployeeNo int
	Day        time.Time
}

// DayCalcInput holds all inputs needed to deterministically compute a booking day.
type DayCalcInput struct {
	Day               time.Time
	IsPastDay         bool
	Plan              DayPlan
	Intervals         []WorkInterval
	BreakRules        []BreakRule
	RoundingRules     []RoundingRule
	FullDayAbsence    bool // e.g. UG, FG, KG, HA from PERSONENKALENDER
	HalfDayAbsence    bool // e.g. UH, FH, FLh
	NoBreakKeys       map[string]bool
	NoActualTimeKeys  map[string]bool
	ExistingTargetMin int // overrides Plan.TargetMin when >= 0
}

// BreakEntry is a calculated statutory break row to persist in dbo.BUPAUSEN.
type BreakEntry struct {
	SeqNo       int
	FromHHMM    string
	ToHHMM      string
	DurationMin int
}

// DayCalcOutput contains the computed BUCHUNGEN summary, BUPAUSEN rows, and
// updated interval actual/uncredited durations.
type DayCalcOutput struct {
	TargetMin       int
	GrossWorkMin    int
	BreakMin        int
	ActualMin       int
	BalanceMin      int
	UncreditedMin   int
	ErrorCode       int
	Breaks          []BreakEntry
	UpdatedActual   map[int]string // SeqNo -> BZIST
	UpdatedUncredit map[int]string // SeqNo -> BZNV
}

type daySpan struct {
	start, end int
	noBreak    bool
	noActual   bool
}

// ComputeDaySummary deterministically evaluates frame clamping, statutory
// threshold breaks (crediting clocked inter-interval gaps), daily actual-time
// rounding/capping, and BUCHUNGEN balance totals.
func ComputeDaySummary(in DayCalcInput) DayCalcOutput {
	targetMin := in.Plan.TargetMin
	if in.ExistingTargetMin >= 0 {
		targetMin = in.ExistingTargetMin
	}
	out := DayCalcOutput{
		TargetMin:       targetMin,
		UpdatedActual:   make(map[int]string, len(in.Intervals)),
		UpdatedUncredit: make(map[int]string, len(in.Intervals)),
	}

	spans, openPunch := buildDaySpans(in, &out)
	breakEligibleMin := 0
	for _, sp := range spans {
		dur := sp.end - sp.start
		if !sp.noActual {
			out.GrossWorkMin += dur
		}
		if !sp.noBreak && !sp.noActual {
			breakEligibleMin += dur
		}
	}

	out.BreakMin, out.Breaks = computeStatutoryBreak(spans, breakEligibleMin, in.BreakRules)
	actualMin := max(out.GrossWorkMin-out.BreakMin, 0)
	actualMin = applyCalendarAbsenceCredit(actualMin, targetMin, in.FullDayAbsence, in.HalfDayAbsence)
	actualMin, capNV := applyDailyRounding(actualMin, in.RoundingRules)
	out.UncreditedMin += capNV
	out.ActualMin = actualMin
	out.BalanceMin = actualMin - targetMin
	if openPunch && in.IsPastDay {
		out.ErrorCode = 1
	}
	return out
}

func buildDaySpans(in DayCalcInput, out *DayCalcOutput) ([]daySpan, bool) {
	spans := make([]daySpan, 0, len(in.Intervals))
	openPunch := false
	for _, iv := range in.Intervals {
		sp, ok := normalizeIntervalSpan(iv, in, out)
		if !ok {
			openPunch = true
			continue
		}
		spans = append(spans, sp)
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	return spans, openPunch
}

func normalizeIntervalSpan(iv WorkInterval, in DayCalcInput, out *DayCalcOutput) (daySpan, bool) {
	cIn, okIn := ParseHHMM(firstNonEmpty(iv.CalcIn, iv.RawIn))
	rawOutStr := firstNonEmpty(iv.CalcOut, iv.RawOut)
	// Business-trip auto-end (TAGESPLAENE.TADG): when an open 'D' interval has
	// no explicit return punch and the day plan specifies a default trip end
	// after CalcIn, close it virtually at TADG.
	if rawOutStr == "" && okIn && strings.EqualFold(iv.BookingKey, "D") && in.Plan.TripEndHHMM != "" {
		if dgEnd, okDG := ParseHHMM(in.Plan.TripEndHHMM); okDG && dgEnd >= cIn {
			rawOutStr = in.Plan.TripEndHHMM
		}
	}
	cOut, okOut := ParseHHMM(rawOutStr)
	if !okIn || !okOut {
		return daySpan{}, false
	}
	if iv.NextDay && cOut < cIn {
		cOut += minutesPerDay
	}
	if !iv.NoFrame {
		if in.Plan.FrameStartMin >= 0 && cIn < in.Plan.FrameStartMin {
			cIn = in.Plan.FrameStartMin
		}
		if in.Plan.FrameEndMin >= 0 && cOut > in.Plan.FrameEndMin {
			cOut = in.Plan.FrameEndMin
		}
	}
	if cOut < cIn {
		cOut = cIn
	}
	istMin := cOut - cIn
	out.UpdatedActual[iv.SeqNo] = FormatHHMM(istMin)

	nvMin := calcIntervalUncredited(iv, istMin)
	out.UpdatedUncredit[iv.SeqNo] = FormatHHMM(nvMin)
	out.UncreditedMin += nvMin

	return daySpan{
		start:    cIn,
		end:      cOut,
		noBreak:  iv.NoBreak || in.NoBreakKeys[iv.BookingKey],
		noActual: iv.NoActual || in.NoActualTimeKeys[iv.BookingKey],
	}, true
}

func calcIntervalUncredited(iv WorkInterval, istMin int) int {
	rawIn, okRawIn := ParseHHMM(iv.RawIn)
	rawOut, okRawOut := ParseHHMM(iv.RawOut)
	if !okRawIn || !okRawOut {
		return 0
	}
	if iv.NextDay && rawOut < rawIn {
		rawOut += minutesPerDay
	}
	if rawDiff := rawOut - rawIn; rawDiff > istMin {
		return rawDiff - istMin
	}
	return 0
}

func computeStatutoryBreak(spans []daySpan, breakEligibleMin int, rulesIn []BreakRule) (int, []BreakEntry) {
	clockedGapMin := 0
	for i := 1; i < len(spans); i++ {
		if gap := spans[i].start - spans[i-1].end; gap > 0 {
			clockedGapMin += gap
		}
	}

	rules := append([]BreakRule(nil), rulesIn...)
	sort.Slice(rules, func(i, j int) bool { return rules[i].Threshold < rules[j].Threshold })

	requiredBreak := 0
	for _, r := range rules {
		requiredBreak += evaluateBreakRule(r, breakEligibleMin, spans)
	}
	remaining := max(requiredBreak-clockedGapMin, 0)
	if remaining == 0 || len(spans) == 0 {
		return 0, nil
	}
	anchor := spans[len(spans)-1].end
	fromMin := max(anchor-remaining, spans[0].start)
	return remaining, []BreakEntry{{
		SeqNo:       1,
		FromHHMM:    FormatHHMM(fromMin % minutesPerDay),
		ToHHMM:      FormatHHMM((fromMin + remaining) % minutesPerDay),
		DurationMin: remaining,
	}}
}

func evaluateBreakRule(r BreakRule, breakEligibleMin int, spans []daySpan) int {
	if r.DurationMin <= 0 || breakEligibleMin <= r.Threshold {
		return 0
	}
	deduct := min(r.DurationMin, breakEligibleMin-r.Threshold)
	if r.WindowStart < 0 || r.WindowEnd <= r.WindowStart {
		return deduct
	}
	winOverlap := 0
	for _, sp := range spans {
		if !sp.noBreak && !sp.noActual {
			winOverlap += OverlapMinutes(sp.start, sp.end, r.WindowStart, r.WindowEnd)
		}
	}
	if winOverlap <= 0 {
		return 0
	}
	return min(deduct, winOverlap)
}

func applyCalendarAbsenceCredit(actualMin, targetMin int, fullAbs, halfAbs bool) int {
	switch {
	case fullAbs && actualMin == 0:
		return targetMin
	case halfAbs:
		return actualMin + targetMin/halfDayDivisor
	default:
		return actualMin
	}
}

func applyDailyRounding(actualMin int, rules []RoundingRule) (int, int) {
	extraNV := 0
	for _, rr := range rules {
		if strings.EqualFold(rr.Target, "I") && strings.EqualFold(rr.Action, "B") && actualMin > rr.FromMin && actualMin <= rr.ToMin {
			extraNV += actualMin - rr.FromMin
			actualMin = rr.FromMin
		}
	}
	return actualMin, extraNV
}

func firstNonEmpty(a, b string) string {
	if s := strings.TrimSpace(a); s != "" {
		return s
	}
	return strings.TrimSpace(b)
}

type dayRuleCache struct {
	mu         sync.Mutex
	plans      map[string]DayPlan
	breakRules map[int][]BreakRule
	roundRules map[int][]RoundingRule
	expiresAt  time.Time
}

const (
	dayRuleCacheTTL        = 30 * time.Second
	maxDayRuleCacheEntries = 2048
)

func (dc *dayRuleCache) resetIfExpired(now time.Time) {
	if now.Before(dc.expiresAt) && dc.plans != nil && len(dc.plans) < maxDayRuleCacheEntries {
		return
	}
	dc.plans = make(map[string]DayPlan)
	dc.breakRules = make(map[int][]BreakRule)
	dc.roundRules = make(map[int][]RoundingRule)
	dc.expiresAt = now.Add(dayRuleCacheTTL)
}

// DayCalcComponent computes daily dbo.BUCHUNGEN summaries and statutory
// dbo.BUPAUSEN breaks from dbo.BUZEITEN, dbo.TAGESPLAENE, and dbo.PAUSEN.
type DayCalcComponent struct {
	sql     SQLProvider
	cfg     DayCalcConfig
	loc     *time.Location
	noBreak map[string]bool
	noAct   map[string]bool
	cache   dayRuleCache

	mu    sync.Mutex
	queue []DayKey
}

// NewDayCalcComponent constructs a DayCalcComponent backed by sqlStore.
func NewDayCalcComponent(sqlStore SQLProvider, cfg DayCalcConfig, loc *time.Location) *DayCalcComponent {
	if loc == nil {
		loc = time.Local
	}
	nb := make(map[string]bool, len(cfg.NoBreakKeys))
	for _, k := range cfg.NoBreakKeys {
		if s := strings.TrimSpace(k); s != "" {
			nb[s] = true
		}
	}
	na := make(map[string]bool, len(cfg.NoActualTimeKeys))
	for _, k := range cfg.NoActualTimeKeys {
		if s := strings.TrimSpace(k); s != "" {
			na[s] = true
		}
	}
	return &DayCalcComponent{
		sql:     sqlStore,
		cfg:     cfg,
		loc:     loc,
		noBreak: nb,
		noAct:   na,
	}
}

// ID returns the unique component identifier.
func (c *DayCalcComponent) ID() string { return ComponentDayCalc }

// Name returns the human-readable component name.
func (c *DayCalcComponent) Name() string { return "Daily Time & Break Engine" }

// Description explains what DayCalcComponent maintains.
func (c *DayCalcComponent) Description() string {
	return "Maintains dbo.BUCHUNGEN daily totals, statutory dbo.BUPAUSEN breaks, and TAGESPLAENE rounding/caps"
}

// EnqueueDay marks a specific employee-day for recalculation on the next run.
func (c *DayCalcComponent) EnqueueDay(finr, penr int, day time.Time) {
	if penr <= 0 {
		return
	}
	norm := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, c.loc)
	key := DayKey{CompanyID: finr, EmployeeNo: penr, Day: norm}
	c.mu.Lock()
	defer c.mu.Unlock()
	if slices.Contains(c.queue, key) {
		return
	}
	if len(c.queue) >= maxQueuedDays {
		c.queue = c.queue[1:]
	}
	c.queue = append(c.queue, key)
}

func (c *DayCalcComponent) drainQueue() []DayKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.queue) == 0 {
		return nil
	}
	out := c.queue
	c.queue = nil
	return out
}

// Run recalculates queued employee-days and sweeps recent booking days with
// active BUZEITEN intervals.
func (c *DayCalcComponent) Run(ctx context.Context, dryRun bool, logger *slog.Logger) (RunResult, error) {
	keys := c.drainQueue()
	swept, err := c.findRecentActiveDays(ctx)
	if err != nil {
		return RunResult{}, err
	}
	for _, k := range swept {
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return RunResult{Items: 0, Summary: "no active booking days to recalculate"}, nil
	}

	processed := 0
	for _, k := range keys {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return RunResult{Items: processed}, fmt.Errorf("day_calc canceled: %w", ctxErr)
		}
		if err := c.RecalculateDay(ctx, k.CompanyID, k.EmployeeNo, k.Day, dryRun, logger); err != nil {
			return RunResult{Items: processed}, err
		}
		processed++
	}
	mode := "updated"
	if dryRun {
		mode = "dry-run evaluated"
	}
	return RunResult{
		Items:   processed,
		Summary: fmt.Sprintf("%s %d employee-day(s)", mode, processed),
	}, nil
}

func (c *DayCalcComponent) findRecentActiveDays(ctx context.Context) ([]DayKey, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	now := time.Now().In(c.loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, c.loc)
	since := today.AddDate(0, 0, -daySweepLookback)
	started := time.Now()
	const q = `SELECT DISTINCT BZFINR, BZPENR, BZTAG
		FROM dbo.BUZEITEN
		WHERE BZTAG >= @since AND BZTAG <= @today AND COALESCE(BZLKZ, 0) = 0
		ORDER BY BZTAG, BZFINR, BZPENR`
	rows, err := db.QueryContext(qCtx, q, sql.Named("since", since), sql.Named("today", today))
	if err != nil {
		c.sql.TraceSQL("DayCalc.RecentDays", q, started, 0, err)
		return nil, fmt.Errorf("query recent BUZEITEN days: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []DayKey
	for rows.Next() {
		var finr int
		var penr float64
		var tag time.Time
		if err := rows.Scan(&finr, &penr, &tag); err != nil {
			return nil, fmt.Errorf("scan recent BUZEITEN day: %w", err)
		}
		out = append(out, DayKey{
			CompanyID:  finr,
			EmployeeNo: int(math.Round(penr)),
			Day:        time.Date(tag.Year(), tag.Month(), tag.Day(), 0, 0, 0, 0, c.loc),
		})
	}
	rerr := rows.Err()
	c.sql.TraceSQL("DayCalc.RecentDays", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate recent BUZEITEN days: %w", rerr)
	}
	return out, nil
}

// EnsureBookingDay creates a dbo.BUCHUNGEN row for (finr, penr, day) if missing,
// resolving the scheduled day plan from PERSONAL -> WOCHENPLAENE -> TAGESPLAENE.
func (c *DayCalcComponent) EnsureBookingDay(ctx context.Context, finr, penr int, day time.Time, dryRun bool) (int, int, bool, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return 0, 0, false, err
	}
	defer cancel()

	started := time.Now()
	const checkQ = `SELECT TOP 1 COALESCE(BUTP, 0), COALESCE(BUSOLL, '00:00')
		FROM dbo.BUCHUNGEN
		WHERE BUFINR = @finr AND BUPENR = @penr AND BUTAG = @tag`
	var tp int
	var sollStr string
	err = db.QueryRowContext(qCtx, checkQ,
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
	).Scan(&tp, &sollStr)
	if err == nil {
		c.sql.TraceSQL("DayCalc.CheckBuchung", checkQ, started, 1, nil)
		sollMin, _ := ParseHHMM(sollStr)
		return tp, sollMin, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		c.sql.TraceSQL("DayCalc.CheckBuchung", checkQ, started, 0, err)
		return 0, 0, false, fmt.Errorf("check BUCHUNGEN: %w", err)
	}
	c.sql.TraceSQL("DayCalc.CheckBuchung", checkQ, started, 0, nil)

	weekID, planID, targetMin, err := c.resolveEmployeeDayPlan(ctx, finr, penr, day)
	if err != nil {
		return 0, 0, false, err
	}
	if dryRun {
		return planID, targetMin, true, nil
	}

	sollHHMM := FormatHHMM(targetMin)
	saldoHHMM := FormatSignedHHMM(-targetMin)
	const insQ = `INSERT INTO dbo.BUCHUNGEN
		(BUFINR, BUPENR, BUTAG, BUFEHLER, BUAR, BUWO, BUTP, BUTP1, BUSZ1, BUTP2, BUSZ2,
		 BUIST, BUPAUSE, BUSOLL, BUSALDO, BUNV, BUNEU, BUM, BUBEM, BUAEND)
		VALUES
		(@finr, @penr, @tag, 0, 0, @wo, @tp, @tp, -1, 0, 0,
		 '00:00', '00:00', @soll, @saldo, '00:00', 0, '', '', '')`
	if err := execTraced(ctx, c.sql, "DayCalc.InsertBuchung", insQ,
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
		sql.Named("wo", weekID),
		sql.Named("tp", planID),
		sql.Named("soll", sollHHMM),
		sql.Named("saldo", saldoHHMM),
	); err != nil {
		// Benign race: another concurrent worker created the day row between
		// our check and INSERT. Treat as already existing (inserted=false).
		if isDuplicateKeyErr(err) {
			return planID, targetMin, false, nil
		}
		return 0, 0, false, err
	}
	return planID, targetMin, true, nil
}

func (c *DayCalcComponent) resolveEmployeeDayPlan(ctx context.Context, finr, penr int, day time.Time) (int, int, int, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return 0, 0, 0, err
	}
	defer cancel()

	started := time.Now()
	const empQ = `SELECT TOP 1 COALESCE(PEWOCHE, 0), COALESCE(PEARBEIT, 0)
		FROM dbo.PERSONAL
		WHERE PEFINR = @finr AND PENR = @penr AND PEGUELTIG_AB <= @tag
		ORDER BY PEGUELTIG_AB DESC`
	var weekID, workPlanID int
	err = db.QueryRowContext(qCtx, empQ,
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
	).Scan(&weekID, &workPlanID)
	if errors.Is(err, sql.ErrNoRows) {
		c.sql.TraceSQL("DayCalc.EmpWeekPlan", empQ, started, 0, nil)
		return 0, 0, 0, nil
	}
	c.sql.TraceSQL("DayCalc.EmpWeekPlan", empQ, started, 1, err)
	if err != nil {
		return 0, 0, 0, fmt.Errorf("query PERSONAL.PEWOCHE: %w", err)
	}
	if weekID <= 0 && workPlanID > 0 {
		// Fallback to rotating multi-week ARBEITSPLAENE when PEWOCHE is unset.
		weekID, err = c.resolveRotatingWeekPlan(ctx, workPlanID, day)
		if err != nil {
			return 0, 0, 0, err
		}
	}
	if weekID <= 0 {
		return 0, 0, 0, nil
	}

	col := weekdayPlanColumn(day.Weekday())
	//nolint:gosec // G202: col is selected from a fixed allowlist of weekday column names
	wpQ := fmt.Sprintf(`SELECT TOP 1 COALESCE(%s, 0)
		FROM dbo.WOCHENPLAENE
		WHERE WOLNR = @wo AND WOGUELTIG <= @tag AND COALESCE(WOLKZ, 0) = 0
		ORDER BY WOGUELTIG DESC`, col)
	wpStart := time.Now()
	var planID int
	err = db.QueryRowContext(qCtx, wpQ, sql.Named("wo", weekID), sql.Named("tag", day)).Scan(&planID)
	if errors.Is(err, sql.ErrNoRows) {
		c.sql.TraceSQL("DayCalc.WeekPlan", wpQ, wpStart, 0, nil)
		return weekID, 0, 0, nil
	}
	c.sql.TraceSQL("DayCalc.WeekPlan", wpQ, wpStart, 1, err)
	if err != nil {
		return weekID, 0, 0, fmt.Errorf("query WOCHENPLAENE: %w", err)
	}
	if planID <= 0 {
		return weekID, 0, 0, nil
	}

	plan, err := c.loadDayPlan(ctx, planID, day)
	if err != nil {
		return weekID, planID, 0, err
	}
	return weekID, planID, plan.TargetMin, nil
}

func weekdayPlanColumn(wd time.Weekday) string {
	switch wd {
	case time.Monday:
		return "WOMO"
	case time.Tuesday:
		return "WODI"
	case time.Wednesday:
		return "WOMI"
	case time.Thursday:
		return "WODO"
	case time.Friday:
		return "WOFR"
	case time.Saturday:
		return "WOSA"
	case time.Sunday:
		return "WOSO"
	default:
		return "WOSO"
	}
}

func (c *DayCalcComponent) resolveRotatingWeekPlan(ctx context.Context, workPlanID int, day time.Time) (int, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return 0, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT ARWO FROM dbo.ARBEITSPLAENE
		WHERE ARLNR = @id AND COALESCE(ARLKZ, 0) = 0
		  AND ARGUELTIG = (
			SELECT MAX(A2.ARGUELTIG) FROM dbo.ARBEITSPLAENE A2
			WHERE A2.ARLNR = @id AND A2.ARGUELTIG <= @tag AND COALESCE(A2.ARLKZ, 0) = 0
		  )
		ORDER BY ARWOCHENR`
	rows, err := db.QueryContext(qCtx, q, sql.Named("id", workPlanID), sql.Named("tag", day))
	if err != nil {
		c.sql.TraceSQL("DayCalc.RotatingPlan", q, started, 0, err)
		return 0, fmt.Errorf("query ARBEITSPLAENE %d: %w", workPlanID, err)
	}
	defer func() { _ = rows.Close() }()

	var weeks []int
	for rows.Next() {
		var w int
		if scanErr := rows.Scan(&w); scanErr != nil {
			return 0, fmt.Errorf("scan ARBEITSPLAENE: %w", scanErr)
		}
		weeks = append(weeks, w)
	}
	c.sql.TraceSQL("DayCalc.RotatingPlan", q, started, int64(len(weeks)), rows.Err())
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate ARBEITSPLAENE: %w", err)
	}
	if len(weeks) == 0 {
		return 0, nil
	}
	_, isoWeek := day.ISOWeek()
	return weeks[(isoWeek-1)%len(weeks)], nil
}

func (c *DayCalcComponent) loadDayPlan(ctx context.Context, planID int, day time.Time) (DayPlan, error) {
	if planID <= 0 {
		return DayPlan{FrameStartMin: -1, FrameEndMin: -1}, nil
	}
	cacheKey := fmt.Sprintf("%d:%s", planID, day.Format(dayDateLayout))
	c.cache.mu.Lock()
	c.cache.resetIfExpired(time.Now())
	if cached, ok := c.cache.plans[cacheKey]; ok {
		c.cache.mu.Unlock()
		return cached, nil
	}
	c.cache.mu.Unlock()

	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return DayPlan{}, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT TOP 1 TALNR, COALESCE(TASZEIT, '00:00'), COALESCE(TARV, ''), COALESCE(TARB, ''),
		COALESCE(TAPAUSE, 0), COALESCE(TARUND, 0), COALESCE(TADGA, ''), COALESCE(TADG, '')
		FROM dbo.TAGESPLAENE
		WHERE TALNR = @id AND TAGUELTIG <= @tag AND COALESCE(TALKZ, 0) = 0
		ORDER BY TAGUELTIG DESC`
	var p DayPlan
	var sz, rv, rb string
	err = db.QueryRowContext(qCtx, q, sql.Named("id", planID), sql.Named("tag", day)).Scan(
		&p.ID, &sz, &rv, &rb, &p.BreakGroupID, &p.RoundingID, &p.TripStartHHMM, &p.TripEndHHMM,
	)
	if errors.Is(err, sql.ErrNoRows) {
		c.sql.TraceSQL("DayCalc.DayPlan", q, started, 0, nil)
		empty := DayPlan{ID: planID, FrameStartMin: -1, FrameEndMin: -1}
		c.cache.mu.Lock()
		c.cache.plans[cacheKey] = empty
		c.cache.mu.Unlock()
		return empty, nil
	}
	c.sql.TraceSQL("DayCalc.DayPlan", q, started, 1, err)
	if err != nil {
		return DayPlan{}, fmt.Errorf("query TAGESPLAENE %d: %w", planID, err)
	}
	p.TargetMin, _ = ParseHHMM(sz)
	p.FrameStartMin = -1
	if v, ok := ParseHHMM(rv); ok {
		p.FrameStartMin = v
	}
	p.FrameEndMin = -1
	if v, ok := ParseHHMM(rb); ok {
		p.FrameEndMin = v
	}
	c.cache.mu.Lock()
	c.cache.plans[cacheKey] = p
	c.cache.mu.Unlock()
	return p, nil
}

// RecalculateDay evaluates and (unless dryRun) persists BUCHUNGEN, BUPAUSEN,
// BUZEITEN actuals, and TARIFBEARBEITUNGEN for one employee-day.
func (c *DayCalcComponent) RecalculateDay(ctx context.Context, finr, penr int, day time.Time, dryRun bool, logger *slog.Logger) error {
	planID, existingTarget, _, err := c.EnsureBookingDay(ctx, finr, penr, day, dryRun)
	if err != nil {
		return err
	}
	plan, err := c.loadDayPlan(ctx, planID, day)
	if err != nil {
		return err
	}
	intervals, err := c.loadDayIntervals(ctx, finr, penr, day)
	if err != nil {
		return err
	}
	breakRules, err := c.loadBreakRules(ctx, plan.BreakGroupID)
	if err != nil {
		return err
	}
	roundRules, err := c.loadRoundingRules(ctx, plan.RoundingID)
	if err != nil {
		return err
	}
	fullAbs, halfAbs, err := c.loadCalendarAbsence(ctx, finr, penr, day)
	if err != nil {
		return err
	}

	now := time.Now().In(c.loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, c.loc)
	out := ComputeDaySummary(DayCalcInput{
		Day:               day,
		IsPastDay:         day.Before(today),
		Plan:              plan,
		Intervals:         intervals,
		BreakRules:        breakRules,
		RoundingRules:     roundRules,
		FullDayAbsence:    fullAbs,
		HalfDayAbsence:    halfAbs,
		NoBreakKeys:       c.noBreak,
		NoActualTimeKeys:  c.noAct,
		ExistingTargetMin: existingTarget,
	})

	if dryRun {
		if logger != nil {
			logger.DebugContext(ctx, "day_calc dry-run result",
				"finr", finr, "penr", penr, "day", day.Format("2006-01-02"),
				"ist", FormatHHMM(out.ActualMin), "pause", FormatHHMM(out.BreakMin),
				"soll", FormatHHMM(out.TargetMin), "saldo", FormatSignedHHMM(out.BalanceMin),
				"nv", FormatHHMM(out.UncreditedMin), "breaks", len(out.Breaks))
		}
		return nil
	}

	if err := c.persistDayResult(ctx, finr, penr, day, intervals, out); err != nil {
		return err
	}
	return c.queueTarifDay(ctx, finr, penr, day)
}

func (c *DayCalcComponent) loadDayIntervals(ctx context.Context, finr, penr int, day time.Time) ([]WorkInterval, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT Z.BZLNR, COALESCE(Z.BZUK,''), COALESCE(Z.BZUG,''), COALESCE(Z.BZAK,''), COALESCE(Z.BZAG,''),
		COALESCE(Z.BZIST,''), COALESCE(LTRIM(RTRIM(Z.BZBS)),'A'), COALESCE(Z.BZFT,0),
		COALESCE(B.BSOPAUSE,0), COALESCE(B.BSOIST,0), COALESCE(B.BSORAHMEN,0), COALESCE(B.BSORUNDUNG,0)
		FROM dbo.BUZEITEN Z
		LEFT JOIN dbo.BSCHLUESSEL B ON LTRIM(RTRIM(B.BSKN)) = LTRIM(RTRIM(Z.BZBS))
		WHERE Z.BZFINR = @finr AND Z.BZPENR = @penr AND Z.BZTAG = @tag AND COALESCE(Z.BZLKZ, 0) = 0
		ORDER BY Z.BZFT, Z.BZAK, Z.BZLNR`
	rows, err := db.QueryContext(qCtx, q,
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
	)
	if err != nil {
		c.sql.TraceSQL("DayCalc.LoadIntervals", q, started, 0, err)
		return nil, fmt.Errorf("query BUZEITEN intervals: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []WorkInterval
	for rows.Next() {
		var iv WorkInterval
		var ft int
		if err := rows.Scan(
			&iv.SeqNo, &iv.RawIn, &iv.RawOut, &iv.CalcIn, &iv.CalcOut,
			&iv.Actual, &iv.BookingKey, &ft,
			&iv.NoBreak, &iv.NoActual, &iv.NoFrame, &iv.NoRounding,
		); err != nil {
			return nil, fmt.Errorf("scan BUZEITEN interval: %w", err)
		}
		iv.NextDay = ft != 0
		out = append(out, iv)
	}
	rerr := rows.Err()
	c.sql.TraceSQL("DayCalc.LoadIntervals", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate BUZEITEN intervals: %w", rerr)
	}
	return out, nil
}

func (c *DayCalcComponent) loadBreakRules(ctx context.Context, groupID int) ([]BreakRule, error) {
	if groupID <= 0 {
		return nil, nil
	}
	c.cache.mu.Lock()
	c.cache.resetIfExpired(time.Now())
	if cached, ok := c.cache.breakRules[groupID]; ok {
		c.cache.mu.Unlock()
		return cached, nil
	}
	c.cache.mu.Unlock()

	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT COALESCE(PABEZ,''), COALESCE(PAD,'00:00'), COALESCE(PAS,'00:00'),
		COALESCE(PAZV,''), COALESCE(PAZB,'')
		FROM dbo.PAUSEN
		WHERE PALNR = @grp AND COALESCE(PASCHWELLEJA, 1) <> 0
		ORDER BY PAS, PAINDEX`
	rows, err := db.QueryContext(qCtx, q, sql.Named("grp", groupID))
	if err != nil {
		c.sql.TraceSQL("DayCalc.BreakRules", q, started, 0, err)
		return nil, fmt.Errorf("query PAUSEN group %d: %w", groupID, err)
	}
	defer func() { _ = rows.Close() }()

	var out []BreakRule
	for rows.Next() {
		var name, durStr, thrStr, wsStr, weStr string
		if err := rows.Scan(&name, &durStr, &thrStr, &wsStr, &weStr); err != nil {
			return nil, fmt.Errorf("scan PAUSEN: %w", err)
		}
		dur, _ := ParseHHMM(durStr)
		thr, _ := ParseHHMM(thrStr)
		ws, we := -1, -1
		if v, ok := ParseHHMM(wsStr); ok {
			ws = v
		}
		if v, ok := ParseHHMM(weStr); ok {
			we = v
		}
		out = append(out, BreakRule{Name: name, DurationMin: dur, Threshold: thr, WindowStart: ws, WindowEnd: we})
	}
	rerr := rows.Err()
	c.sql.TraceSQL("DayCalc.BreakRules", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate PAUSEN: %w", rerr)
	}
	c.cache.mu.Lock()
	c.cache.breakRules[groupID] = out
	c.cache.mu.Unlock()
	return out, nil
}

func (c *DayCalcComponent) loadRoundingRules(ctx context.Context, roundID int) ([]RoundingRule, error) {
	if roundID <= 0 {
		return nil, nil
	}
	c.cache.mu.Lock()
	c.cache.resetIfExpired(time.Now())
	if cached, ok := c.cache.roundRules[roundID]; ok {
		c.cache.mu.Unlock()
		return cached, nil
	}
	c.cache.mu.Unlock()

	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT COALESCE(RUKG,''), COALESCE(RUZEIT,'00:00'), COALESCE(RUIN,'23:59'),
		COALESCE(RUAA,''), COALESCE(RUNEU,0), COALESCE(RUKARENZ,0)
		FROM dbo.RUNDUNGEN
		WHERE RULNR = @id`
	rows, err := db.QueryContext(qCtx, q, sql.Named("id", roundID))
	if err != nil {
		c.sql.TraceSQL("DayCalc.RoundingRules", q, started, 0, err)
		return nil, fmt.Errorf("query RUNDUNGEN %d: %w", roundID, err)
	}
	defer func() { _ = rows.Close() }()

	var out []RoundingRule
	for rows.Next() {
		var r RoundingRule
		var fromStr, toStr string
		if err := rows.Scan(&r.Target, &fromStr, &toStr, &r.Action, &r.NewMode, &r.GraceMin); err != nil {
			return nil, fmt.Errorf("scan RUNDUNGEN: %w", err)
		}
		r.FromMin, _ = ParseHHMM(fromStr)
		r.ToMin, _ = ParseHHMM(toStr)
		out = append(out, r)
	}
	rerr := rows.Err()
	c.sql.TraceSQL("DayCalc.RoundingRules", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate RUNDUNGEN: %w", rerr)
	}
	c.cache.mu.Lock()
	c.cache.roundRules[roundID] = out
	c.cache.mu.Unlock()
	return out, nil
}

func (c *DayCalcComponent) loadCalendarAbsence(ctx context.Context, finr, penr int, day time.Time) (bool, bool, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return false, false, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT COALESCE(B1.BSEIN, ''), COALESCE(B2.BSEIN, '')
		FROM dbo.PERSONENKALENDER P
		LEFT JOIN dbo.BSCHLUESSEL B1 ON LTRIM(RTRIM(B1.BSKN)) = LTRIM(RTRIM(P.PKBS1))
		LEFT JOIN dbo.BSCHLUESSEL B2 ON LTRIM(RTRIM(B2.BSKN)) = LTRIM(RTRIM(P.PKBS2))
		WHERE P.PKFINR = @finr AND P.PKPENR = @penr AND P.PKDATUM = @datum`
	var ein1, ein2 string
	err = db.QueryRowContext(qCtx, q,
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("datum", day.Format(dayDateLayout)),
	).Scan(&ein1, &ein2)
	if errors.Is(err, sql.ErrNoRows) {
		c.sql.TraceSQL("DayCalc.CalendarAbsence", q, started, 0, nil)
		return false, false, nil
	}
	c.sql.TraceSQL("DayCalc.CalendarAbsence", q, started, 1, err)
	if err != nil {
		return false, false, fmt.Errorf("query PERSONENKALENDER absence: %w", err)
	}
	full := strings.EqualFold(ein1, "G") || strings.EqualFold(ein2, "G")
	half := strings.EqualFold(ein1, "H") || strings.EqualFold(ein2, "H")
	return full, half, nil
}

func (c *DayCalcComponent) persistDayResult(ctx context.Context, finr, penr int, day time.Time, intervals []WorkInterval, out DayCalcOutput) error {
	// Update interval BZIST/BZNV on dbo.BUZEITEN when recalculated values differ.
	const updBzQ = `UPDATE dbo.BUZEITEN SET BZIST = @ist, BZNV = @nv
		WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag AND BZLNR = @lnr`
	for _, iv := range intervals {
		newIst, hasIst := out.UpdatedActual[iv.SeqNo]
		if !hasIst {
			continue
		}
		newNV := out.UpdatedUncredit[iv.SeqNo]
		if iv.Actual == newIst && newNV == zeroHHMM {
			continue
		}
		if err := execTraced(ctx, c.sql, "DayCalc.UpdateInterval", updBzQ,
			sql.Named("ist", newIst), sql.Named("nv", newNV),
			sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("tag", day), sql.Named("lnr", iv.SeqNo),
		); err != nil {
			return err
		}
	}

	// Replace non-manual statutory breaks (BPM = 'A' or '') in dbo.BUPAUSEN.
	const delBrkQ = `DELETE FROM dbo.BUPAUSEN
		WHERE BPFINR = @finr AND BPPENR = @penr AND BPTAG = @tag AND COALESCE(BPM, '') IN ('', 'A')`
	if err := execTraced(ctx, c.sql, "DayCalc.ClearBreaks", delBrkQ,
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
	); err != nil {
		return err
	}

	const insBrkQ = `INSERT INTO dbo.BUPAUSEN
		(BPFINR, BPPENR, BPTAG, BPLNR, BPVON, BPBIS, BPZEIT, BPTP2, BPM, BPBEM, BPAEND, BPLKZ, BPBZID, BPZUS)
		VALUES (@finr, @penr, @tag, @lnr, @von, @bis, @zeit, 0, 'A', '', '', 0, 0, 0)`
	for _, brk := range out.Breaks {
		if err := execTraced(ctx, c.sql, "DayCalc.InsertBreak", insBrkQ,
			sql.Named("finr", finr),
			sql.Named("penr", penr),
			sql.Named("tag", day),
			sql.Named("lnr", brk.SeqNo),
			sql.Named("von", brk.FromHHMM),
			sql.Named("bis", brk.ToHHMM),
			sql.Named("zeit", FormatHHMM(brk.DurationMin)),
		); err != nil {
			return err
		}
	}

	const updBuQ = `UPDATE dbo.BUCHUNGEN
		SET BUIST = @ist, BUPAUSE = @pause, BUSOLL = @soll, BUSALDO = @saldo, BUNV = @nv, BUFEHLER = @err
		WHERE BUFINR = @finr AND BUPENR = @penr AND BUTAG = @tag`
	return execTraced(ctx, c.sql, "DayCalc.UpdateBuchung", updBuQ,
		sql.Named("ist", FormatHHMM(out.ActualMin)),
		sql.Named("pause", FormatHHMM(out.BreakMin)),
		sql.Named("soll", FormatHHMM(out.TargetMin)),
		sql.Named("saldo", FormatSignedHHMM(out.BalanceMin)),
		sql.Named("nv", FormatHHMM(out.UncreditedMin)),
		sql.Named("err", out.ErrorCode),
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
	)
}

func (c *DayCalcComponent) queueTarifDay(ctx context.Context, finr, penr int, day time.Time) error {
	const q = `UPDATE dbo.TARIFBEARBEITUNGEN SET TBZEIT = GETDATE()
		WHERE TBFINR = @finr AND TBPENR = @penr AND TBTAG = @tag AND TBKZ = 0;
		IF @@ROWCOUNT = 0
			INSERT INTO dbo.TARIFBEARBEITUNGEN (TBFINR, TBPENR, TBTAG, TBKZ, TBZEIT)
			VALUES (@finr, @penr, @tag, 0, GETDATE());`
	return execTraced(ctx, c.sql, "DayCalc.QueueTariff", q,
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
	)
}
