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
	"sync"
	"time"
)

const (
	flagTariffCalc     = 7
	maxDaysInMonth     = 31
	zkwHeaderArgCount  = 16
	zkwTotalArgCount   = zkwHeaderArgCount + maxDaysInMonth // 47 exact named args (avoids slice realloc)
	tariffRuleCacheTTL = 60 * time.Second
)

// TariffSetting models one row from dbo.TARIFEINSTELLUNGEN.
type TariffSetting struct {
	TariffID   int
	BookingKey string // TFBS
	SeqNo      int    // TFNR
	TargetSign string // TFSOLL: "+", "-", ""
	ActualSign string // TFIST: "+", "-", ""
	CarryOver  bool   // TFUEVM != 0
	FromMin    int    // TFVON (-1 if unset)
	ToMin      int    // TFBIS (-1 if unset)
	AccountID  string // TFZKT
}

// DayBucketInput supplies one employee-day's data for TARIFEINSTELLUNGEN bucketing.
type DayBucketInput struct {
	TargetMin      int
	ActualMin      int
	Intervals      []WorkInterval
	CalendarKeys   []string // non-empty PKBS1/PKBS2 on this day
	HolidayToday   bool
	HolidayNextDay bool
}

// BucketDayAccounts applies dbo.TARIFEINSTELLUNGEN rows for tariffID (and its
// delegated macro tariff IDs) to produce initial daily time-account balances.
func BucketDayAccounts(in DayBucketInput, settings []TariffSetting) (map[string]float64, map[string]float64) {
	accounts := make(map[string]float64)
	keyCounts := make(map[string]float64)

	for _, ck := range in.CalendarKeys {
		k := strings.ToUpper(strings.TrimSpace(ck))
		if k != "" {
			keyCounts[k]++
		}
	}
	byKey := make(map[string][]TariffSetting)
	for _, st := range settings {
		k := strings.ToUpper(strings.TrimSpace(st.BookingKey))
		byKey[k] = append(byKey[k], st)
	}

	// Track whether TFSOLL has been applied for the day (once per day, not per interval).
	sollApplied := make(map[string]bool)
	applySoll := func(st TariffSetting) {
		if st.TargetSign == "" || sollApplied[st.AccountID] {
			return
		}
		sollApplied[st.AccountID] = true
		hrs := float64(in.TargetMin) / float64(minutesPerHour)
		switch st.TargetSign {
		case "-":
			accounts[st.AccountID] -= hrs
		case "+":
			accounts[st.AccountID] += hrs
		}
	}

	if len(in.Intervals) > 0 {
		bucketWithIntervals(in, byKey, accounts, keyCounts, applySoll)
	} else {
		bucketWithoutIntervals(in, byKey, accounts, applySoll)
	}
	return accounts, keyCounts
}

func bucketWithIntervals(
	in DayBucketInput,
	byKey map[string][]TariffSetting,
	accounts, keyCounts map[string]float64,
	applySoll func(TariffSetting),
) {
	netRatio := 1.0
	grossTotal := 0
	for _, iv := range in.Intervals {
		if s, e, ok := intervalBounds(iv); ok {
			grossTotal += e - s
		}
	}
	if grossTotal > 0 && in.ActualMin >= 0 && in.ActualMin < grossTotal {
		netRatio = float64(in.ActualMin) / float64(grossTotal)
	}

	for _, iv := range in.Intervals {
		k := strings.ToUpper(strings.TrimSpace(iv.BookingKey))
		if k == "" {
			k = "A"
		}
		keyCounts[k]++
		sMin, eMin, ok := intervalBounds(iv)
		if !ok {
			continue
		}
		for _, st := range byKey[k] {
			applySoll(st)
			if st.ActualSign == "" {
				continue
			}
			hrs := intervalAccountHours(sMin, eMin, netRatio, st, in.HolidayToday, in.HolidayNextDay)
			switch st.ActualSign {
			case "-":
				accounts[st.AccountID] -= hrs
			case "+":
				accounts[st.AccountID] += hrs
			}
		}
	}
}

func bucketWithoutIntervals(
	in DayBucketInput,
	byKey map[string][]TariffSetting,
	accounts map[string]float64,
	applySoll func(TariffSetting),
) {
	keys := in.CalendarKeys
	if len(keys) == 0 {
		keys = []string{"A"}
	}
	for _, rawKey := range keys {
		k := strings.ToUpper(strings.TrimSpace(rawKey))
		for _, st := range byKey[k] {
			applySoll(st)
			if st.ActualSign == "" || st.FromMin >= 0 {
				continue
			}
			hrs := float64(in.ActualMin) / float64(minutesPerHour)
			switch st.ActualSign {
			case "-":
				accounts[st.AccountID] -= hrs
			case "+":
				accounts[st.AccountID] += hrs
			}
		}
	}
}

func intervalBounds(iv WorkInterval) (int, int, bool) {
	s, ok1 := ParseHHMM(firstNonEmpty(iv.CalcIn, iv.RawIn))
	e, ok2 := ParseHHMM(firstNonEmpty(iv.CalcOut, iv.RawOut))
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	if iv.NextDay && e < s {
		e += minutesPerDay
	}
	if e <= s {
		return 0, 0, false
	}
	return s, e, true
}

func intervalAccountHours(sMin, eMin int, netRatio float64, st TariffSetting, holidayToday, holidayNext bool) float64 {
	// Special holiday marker accounts (9031=next day holiday, 9032=today holiday, 9033=both).
	switch st.AccountID {
	case "9031":
		if !holidayToday && holidayNext {
			return 1
		}
		return 0
	case "9032":
		if holidayToday && !holidayNext {
			return 1
		}
		return 0
	case "9033":
		if holidayToday && holidayNext {
			return 1
		}
		return 0
	}
	if st.FromMin >= 0 && st.ToMin >= 0 {
		winStart, winEnd := st.FromMin, st.ToMin
		if winEnd <= winStart {
			winEnd += minutesPerDay
		}
		ov := OverlapMinutes(sMin, eMin, winStart, winEnd)
		return float64(ov) / float64(minutesPerHour)
	}
	return (float64(eMin-sMin) * netRatio) / float64(minutesPerHour)
}

type tariffQueueItem struct {
	CompanyID  int
	EmployeeNo int
	Day        time.Time
	Status     int
}

type monthAccountRow struct {
	AccountID string
	Days      [maxDaysInMonth + 1]float64 // 1..31
	CarryIn   float64
	MonthVal  float64
	CorrVal   float64
	Exists    bool
	Dirty     bool
}

type tariffRuleCache struct {
	mu               sync.Mutex
	rulesByTariff    map[int][]TariffRule
	macroByTariff    map[int]int
	settingsByTariff map[int][]TariffSetting
	holidays         map[int]map[string]bool
	expiresAt        time.Time
}

// TariffCalcComponent drains dbo.TARIFBEARBEITUNGEN, evaluates TARIFEINSTELLUNGEN
// and TARIFLOGIK rules, updates dbo.ZEITKONTENWERTE, and refreshes FLAGS FLNR=7.
type TariffCalcComponent struct {
	sql   SQLProvider
	cfg   TariffCalcConfig
	loc   *time.Location
	cache tariffRuleCache
}

// NewTariffCalcComponent constructs a TariffCalcComponent.
func NewTariffCalcComponent(sqlStore SQLProvider, cfg TariffCalcConfig, loc *time.Location) *TariffCalcComponent {
	if loc == nil {
		loc = time.Local
	}
	return &TariffCalcComponent{sql: sqlStore, cfg: cfg, loc: loc}
}

// ID returns the unique component identifier.
func (c *TariffCalcComponent) ID() string { return ComponentTariffCalc }

// Name returns the human-readable component name.
func (c *TariffCalcComponent) Name() string { return "Tariff & Time-Account Engine" }

// Description explains what TariffCalcComponent maintains.
func (c *TariffCalcComponent) Description() string {
	return "Processes dbo.TARIFBEARBEITUNGEN through TARIFEINSTELLUNGEN and TARIFLOGIK into dbo.ZEITKONTENWERTE"
}

// Run claims and processes eligible rows from dbo.TARIFBEARBEITUNGEN.
func (c *TariffCalcComponent) Run(ctx context.Context, dryRun bool, logger *slog.Logger) (RunResult, error) {
	now := time.Now().In(c.loc)
	if c.cfg.UpdateFlagWatermark && !dryRun {
		_ = c.updateTariffFlag(ctx, now)
	}

	items, err := c.loadPendingQueue(ctx, now)
	if err != nil {
		return RunResult{}, err
	}
	if len(items) == 0 {
		return RunResult{Items: 0, Summary: "no eligible TARIFBEARBEITUNGEN rows"}, nil
	}

	rulesByTariff, macroByTariff, settingsByTariff, holidays, err := c.loadCachedTariffMetadata(ctx)
	if err != nil {
		return RunResult{}, err
	}

	processed := 0
	for _, item := range items {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return RunResult{Items: processed}, fmt.Errorf("tariff_calc canceled: %w", ctxErr)
		}
		if err := c.processQueueItem(ctx, item, rulesByTariff, macroByTariff, settingsByTariff, holidays, dryRun, logger); err != nil {
			return RunResult{Items: processed}, err
		}
		processed++
	}
	verb := "calculated"
	if dryRun {
		verb = "dry-run evaluated"
	}
	return RunResult{
		Items:   processed,
		Summary: fmt.Sprintf("%s %d tariff day(s)", verb, processed),
	}, nil
}

func (c *TariffCalcComponent) loadCachedTariffMetadata(ctx context.Context) (
	map[int][]TariffRule,
	map[int]int,
	map[int][]TariffSetting,
	map[int]map[string]bool,
	error,
) {
	now := time.Now()
	c.cache.mu.Lock()
	if now.Before(c.cache.expiresAt) && c.cache.rulesByTariff != nil {
		r, m, s, h := c.cache.rulesByTariff, c.cache.macroByTariff, c.cache.settingsByTariff, c.cache.holidays
		c.cache.mu.Unlock()
		return r, m, s, h, nil
	}
	c.cache.mu.Unlock()

	rulesByTariff, macroByTariff, err := c.loadTariffLogic(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	settingsByTariff, err := c.loadTariffSettings(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	holidays, err := c.loadHolidays(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	c.cache.mu.Lock()
	c.cache.rulesByTariff = rulesByTariff
	c.cache.macroByTariff = macroByTariff
	c.cache.settingsByTariff = settingsByTariff
	c.cache.holidays = holidays
	c.cache.expiresAt = now.Add(tariffRuleCacheTTL)
	c.cache.mu.Unlock()
	return rulesByTariff, macroByTariff, settingsByTariff, holidays, nil
}

func (c *TariffCalcComponent) updateTariffFlag(ctx context.Context, now time.Time) error {
	const q = `UPDATE dbo.FLAGS SET FLW = @val WHERE FLNR = @nr`
	return execTraced(ctx, c.sql, "TariffCalc.UpdateFlag", q,
		sql.Named("val", now.Format("02.01.2006 15:04:05")),
		sql.Named("nr", flagTariffCalc),
	)
}

func (c *TariffCalcComponent) loadPendingQueue(ctx context.Context, now time.Time) ([]tariffQueueItem, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, c.loc)
	const qLt = `SELECT TBFINR, TBPENR, TBTAG, COALESCE(TBKZ, 0)
		FROM dbo.TARIFBEARBEITUNGEN
		WHERE TBTAG < @cutoff AND COALESCE(TBKZ, 0) IN (0, -1, 48, 99)
		ORDER BY TBFINR, TBPENR, TBTAG`
	const qLe = `SELECT TBFINR, TBPENR, TBTAG, COALESCE(TBKZ, 0)
		FROM dbo.TARIFBEARBEITUNGEN
		WHERE TBTAG <= @cutoff AND COALESCE(TBKZ, 0) IN (0, -1, 48, 99)
		ORDER BY TBFINR, TBPENR, TBTAG`
	q := qLe
	if c.cfg.PrevDayOnly {
		q = qLt
	}
	started := time.Now()
	rows, err := db.QueryContext(qCtx, q, sql.Named("cutoff", cutoff))
	if err != nil {
		c.sql.TraceSQL("TariffCalc.LoadQueue", q, started, 0, err)
		return nil, fmt.Errorf("query TARIFBEARBEITUNGEN: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []tariffQueueItem
	for rows.Next() {
		var it tariffQueueItem
		var penr float64
		if err := rows.Scan(&it.CompanyID, &penr, &it.Day, &it.Status); err != nil {
			return nil, fmt.Errorf("scan TARIFBEARBEITUNGEN: %w", err)
		}
		it.EmployeeNo = int(math.Round(penr))
		it.Day = time.Date(it.Day.Year(), it.Day.Month(), it.Day.Day(), 0, 0, 0, 0, c.loc)
		out = append(out, it)
	}
	rerr := rows.Err()
	c.sql.TraceSQL("TariffCalc.LoadQueue", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate TARIFBEARBEITUNGEN: %w", rerr)
	}
	return out, nil
}

func (c *TariffCalcComponent) loadTariffLogic(ctx context.Context) (map[int][]TariffRule, map[int]int, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT TLLNR, COALESCE(TLNR,''), COALESCE(TLB,''), COALESCE(TLF,''), COALESCE(TLZKT,'')
		FROM dbo.TARIFLOGIK ORDER BY TLLNR, TLNR`
	rows, err := db.QueryContext(qCtx, q)
	if err != nil {
		c.sql.TraceSQL("TariffCalc.LoadLogic", q, started, 0, err)
		return nil, nil, fmt.Errorf("query TARIFLOGIK: %w", err)
	}
	defer func() { _ = rows.Close() }()

	byTariff := make(map[int][]TariffRule)
	macroMap := make(map[int]int)
	var cnt int64
	for rows.Next() {
		var r TariffRule
		if err := rows.Scan(&r.TariffID, &r.RuleNo, &r.Condition, &r.Formula, &r.Target); err != nil {
			return nil, nil, fmt.Errorf("scan TARIFLOGIK: %w", err)
		}
		byTariff[r.TariffID] = append(byTariff[r.TariffID], r)
		if strings.HasPrefix(r.RuleNo, "*") {
			if mID, convErr := strconv.Atoi(strings.TrimSpace(r.Formula)); convErr == nil && mID > 0 {
				macroMap[r.TariffID] = mID
			}
		}
		cnt++
	}
	rerr := rows.Err()
	c.sql.TraceSQL("TariffCalc.LoadLogic", q, started, cnt, rerr)
	if rerr != nil {
		return nil, nil, fmt.Errorf("iterate TARIFLOGIK: %w", rerr)
	}
	return byTariff, macroMap, nil
}

func (c *TariffCalcComponent) loadTariffSettings(ctx context.Context) (map[int][]TariffSetting, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT TFLNR, COALESCE(LTRIM(RTRIM(TFBS)),''), TFNR,
		COALESCE(LTRIM(RTRIM(TFSOLL)),''), COALESCE(LTRIM(RTRIM(TFIST)),''),
		COALESCE(TFUEVM, 0), COALESCE(TFVON,''), COALESCE(TFBIS,''), COALESCE(LTRIM(RTRIM(TFZKT)),'')
		FROM dbo.TARIFEINSTELLUNGEN
		WHERE TFNR > 0
		ORDER BY TFLNR, TFBS, TFNR`
	rows, err := db.QueryContext(qCtx, q)
	if err != nil {
		c.sql.TraceSQL("TariffCalc.LoadSettings", q, started, 0, err)
		return nil, fmt.Errorf("query TARIFEINSTELLUNGEN: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[int][]TariffSetting)
	var cnt int64
	for rows.Next() {
		var st TariffSetting
		var uevm int
		var von, bis string
		if err := rows.Scan(&st.TariffID, &st.BookingKey, &st.SeqNo, &st.TargetSign, &st.ActualSign, &uevm, &von, &bis, &st.AccountID); err != nil {
			return nil, fmt.Errorf("scan TARIFEINSTELLUNGEN: %w", err)
		}
		st.CarryOver = uevm != 0
		st.FromMin = -1
		if v, ok := ParseHHMM(von); ok {
			st.FromMin = v
		}
		st.ToMin = -1
		if v, ok := ParseHHMM(bis); ok {
			st.ToMin = v
		}
		out[st.TariffID] = append(out[st.TariffID], st)
		cnt++
	}
	rerr := rows.Err()
	c.sql.TraceSQL("TariffCalc.LoadSettings", q, started, cnt, rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate TARIFEINSTELLUNGEN: %w", rerr)
	}
	return out, nil
}

func (c *TariffCalcComponent) loadHolidays(ctx context.Context) (map[int]map[string]bool, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT FELNR, FEDATUM FROM dbo.FEIERTAGE WHERE FEDATUM > '1900-01-01'`
	rows, err := db.QueryContext(qCtx, q)
	if err != nil {
		c.sql.TraceSQL("TariffCalc.LoadHolidays", q, started, 0, err)
		return nil, fmt.Errorf("query FEIERTAGE: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[int]map[string]bool)
	var cnt int64
	for rows.Next() {
		var grp int
		var d time.Time
		if err := rows.Scan(&grp, &d); err != nil {
			return nil, fmt.Errorf("scan FEIERTAGE: %w", err)
		}
		if out[grp] == nil {
			out[grp] = make(map[string]bool)
		}
		out[grp][d.Format(dayDateLayout)] = true
		cnt++
	}
	rerr := rows.Err()
	c.sql.TraceSQL("TariffCalc.LoadHolidays", q, started, cnt, rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate FEIERTAGE: %w", rerr)
	}
	return out, nil
}

func (c *TariffCalcComponent) processQueueItem(
	ctx context.Context,
	item tariffQueueItem,
	rulesByTariff map[int][]TariffRule,
	macroByTariff map[int]int,
	settingsByTariff map[int][]TariffSetting,
	holidays map[int]map[string]bool,
	dryRun bool,
	logger *slog.Logger,
) error {
	tariffID, holidayGrp, err := c.lookupEmployeeTariff(ctx, item.CompanyID, item.EmployeeNo, item.Day)
	if err != nil {
		return err
	}
	if tariffID <= 0 {
		if !dryRun {
			return c.deleteQueueItem(ctx, item)
		}
		return nil
	}

	settings := append([]TariffSetting(nil), settingsByTariff[tariffID]...)
	if macroID, ok := macroByTariff[tariffID]; ok {
		settings = append(settings, settingsByTariff[macroID]...)
	}

	bucketIn, err := c.loadDayBucketInput(ctx, item, holidays[holidayGrp])
	if err != nil {
		return err
	}

	// Phase E + Phase L ('A*' daily rules).
	dailyAccts, keyCounts := BucketDayAccounts(bucketIn, settings)
	dayEnv := &TariffEnv{Date: item.Day, Accounts: dailyAccts, KeyCounts: keyCounts}
	if evalErr := EvaluateTariffPhase('A', rulesByTariff, tariffID, dayEnv); evalErr != nil {
		return evalErr
	}

	// Load current and previous month ZEITKONTENWERTE, update day column, and run Phase L ('C*' monthly rules).
	curRows, prevRows, err := c.loadMonthAccounts(ctx, item.CompanyID, item.EmployeeNo, item.Day.Year(), int(item.Day.Month()))
	if err != nil {
		return err
	}
	carrySet := make(map[string]bool)
	for _, st := range settings {
		if st.CarryOver && st.AccountID != "" {
			carrySet[st.AccountID] = true
		}
	}
	if err := applyDailyAndMonthlyRules(item.Day, dayEnv.Accounts, carrySet, curRows, prevRows, rulesByTariff, tariffID); err != nil {
		return err
	}

	if dryRun {
		if logger != nil {
			logger.DebugContext(ctx, "tariff_calc dry-run completed",
				"finr", item.CompanyID, "penr", item.EmployeeNo,
				"day", item.Day.Format("2006-01-02"), "tariff", tariffID,
				"accounts", len(curRows))
		}
		return nil
	}

	if err := c.persistMonthAccounts(ctx, item.CompanyID, item.EmployeeNo, item.Day.Year(), int(item.Day.Month()), curRows); err != nil {
		return err
	}
	return c.deleteQueueItem(ctx, item)
}

func hasNonZeroDailyValues(days [maxDaysInMonth + 1]float64) bool {
	for d := 1; d <= maxDaysInMonth; d++ {
		if math.Abs(days[d]) > floatEpsilon {
			return true
		}
	}
	return false
}

func seedMonthlyAccountValues(
	carrySet map[string]bool,
	curRows map[string]*monthAccountRow,
	prevRows map[string]float64,
) map[string]float64 {
	monthVals := make(map[string]float64, len(curRows)+len(prevRows))
	for acctID, prevVal := range prevRows {
		if !carrySet[acctID] {
			continue
		}
		row := curRows[acctID]
		if row == nil {
			row = &monthAccountRow{AccountID: acctID, Dirty: true}
			curRows[acctID] = row
		}
		if math.Abs(row.CarryIn-prevVal) > floatEpsilon {
			row.CarryIn = prevVal
			row.Dirty = true
		}
		monthVals[acctID] = prevVal
	}
	for acctID, row := range curRows {
		if carrySet[acctID] {
			monthVals[acctID] = row.CarryIn
			continue
		}
		// Special case: operator-entered monthly input accounts (e.g. balance
		// corrections or monthly cap inputs) store their value solely in ZWM
		// with all ZWT01..31 cells at 00:00. Preserve MonthVal when no daily
		// buckets exist for that account.
		if row.Exists && !hasNonZeroDailyValues(row.Days) && math.Abs(row.MonthVal) > floatEpsilon {
			monthVals[acctID] = row.MonthVal
			continue
		}
		sum := 0.0
		for d := 1; d <= maxDaysInMonth; d++ {
			sum += row.Days[d]
		}
		if math.Abs(row.MonthVal-sum) > floatEpsilon {
			row.MonthVal = sum
			row.Dirty = true
		}
		monthVals[acctID] = sum
	}
	return monthVals
}

// applyDailyAndMonthlyRules writes the evaluated daily account deltas into
// curRows[acct].Days[dom], seeds previous-month carry-over accounts, preserves
// manual monthly input accounts, executes Phase C monthly TARIFLOGIK rules,
// and marks changed rows Dirty.
func applyDailyAndMonthlyRules(
	day time.Time,
	dailyAccts map[string]float64,
	carrySet map[string]bool,
	curRows map[string]*monthAccountRow,
	prevRows map[string]float64,
	rulesByTariff map[int][]TariffRule,
	tariffID int,
) error {
	dom := day.Day()
	for acctID, val := range dailyAccts {
		row := curRows[acctID]
		if row == nil {
			row = &monthAccountRow{AccountID: acctID, Dirty: true}
			curRows[acctID] = row
		}
		if math.Abs(row.Days[dom]-val) > floatEpsilon {
			row.Days[dom] = val
			row.Dirty = true
		}
	}

	monthEnv := &TariffEnv{Date: day, Accounts: seedMonthlyAccountValues(carrySet, curRows, prevRows)}
	if err := EvaluateTariffPhase('C', rulesByTariff, tariffID, monthEnv); err != nil {
		return fmt.Errorf("tariff %d monthly phase: %w", tariffID, err)
	}
	for acctID, v := range monthEnv.Accounts {
		row := curRows[acctID]
		if row == nil {
			row = &monthAccountRow{AccountID: acctID, MonthVal: v, Dirty: true}
			curRows[acctID] = row
			continue
		}
		if math.Abs(row.MonthVal-v) > floatEpsilon {
			row.MonthVal = v
			row.Dirty = true
		}
	}
	return nil
}

func (c *TariffCalcComponent) lookupEmployeeTariff(ctx context.Context, finr, penr int, day time.Time) (int, int, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return 0, 0, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT TOP 1 COALESCE(PETARIF, 0), COALESCE(PEFEIER, 0)
		FROM dbo.PERSONAL
		WHERE PEFINR = @finr AND PENR = @penr AND PEGUELTIG_AB <= @tag
		ORDER BY PEGUELTIG_AB DESC`
	var tariffID, holGrp int
	err = db.QueryRowContext(qCtx, q,
		sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("tag", day),
	).Scan(&tariffID, &holGrp)
	if errors.Is(err, sql.ErrNoRows) {
		c.sql.TraceSQL("TariffCalc.EmpTariff", q, started, 0, nil)
		return 0, 0, nil
	}
	c.sql.TraceSQL("TariffCalc.EmpTariff", q, started, 1, err)
	if err != nil {
		return 0, 0, fmt.Errorf("query PERSONAL.PETARIF: %w", err)
	}
	return tariffID, holGrp, nil
}

func (c *TariffCalcComponent) loadDayBucketInput(ctx context.Context, item tariffQueueItem, holDates map[string]bool) (DayBucketInput, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return DayBucketInput{}, err
	}
	defer cancel()

	var in DayBucketInput
	if holDates != nil {
		in.HolidayToday = holDates[item.Day.Format(dayDateLayout)]
		in.HolidayNextDay = holDates[item.Day.AddDate(0, 0, 1).Format(dayDateLayout)]
	}

	const buQ = `SELECT COALESCE(BUSOLL,'00:00'), COALESCE(BUIST,'00:00')
		FROM dbo.BUCHUNGEN WHERE BUFINR = @finr AND BUPENR = @penr AND BUTAG = @tag`
	var sollStr, istStr string
	buErr := db.QueryRowContext(qCtx, buQ,
		sql.Named("finr", item.CompanyID), sql.Named("penr", item.EmployeeNo), sql.Named("tag", item.Day),
	).Scan(&sollStr, &istStr)
	if buErr != nil && !errors.Is(buErr, sql.ErrNoRows) {
		return DayBucketInput{}, fmt.Errorf("query BUCHUNGEN for tariff: %w", buErr)
	}
	if buErr == nil {
		in.TargetMin, _ = ParseHHMM(sollStr)
		in.ActualMin, _ = ParseHHMM(istStr)
	}

	const pkQ = `SELECT COALESCE(LTRIM(RTRIM(PKBS1)),''), COALESCE(LTRIM(RTRIM(PKBS2)),'')
		FROM dbo.PERSONENKALENDER WHERE PKFINR = @finr AND PKPENR = @penr AND PKDATUM = @datum`
	var bs1, bs2 string
	pkErr := db.QueryRowContext(qCtx, pkQ,
		sql.Named("finr", item.CompanyID), sql.Named("penr", item.EmployeeNo),
		sql.Named("datum", item.Day.Format(dayDateLayout)),
	).Scan(&bs1, &bs2)
	if pkErr != nil && !errors.Is(pkErr, sql.ErrNoRows) {
		return DayBucketInput{}, fmt.Errorf("query PERSONENKALENDER for tariff: %w", pkErr)
	}
	if pkErr == nil {
		if bs1 != "" {
			in.CalendarKeys = append(in.CalendarKeys, bs1)
		}
		if bs2 != "" {
			in.CalendarKeys = append(in.CalendarKeys, bs2)
		}
	}

	const bzQ = `SELECT BZLNR, COALESCE(BZUK,''), COALESCE(BZUG,''), COALESCE(BZAK,''), COALESCE(BZAG,''),
		COALESCE(LTRIM(RTRIM(BZBS)),'A'), COALESCE(BZFT,0)
		FROM dbo.BUZEITEN
		WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag AND COALESCE(BZLKZ,0) = 0
		ORDER BY BZFT, BZAK, BZLNR`
	rows, err := db.QueryContext(qCtx, bzQ,
		sql.Named("finr", item.CompanyID), sql.Named("penr", item.EmployeeNo), sql.Named("tag", item.Day),
	)
	if err != nil {
		return DayBucketInput{}, fmt.Errorf("query BUZEITEN for tariff: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var iv WorkInterval
		var ft int
		if err := rows.Scan(&iv.SeqNo, &iv.RawIn, &iv.RawOut, &iv.CalcIn, &iv.CalcOut, &iv.BookingKey, &ft); err != nil {
			return DayBucketInput{}, fmt.Errorf("scan BUZEITEN for tariff: %w", err)
		}
		iv.NextDay = ft != 0
		in.Intervals = append(in.Intervals, iv)
	}
	return in, rows.Err()
}

func (c *TariffCalcComponent) loadMonthAccounts(ctx context.Context, finr, penr, year, month int) (map[string]*monthAccountRow, map[string]float64, error) {
	prevY, prevM := year, month-1
	if prevM < 1 {
		prevM = 12
		prevY--
	}

	prevRows, err := c.loadPrevMonthAccounts(ctx, finr, penr, prevY, prevM)
	if err != nil {
		return nil, nil, err
	}
	curRows, err := c.loadCurMonthAccounts(ctx, finr, penr, year, month)
	if err != nil {
		return nil, nil, err
	}
	return curRows, prevRows, nil
}

func (c *TariffCalcComponent) loadPrevMonthAccounts(ctx context.Context, finr, penr, year, month int) (map[string]float64, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	const prevQ = `SELECT LTRIM(RTRIM(ZWZKT)), COALESCE(ZWM, '00:00')
		FROM dbo.ZEITKONTENWERTE
		WHERE ZWFINR = @finr AND ZWPENR = @penr AND ZWJAHR = @y AND ZWMON = @m`
	prevRows := make(map[string]float64)
	pr, err := db.QueryContext(qCtx, prevQ,
		sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("y", year), sql.Named("m", month),
	)
	if err != nil {
		return nil, fmt.Errorf("query prev ZEITKONTENWERTE: %w", err)
	}
	defer func() { _ = pr.Close() }()
	for pr.Next() {
		var zkt, zm string
		if scanErr := pr.Scan(&zkt, &zm); scanErr != nil {
			return nil, fmt.Errorf("scan prev ZEITKONTENWERTE: %w", scanErr)
		}
		prevRows[zkt] = ParseTariffValue(zm)
	}
	if rerr := pr.Err(); rerr != nil {
		return nil, fmt.Errorf("iterate prev ZEITKONTENWERTE: %w", rerr)
	}
	return prevRows, nil
}

func (c *TariffCalcComponent) loadCurMonthAccounts(ctx context.Context, finr, penr, year, month int) (map[string]*monthAccountRow, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	const curQ = `SELECT LTRIM(RTRIM(ZWZKT)),
		COALESCE(ZWT01,''),COALESCE(ZWT02,''),COALESCE(ZWT03,''),COALESCE(ZWT04,''),COALESCE(ZWT05,''),
		COALESCE(ZWT06,''),COALESCE(ZWT07,''),COALESCE(ZWT08,''),COALESCE(ZWT09,''),COALESCE(ZWT10,''),
		COALESCE(ZWT11,''),COALESCE(ZWT12,''),COALESCE(ZWT13,''),COALESCE(ZWT14,''),COALESCE(ZWT15,''),
		COALESCE(ZWT16,''),COALESCE(ZWT17,''),COALESCE(ZWT18,''),COALESCE(ZWT19,''),COALESCE(ZWT20,''),
		COALESCE(ZWT21,''),COALESCE(ZWT22,''),COALESCE(ZWT23,''),COALESCE(ZWT24,''),COALESCE(ZWT25,''),
		COALESCE(ZWT26,''),COALESCE(ZWT27,''),COALESCE(ZWT28,''),COALESCE(ZWT29,''),COALESCE(ZWT30,''),
		COALESCE(ZWT31,''),COALESCE(ZWWV,''),COALESCE(ZWM,''),COALESCE(ZWMK,'')
		FROM dbo.ZEITKONTENWERTE
		WHERE ZWFINR = @finr AND ZWPENR = @penr AND ZWJAHR = @y AND ZWMON = @m`
	curRows := make(map[string]*monthAccountRow)
	cr, err := db.QueryContext(qCtx, curQ,
		sql.Named("finr", finr), sql.Named("penr", penr), sql.Named("y", year), sql.Named("m", month),
	)
	if err != nil {
		return nil, fmt.Errorf("query cur ZEITKONTENWERTE: %w", err)
	}
	defer func() { _ = cr.Close() }()

	for cr.Next() {
		var zkt, wv, zm, zmk string
		var ds [maxDaysInMonth]string
		dest := make([]any, 0, maxDaysInMonth+4)
		dest = append(dest, &zkt)
		for i := range maxDaysInMonth {
			dest = append(dest, &ds[i])
		}
		dest = append(dest, &wv, &zm, &zmk)
		if scanErr := cr.Scan(dest...); scanErr != nil {
			return nil, fmt.Errorf("scan cur ZEITKONTENWERTE: %w", scanErr)
		}
		row := &monthAccountRow{
			AccountID: zkt,
			CarryIn:   ParseTariffValue(wv),
			MonthVal:  ParseTariffValue(zm),
			CorrVal:   ParseTariffValue(zmk),
			Exists:    true,
		}
		for i := range maxDaysInMonth {
			row.Days[i+1] = ParseTariffValue(ds[i])
		}
		curRows[zkt] = row
	}
	if rerr := cr.Err(); rerr != nil {
		return nil, fmt.Errorf("iterate cur ZEITKONTENWERTE: %w", rerr)
	}
	return curRows, nil
}

func (c *TariffCalcComponent) persistMonthAccounts(ctx context.Context, finr, penr, year, month int, curRows map[string]*monthAccountRow) error {
	firstDay := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, c.loc)
	_, firstKW := firstDay.ISOWeek()
	firstWD := ISOWeekday(firstDay)

	for _, row := range curRows {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("persist ZEITKONTENWERTE canceled: %w", ctxErr)
		}
		if row == nil || (row.Exists && !row.Dirty) {
			continue
		}
		if err := c.upsertOneAccountRow(ctx, finr, penr, year, month, firstKW, firstWD, row); err != nil {
			return err
		}
	}
	return nil
}

func (c *TariffCalcComponent) upsertOneAccountRow(ctx context.Context, finr, penr, year, month, firstKW, firstWD int, row *monthAccountRow) error {
	var weeks [maxMonthWeeks + 1]float64
	daysInMonth := time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, c.loc).Day()
	for d := 1; d <= daysInMonth; d++ {
		slot := MonthWeekSlot(time.Date(year, time.Month(month), d, 0, 0, 0, 0, c.loc))
		weeks[slot] += row.Days[d]
	}

	args := make([]any, 0, zkwTotalArgCount)
	args = append(args,
		sql.Named("finr", finr), sql.Named("penr", penr),
		sql.Named("y", year), sql.Named("m", month), sql.Named("zkt", row.AccountID),
		sql.Named("kw1", firstKW), sql.Named("tag", firstWD),
		sql.Named("wv", FormatTariffValue(row.CarryIn)),
		sql.Named("w1", FormatTariffValue(weeks[1])), sql.Named("w2", FormatTariffValue(weeks[2])),
		sql.Named("w3", FormatTariffValue(weeks[3])), sql.Named("w4", FormatTariffValue(weeks[4])),
		sql.Named("w5", FormatTariffValue(weeks[5])), sql.Named("w6", FormatTariffValue(weeks[6])),
		sql.Named("zm", FormatTariffValue(row.MonthVal)),
		sql.Named("zmk", FormatTariffValue(row.CorrVal)),
	)
	for d := 1; d <= maxDaysInMonth; d++ {
		args = append(args, sql.Named(fmt.Sprintf("t%02d", d), FormatTariffValue(row.Days[d])))
	}

	if row.Exists {
		const updQ = `UPDATE dbo.ZEITKONTENWERTE SET
			ZWT01=@t01,ZWT02=@t02,ZWT03=@t03,ZWT04=@t04,ZWT05=@t05,ZWT06=@t06,ZWT07=@t07,ZWT08=@t08,ZWT09=@t09,ZWT10=@t10,
			ZWT11=@t11,ZWT12=@t12,ZWT13=@t13,ZWT14=@t14,ZWT15=@t15,ZWT16=@t16,ZWT17=@t17,ZWT18=@t18,ZWT19=@t19,ZWT20=@t20,
			ZWT21=@t21,ZWT22=@t22,ZWT23=@t23,ZWT24=@t24,ZWT25=@t25,ZWT26=@t26,ZWT27=@t27,ZWT28=@t28,ZWT29=@t29,ZWT30=@t30,
			ZWT31=@t31,ZWWV=@wv,ZWW1=@w1,ZWW2=@w2,ZWW3=@w3,ZWW4=@w4,ZWW5=@w5,ZWW6=@w6,ZWM=@zm,ZWMK=@zmk
			WHERE ZWFINR=@finr AND ZWPENR=@penr AND ZWJAHR=@y AND ZWMON=@m AND ZWZKT=@zkt`
		return execTraced(ctx, c.sql, "TariffCalc.UpdateZKW", updQ, args...)
	}

	const insQ = `INSERT INTO dbo.ZEITKONTENWERTE
		(ZWFINR,ZWPENR,ZWJAHR,ZWMON,ZWZKT,ZWKW1,ZWTAG,ZWWV,ZWW1,ZWW2,ZWW3,ZWW4,ZWW5,ZWW6,ZWM,ZWMK,
		 ZWT01,ZWT02,ZWT03,ZWT04,ZWT05,ZWT06,ZWT07,ZWT08,ZWT09,ZWT10,ZWT11,ZWT12,ZWT13,ZWT14,ZWT15,
		 ZWT16,ZWT17,ZWT18,ZWT19,ZWT20,ZWT21,ZWT22,ZWT23,ZWT24,ZWT25,ZWT26,ZWT27,ZWT28,ZWT29,ZWT30,ZWT31)
		VALUES
		(@finr,@penr,@y,@m,@zkt,@kw1,@tag,@wv,@w1,@w2,@w3,@w4,@w5,@w6,@zm,@zmk,
		 @t01,@t02,@t03,@t04,@t05,@t06,@t07,@t08,@t09,@t10,@t11,@t12,@t13,@t14,@t15,
		 @t16,@t17,@t18,@t19,@t20,@t21,@t22,@t23,@t24,@t25,@t26,@t27,@t28,@t29,@t30,@t31)`
	return execTraced(ctx, c.sql, "TariffCalc.InsertZKW", insQ, args...)
}

func (c *TariffCalcComponent) deleteQueueItem(ctx context.Context, item tariffQueueItem) error {
	const q = `DELETE FROM dbo.TARIFBEARBEITUNGEN WHERE TBFINR = @finr AND TBPENR = @penr AND TBTAG = @tag`
	return execTraced(ctx, c.sql, "TariffCalc.DeleteQueue", q,
		sql.Named("finr", item.CompanyID), sql.Named("penr", item.EmployeeNo), sql.Named("tag", item.Day),
	)
}
