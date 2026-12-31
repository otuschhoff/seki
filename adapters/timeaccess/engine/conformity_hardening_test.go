package engine

import (
	"context"
	"database/sql/driver"
	"errors"
	"log/slog"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEnginePanicRecoveryAndConcurrentBusy(t *testing.T) {
	t.Parallel()
	eng := NewEngine(time.UTC, slog.Default())

	panicker := &stubComp{
		id: "panicker",
		fn: func(_ context.Context, _ bool) (RunResult, error) {
			panic("simulated nil dereference")
		},
	}
	if err := eng.Register(panicker, ComponentConfig{}); err != nil {
		t.Fatalf("Register panicker: %v", err)
	}

	run, err := eng.Trigger(t.Context(), "panicker", nil)
	if err == nil || !strings.Contains(err.Error(), "panic in component panicker") {
		t.Fatalf("expected recovered panic error, got run=%+v err=%v", run, err)
	}
	if run.Status != statusError {
		t.Fatalf("expected statusError after panic, got %+v", run)
	}
	st, ok := eng.GetStatus("panicker")
	if !ok || st.Running || st.RunsTotal != 1 || st.RunsFailed != 1 {
		t.Fatalf("expected clean state after panic recovery, got %+v", st)
	}

	// Verify runMu was released and component can run cleanly again.
	panicker.fn = func(_ context.Context, _ bool) (RunResult, error) {
		return RunResult{Items: 2, Summary: "recovered"}, nil
	}
	run2, err := eng.Trigger(t.Context(), "panicker", nil)
	if err != nil || run2.Status != statusOK || run2.Items != 2 {
		t.Fatalf("post-panic run failed: run=%+v err=%v", run2, err)
	}

	// Verify concurrent Trigger while a run is active returns ErrComponentBusy.
	started := make(chan struct{})
	release := make(chan struct{})
	blocker := &stubComp{
		id: "blocker",
		fn: func(_ context.Context, _ bool) (RunResult, error) {
			close(started)
			<-release
			return RunResult{Items: 1}, nil
		},
	}
	if err := eng.Register(blocker, ComponentConfig{}); err != nil {
		t.Fatalf("Register blocker: %v", err)
	}
	doneCh := make(chan error, 1)
	go func() {
		_, runErr := eng.Trigger(t.Context(), "blocker", nil)
		doneCh <- runErr
	}()
	<-started
	if _, busyErr := eng.Trigger(t.Context(), "blocker", nil); !errors.Is(busyErr, ErrComponentBusy) {
		t.Fatalf("expected ErrComponentBusy, got %v", busyErr)
	}
	close(release)
	if runErr := <-doneCh; runErr != nil {
		t.Fatalf("blocker run err: %v", runErr)
	}
}

func TestTariffCalcManualInputPreservationDirtyTrackingAndPhaseCError(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	rules := map[int][]TariffRule{
		1: {
			{TariffID: 1, RuleNo: "C10131", Condition: "[131] > 0", Formula: "[131]", Target: "130"},
			{TariffID: 1, RuleNo: "C11021", Formula: "[100] + [101] + [102]", Target: "100"},
		},
	}
	curRows := map[string]*monthAccountRow{
		// Operator-entered manual monthly inputs (ZWT01..31 all 0, value lives only in ZWM).
		"102": {AccountID: "102", MonthVal: 2.5, Exists: true},
		"131": {AccountID: "131", MonthVal: 60.0, Exists: true},
		// Untouched existing account that must remain Dirty == false.
		"999": {AccountID: "999", MonthVal: 1.0, Exists: true},
	}
	prevRows := map[string]float64{"100": 40.0}
	carrySet := map[string]bool{"100": true, "130": true}
	dailyAccts := map[string]float64{"101": 1.5}

	if err := applyDailyAndMonthlyRules(day, dailyAccts, carrySet, curRows, prevRows, rules, 1); err != nil {
		t.Fatalf("applyDailyAndMonthlyRules: %v", err)
	}
	row102, row130, row100, row999 := curRows["102"], curRows["130"], curRows["100"], curRows["999"]
	if row102 == nil || math.Abs(row102.MonthVal-2.5) > 1e-6 {
		t.Fatalf("manual input acct 102 was overwritten: got %+v, want 2.5", row102)
	}
	if row130 == nil || math.Abs(row130.MonthVal-60.0) > 1e-6 {
		t.Fatalf("cap override acct 130 = %+v, want 60.0", row130)
	}
	if row100 == nil || math.Abs(row100.MonthVal-44.0) > 1e-6 {
		t.Fatalf("flextime acct 100 = %+v, want 44.0 (40 + 1.5 + 2.5)", row100)
	}
	if row999 == nil || row999.Dirty {
		t.Fatalf("untouched existing account 999 should not be marked Dirty: %+v", row999)
	}

	// Verify malformed Phase C rule propagates an error instead of being silently discarded.
	badRules := map[int][]TariffRule{
		1: {{TariffID: 1, RuleNo: "C00001", Formula: "unknownFunc(1)", Target: "100"}},
	}
	if err := applyDailyAndMonthlyRules(day, dailyAccts, carrySet, curRows, prevRows, badRules, 1); err == nil {
		t.Fatal("expected Phase C formula error to propagate")
	}
}

func TestTariffExprEdgeCasesAndCycleProtection(t *testing.T) {
	t.Parallel()
	env := &TariffEnv{Date: time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), Accounts: map[string]float64{"10": 5}}
	if v, err := EvalTariffExpr("-([10] / 0) + 3", env); err != nil || math.Abs(v-3) > 1e-6 {
		t.Fatalf("div-by-zero / unary minus = (%v, %v), want (3, nil)", v, err)
	}
	if ok, err := EvalTariffBool("[10] >= 5 and [10] <= 5 and [10] <> 4", env); err != nil || !ok {
		t.Fatalf("comparison operators = (%v, %v), want (true, nil)", ok, err)
	}
	if _, err := EvalTariffExpr("[unterminated", env); err == nil {
		t.Fatal("expected error for unterminated bracket")
	}
	if _, err := EvalTariffExpr("(1 + 2", env); err == nil {
		t.Fatal("expected error for missing closing paren")
	}
	cycleRules := map[int][]TariffRule{
		1: {{TariffID: 1, RuleNo: "A00001", Formula: "[*MK1]"}},
	}
	if err := EvaluateTariffPhase('A', cycleRules, 1, env); err == nil || !strings.Contains(err.Error(), "recursion limit") {
		t.Fatalf("expected macro recursion limit error, got %v", err)
	}
}

func TestDayCalcCachingRotatingPlanAndIntervalPersistence(t *testing.T) {
	t.Parallel()
	var planQueries, breakQueries, roundQueries atomic.Int32
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM dbo.BUCHUNGEN"):
				return &mockSQLRows{cols: []string{"tp", "soll"}, data: [][]driver.Value{{int64(7), "08:00"}}}, nil
			case strings.Contains(q, "FROM dbo.TAGESPLAENE"):
				planQueries.Add(1)
				return &mockSQLRows{
					cols: []string{"id", "sz", "rv", "rb", "brk", "rnd", "dga", "dg"},
					data: [][]driver.Value{{int64(7), "08:00", "", "", int64(4), int64(1), "", ""}},
				}, nil
			case strings.Contains(q, "FROM dbo.BUZEITEN"):
				return &mockSQLRows{
					cols: []string{"lnr", "uk", "ug", "ak", "ag", "ist", "bs", "ft", "np", "na", "nf", "nr"},
					data: [][]driver.Value{{int64(1), "08:00", "16:30", "08:00", "16:30", "", "A", int64(0), false, false, false, false}},
				}, nil
			case strings.Contains(q, "FROM dbo.PAUSEN"):
				breakQueries.Add(1)
				return &mockSQLRows{
					cols: []string{"name", "dur", "thr", "ws", "we"},
					data: [][]driver.Value{{"Pause 1", "00:30", "06:00", "", ""}},
				}, nil
			case strings.Contains(q, "FROM dbo.RUNDUNGEN"):
				roundQueries.Add(1)
				return &mockSQLRows{
					cols: []string{"kg", "from", "to", "act", "neu", "kar"},
					data: [][]driver.Value{{"I", "10:00", "23:59", "B", int64(1), int64(0)}},
				}, nil
			case strings.Contains(q, "FROM dbo.ARBEITSPLAENE"):
				return &mockSQLRows{cols: []string{"arwo"}, data: [][]driver.Value{{int64(10)}, {int64(20)}}}, nil
			default:
				return &mockSQLRows{}, nil
			}
		},
	}

	dc := NewDayCalcComponent(newTestSQLProvider(t, h), DayCalcConfig{}, time.UTC)
	day := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)

	// Run RecalculateDay twice for two different employees sharing plan 7 -> cache coalesces SQL!
	if err := dc.RecalculateDay(t.Context(), 1, 100, day, false, slog.Default()); err != nil {
		t.Fatalf("RecalculateDay #1: %v", err)
	}
	if err := dc.RecalculateDay(t.Context(), 1, 101, day, false, slog.Default()); err != nil {
		t.Fatalf("RecalculateDay #2: %v", err)
	}
	if planQueries.Load() != 1 || breakQueries.Load() != 1 || roundQueries.Load() != 1 {
		t.Fatalf("expected 1 cached query each (plan=%d break=%d round=%d)", planQueries.Load(), breakQueries.Load(), roundQueries.Load())
	}

	// Verify BZIST/BZNV UPDATE dbo.BUZEITEN was emitted because raw BZIST was empty.
	sawBzUpdate := false
	for _, ex := range h.execs {
		if strings.Contains(ex, "UPDATE dbo.BUZEITEN SET BZIST") {
			sawBzUpdate = true
			break
		}
	}
	if !sawBzUpdate {
		t.Fatal("expected DayCalc to persist updated BZIST/BZNV to dbo.BUZEITEN")
	}

	// Verify ARBEITSPLAENE rotating weekly schedule lookup.
	w, err := dc.resolveRotatingWeekPlan(t.Context(), 1, day)
	if err != nil || (w != 10 && w != 20) {
		t.Fatalf("resolveRotatingWeekPlan = (%d, %v), want 10 or 20", w, err)
	}
}

func TestPCClockAccessZDBValidationAndB0Toggle(t *testing.T) {
	t.Parallel()
	zdbCases := []struct {
		code, ext string
		want      int
	}{
		{"A0", "0;", -1},
		{"A0", "2;", 3},
		{"A0", "4;", 4},
		{"A0", "5;", 4},
		{"A0", "8;", 1},
		{"A0", ":;", 9},
		{"A0", ">;", 10},
		{"A0", "A;", 0},
		{"a0", "0;", 0},
	}
	for _, tc := range zdbCases {
		if got := AccessZDBValue(tc.code, tc.ext); got != tc.want {
			t.Errorf("AccessZDBValue(%q, %q) = %d, want %d", tc.code, tc.ext, got, tc.want)
		}
	}

	// End-to-end staged access punch + unknown badge rejection.
	ts := time.Date(2026, 12, 30, 8, 30, 0, 0, time.UTC)
	var lookupCount atomic.Int32
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM dbo.STEMPELUNGEN"):
				return &mockSQLRows{
					cols: []string{"fk", "aus", "fo", "zeit", "lnr", "ti", "kz", "kst", "sz"},
					data: [][]driver.Value{
						{"02001", float64(42), int64(0), ts, int64(1), int64(257), "A0", "0;", false},
						{"02001", float64(999), int64(0), ts, int64(2), int64(257), "B1", "", false},
					},
				}, nil
			case strings.Contains(q, "FROM dbo.PERSONAL"):
				if lookupCount.Add(1) == 1 {
					return &mockSQLRows{
						cols: []string{"f", "p", "ein", "aus", "akab", "akt", "term"},
						data: [][]driver.Value{{int64(1), float64(42), nil, nil, nil, int64(1), int64(0)}},
					}, nil
				}
				return &mockSQLRows{cols: []string{"f", "p", "ein", "aus", "akab", "akt", "term"}}, nil
			case strings.Contains(q, "FROM dbo.ZUTRITTSDATEN"):
				return &mockSQLRows{cols: []string{"next"}, data: [][]driver.Value{{int64(1)}}}, nil
			default:
				return &mockSQLRows{}, nil
			}
		},
	}

	pc := NewPCClockComponent(newTestSQLProvider(t, h), nil, PCClockConfig{RejectDuplicates: true}, time.UTC)
	res, err := pc.Run(t.Context(), false, slog.Default())
	if err != nil || res.Items != 2 {
		t.Fatalf("PCClock Run: res=%+v err=%v", res, err)
	}
	var sawZutritt, sawFehler bool
	for _, ex := range h.execs {
		if strings.Contains(ex, "INSERT INTO dbo.ZUTRITTSDATEN") {
			sawZutritt = true
		}
		if strings.Contains(ex, "INSERT INTO dbo.STEMPELFEHLER") {
			sawFehler = true
		}
	}
	if !sawZutritt || !sawFehler {
		t.Fatalf("expected ZUTRITTSDATEN=%v and STEMPELFEHLER=%v", sawZutritt, sawFehler)
	}
}

func TestTargetCheckHolidaySyncAndHousekeeping(t *testing.T) {
	t.Parallel()
	holDay := time.Now().UTC().AddDate(0, 0, -2)
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM dbo.PERSONAL"):
				return &mockSQLRows{
					cols: []string{"f", "p", "hol"},
					data: [][]driver.Value{{int64(1), float64(45), int64(1)}},
				}, nil
			case strings.Contains(q, "FROM dbo.FEIERTAGE"):
				return &mockSQLRows{
					cols: []string{"grp", "d"},
					data: [][]driver.Value{{int64(1), holDay}},
				}, nil
			default:
				return &mockSQLRows{}, nil
			}
		},
	}

	cfg := DefaultConfig().TargetCheck
	cfg.LookbackMonths = 1
	tc := NewTargetCheckComponent(newTestSQLProvider(t, h), nil, cfg, time.UTC)
	res, err := tc.Run(t.Context(), false, slog.Default())
	if err != nil || res.Items != 1 {
		t.Fatalf("TargetCheck Run: res=%+v err=%v", res, err)
	}
	var sawHolSync, sawFlag bool
	for _, ex := range h.execs {
		if strings.Contains(ex, "PERSONENKALENDER") {
			sawHolSync = true
		}
		if strings.Contains(ex, "UPDATE dbo.FLAGS") {
			sawFlag = true
		}
	}
	if !sawHolSync || !sawFlag {
		t.Fatalf("expected holiday sync (%v) and FLAGS update (%v)", sawHolSync, sawFlag)
	}
}

func TestPortalWorkflowAbsenceCancelSkipHolidayAndCorrection(t *testing.T) {
	t.Parallel()
	mon := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	tue := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "ANAKTUELLEEBENE >= 0"):
				return &mockSQLRows{cols: []string{"id"}, data: [][]driver.Value{{int64(10)}}}, nil
			case strings.Contains(q, "FROM dbo.ANTRAEGE"):
				return &mockSQLRows{
					cols: []string{"id", "f", "p", "v", "b", "bs", "z", "st", "g", "sa", "so", "fe"},
					data: [][]driver.Value{
						{int64(20), int64(1), int64(45), mon, tue, "UG", int64(-100), nil, "vacation", false, false, false},
					},
				}, nil
			case strings.Contains(q, "FROM dbo.PERSONENKALENDER"):
				// Mark first day as FG holiday -> skipped because ANFEIERTAG=false!
				return &mockSQLRows{cols: []string{"bs"}, data: [][]driver.Value{{"FG"}}}, nil
			case strings.Contains(q, "FROM dbo.BUCHUNGSANTRAEGETAG"):
				return &mockSQLRows{
					cols: []string{"u", "del", "ft", "ak", "ag", "bem", "bs", "m"},
					data: [][]driver.Value{{int64(1), false, false, "08:00", "16:30", "fixed", "A", "M"}},
				}, nil
			case strings.Contains(q, "FROM dbo.BUCHUNGSANTRAEGEPAUSE"):
				return &mockSQLRows{cols: []string{"u", "del", "v", "b", "bem", "m"}}, nil
			case strings.Contains(q, "FROM dbo.BUCHUNGSANTRAEGE"):
				return &mockSQLRows{
					cols: []string{"id", "f", "p", "tag", "actor"},
					data: [][]driver.Value{{int64(30), int64(1), int64(45), mon, int64(7)}},
				}, nil
			default:
				return &mockSQLRows{}, nil
			}
		},
	}

	wf := NewPortalWorkflowComponent(newTestSQLProvider(t, h), nil, DefaultConfig().PortalWorkflow, time.UTC)
	res, err := wf.Run(t.Context(), false, slog.Default())
	if err != nil || res.Items != 3 {
		t.Fatalf("PortalWorkflow Run: res=%+v err=%v", res, err)
	}
	var sawClearErr, sawExpire bool
	for _, ex := range h.execs {
		if strings.Contains(ex, "SET BUFEHLER = 0") {
			sawClearErr = true
		}
		if strings.Contains(ex, "UPDATE dbo.ANTRAEGE SET ANAKTUELLEEBENE") {
			sawExpire = true
		}
	}
	if !sawClearErr || !sawExpire {
		t.Fatalf("expected BUFEHLER clear (%v) and ANTRAEGE update (%v)", sawClearErr, sawExpire)
	}
}

func TestDigestMailerHeaderSanitizationAndContextCancel(t *testing.T) {
	t.Parallel()
	if got := sanitizeHeader("a@b.com\r\nBcc: evil@attacker.example"); strings.ContainsAny(got, "\r\n") {
		t.Fatalf("sanitizeHeader left CRLF: %q", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			if strings.Contains(q, "FROM dbo.SAMMELEMAIL") {
				return &mockSQLRows{
					cols: []string{"id", "wb", "email", "name", "req", "abs", "from"},
					data: [][]driver.Value{{int64(1), int64(10), "mgr@example.com", "mgr", int64(501), true, "a@example.com"}},
				}, nil
			}
			return &mockSQLRows{}, nil
		},
	}
	comp := NewDigestMailerComponent(newTestSQLProvider(t, h), DigestMailerConfig{Domain: "corp.example.com"})
	if _, err := comp.Run(ctx, false, slog.Default()); err == nil {
		t.Fatal("expected canceled context error from DigestMailer")
	}
}

func TestEngineNotifyEventCoalescingAndCallbackPanicRecovery(t *testing.T) {
	t.Parallel()
	eng := NewEngine(time.UTC, slog.Default())
	if err := eng.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = eng.Stop(context.Background()) })

	eng.SetOnRunComplete(func(JobRun) {
		panic("observer callback panic must be recovered")
	})

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	secondDone := make(chan struct{})
	var runCount atomic.Int32

	comp := &stubComp{
		id: "coalesce",
		fn: func(_ context.Context, _ bool) (RunResult, error) {
			n := runCount.Add(1)
			if n == 1 {
				close(firstStarted)
				<-releaseFirst
			} else if n == 2 {
				close(secondDone)
			}
			return RunResult{Items: 1, Summary: "tick"}, nil
		},
	}
	if err := eng.Register(comp, ComponentConfig{Enabled: true}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Trigger initial event, then blast 5 concurrent events while run #1 is active.
	eng.NotifyEvent(t.Context(), "coalesce")
	<-firstStarted
	for range 5 {
		eng.NotifyEvent(t.Context(), "coalesce")
	}
	close(releaseFirst)

	select {
	case <-secondDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for coalesced follow-up run")
	}
	time.Sleep(50 * time.Millisecond)
	if got := runCount.Load(); got != 2 {
		t.Fatalf("expected exactly 2 runs (1 initial + 1 coalesced), got %d", got)
	}
}

func TestComputeDaySummaryBusinessTripAutoEnd(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	out := ComputeDaySummary(DayCalcInput{
		Day:       day,
		IsPastDay: true,
		Plan:      DayPlan{TargetMin: 8 * 60, FrameStartMin: -1, FrameEndMin: -1, TripEndHHMM: "16:30"},
		Intervals: []WorkInterval{
			{SeqNo: 1, RawIn: "08:00", RawOut: "12:00", BookingKey: "A"},
			{SeqNo: 2, RawIn: "12:30", RawOut: "", BookingKey: "D"}, // open business trip -> closes at TADG 16:30
		},
		ExistingTargetMin: -1,
	})
	if out.ErrorCode != 0 || out.ActualMin != 8*60 || out.BalanceMin != 0 {
		t.Fatalf("expected open D interval closed at TADG 16:30 (8h actual, 0 err), got %+v", out)
	}
}

func TestTariffCalcMetadataCacheCoalescing(t *testing.T) {
	t.Parallel()
	var logicQueries, settingQueries, holidayQueries atomic.Int32
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM dbo.TARIFBEARBEITUNGEN"):
				return &mockSQLRows{
					cols: []string{"f", "p", "tag", "kz"},
					data: [][]driver.Value{{int64(1), float64(45), time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC), int64(0)}},
				}, nil
			case strings.Contains(q, "FROM dbo.TARIFLOGIK"):
				logicQueries.Add(1)
				return &mockSQLRows{cols: []string{"l", "n", "b", "f", "z"}}, nil
			case strings.Contains(q, "FROM dbo.TARIFEINSTELLUNGEN"):
				settingQueries.Add(1)
				return &mockSQLRows{cols: []string{"l", "b", "n", "s", "i", "u", "v", "bi", "z"}}, nil
			case strings.Contains(q, "FROM dbo.FEIERTAGE"):
				holidayQueries.Add(1)
				return &mockSQLRows{cols: []string{"g", "d"}}, nil
			case strings.Contains(q, "FROM dbo.PERSONAL"):
				return &mockSQLRows{cols: []string{"t", "h"}, data: [][]driver.Value{{int64(0), int64(0)}}}, nil
			default:
				return &mockSQLRows{}, nil
			}
		},
	}

	tc := NewTariffCalcComponent(newTestSQLProvider(t, h), DefaultConfig().TariffCalc, time.UTC)
	if _, err := tc.Run(t.Context(), true, slog.Default()); err != nil {
		t.Fatalf("Run #1: %v", err)
	}
	if _, err := tc.Run(t.Context(), true, slog.Default()); err != nil {
		t.Fatalf("Run #2: %v", err)
	}
	if logicQueries.Load() != 1 || settingQueries.Load() != 1 || holidayQueries.Load() != 1 {
		t.Fatalf("expected 1 cached metadata query each (logic=%d settings=%d holidays=%d)",
			logicQueries.Load(), settingQueries.Load(), holidayQueries.Load())
	}
}

func TestTargetCheckBulkHolidayQueryEliminatesNPlusOne(t *testing.T) {
	t.Parallel()
	var calSelects atomic.Int32
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			if strings.Contains(q, "FROM dbo.PERSONENKALENDER") {
				calSelects.Add(1)
				return &mockSQLRows{
					cols: []string{"datum"},
					data: [][]driver.Value{{"20261225"}}, // already occupied
				}, nil
			}
			return &mockSQLRows{}, nil
		},
	}
	tc := NewTargetCheckComponent(newTestSQLProvider(t, h), nil, DefaultConfig().TargetCheck, time.UTC)
	dates := []time.Time{
		time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC),
	}
	synced, err := tc.syncEmployeeHolidays(t.Context(), 1, 45, dates, false)
	if err != nil || synced != 2 {
		t.Fatalf("syncEmployeeHolidays = (%d, %v), want (2, nil)", synced, err)
	}
	if calSelects.Load() != 1 {
		t.Fatalf("expected 1 bulk PERSONENKALENDER SELECT for 3 holidays, got %d", calSelects.Load())
	}
}

func TestRetrySeqInsertCollisionAndCancel(t *testing.T) {
	t.Parallel()
	attempts := 0
	err := retrySeqInsert(t.Context(), "test-op",
		func() (int, error) {
			attempts++
			return attempts, nil
		},
		func(seq int) error {
			if seq < 3 {
				return errors.New("mssql: Violation of PRIMARY KEY constraint 'PK_TEST'")
			}
			return nil
		},
	)
	if err != nil || attempts != 3 {
		t.Fatalf("retrySeqInsert = (%v, attempts=%d), want (nil, 3)", err, attempts)
	}

	// Non-PK error fails immediately on attempt 1 without retrying.
	attempts = 0
	err = retrySeqInsert(t.Context(), "test-op",
		func() (int, error) { attempts++; return attempts, nil },
		func(int) error { return errors.New("connection reset") },
	)
	if err == nil || attempts != 1 {
		t.Fatalf("non-PK error should not retry: err=%v attempts=%d", err, attempts)
	}

	// Canceled context fails immediately.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := retrySeqInsert(ctx, "test-op", func() (int, error) { return 1, nil }, func(int) error { return nil }); err == nil {
		t.Fatal("expected canceled context error")
	}
}

func TestEnsureBookingDayConcurrentPKIdempotent(t *testing.T) {
	t.Parallel()
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM dbo.BUCHUNGEN"):
				return &mockSQLRows{cols: []string{"tp", "soll"}}, nil // ErrNoRows
			case strings.Contains(q, "FROM dbo.PERSONAL"):
				return &mockSQLRows{cols: []string{"w", "a"}, data: [][]driver.Value{{int64(1), int64(0)}}}, nil
			case strings.Contains(q, "FROM dbo.WOCHENPLAENE"):
				return &mockSQLRows{cols: []string{"tp"}, data: [][]driver.Value{{int64(2)}}}, nil
			case strings.Contains(q, "FROM dbo.TAGESPLAENE"):
				return &mockSQLRows{
					cols: []string{"id", "sz", "rv", "rb", "brk", "rnd", "dga", "dg"},
					data: [][]driver.Value{{int64(2), "08:00", "", "", int64(0), int64(0), "", ""}},
				}, nil
			default:
				return &mockSQLRows{}, nil
			}
		},
		onExec: func(q string) (driver.Result, error) {
			if strings.Contains(q, "INSERT INTO dbo.BUCHUNGEN") {
				return nil, errors.New("Violation of PRIMARY KEY constraint 'BUCHUNGEN_PK'")
			}
			return mockSQLRes{n: 1}, nil
		},
	}

	dc := NewDayCalcComponent(newTestSQLProvider(t, h), DayCalcConfig{}, time.UTC)
	planID, targetMin, inserted, err := dc.EnsureBookingDay(t.Context(), 1, 45, time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC), false)
	if err != nil || inserted || planID != 2 || targetMin != 8*60 {
		t.Fatalf("concurrent EnsureBookingDay = (plan=%d target=%d ins=%v err=%v), want (2, 480, false, nil)", planID, targetMin, inserted, err)
	}
}

func TestDigestMailerZTMailOptionValidationAndRFC5322(t *testing.T) {
	t.Parallel()

	// Missing Domain must fail closed.
	if _, err := buildZTMailOptions(DigestMailerConfig{}, nil, nil); err == nil {
		t.Fatal("expected error when digest_mailer.domain is empty")
	}

	// Host:port relay parsing + port conflict detection.
	host, port, err := parseZTMailRelayPort("mailgw.corp.example.com:587", 0)
	if err != nil || host != "mailgw.corp.example.com" || port != 587 {
		t.Fatalf("parseZTMailRelayPort = (%q, %d, %v), want (mailgw.corp.example.com, 587, nil)", host, port, err)
	}
	if _, _, err := parseZTMailRelayPort("mailgw.corp.example.com:587", 25); err == nil {
		t.Fatal("expected conflict error when Relay port and explicit Port differ")
	}

	// Auth mode + TLS file validation via ztmail/client.ValidateTLSFiles.
	if _, _, _, err := resolveZTMailAuthAndTLS(DigestMailerConfig{Auth: "mtls-external"}); err == nil {
		t.Fatal("expected error for mtls-external without client cert/key")
	}
	if _, _, _, err := resolveZTMailAuthAndTLS(DigestMailerConfig{Auth: "gssapi", ClientCertPath: "/tmp/c.pem"}); err == nil {
		t.Fatal("expected error for gssapi combined with client_cert_path")
	}
	if _, _, _, err := resolveZTMailAuthAndTLS(DigestMailerConfig{Auth: "plain"}); err == nil {
		t.Fatal("expected error for unsupported auth mode plain")
	}

	// Default GSSAPI options build cleanly and validate with ztmail/client.New when backed by DNS-only/AD client.
	opts, err := buildZTMailOptions(DigestMailerConfig{
		Domain:   "corp.example.com",
		Relay:    "mailgw.corp.example.com:587",
		Hostname: "seki.corp.example.com",
		Realm:    "CORP.EXAMPLE.COM",
		SPN:      "smtp/mailgw.corp.example.com",
		TLSMode:  "required",
	}, nil, slog.Default())
	if err != nil {
		t.Fatalf("buildZTMailOptions(valid GSSAPI): %v", err)
	}
	if opts.Relay != "mailgw.corp.example.com" || opts.Port != 587 || opts.Auth != "gssapi" || opts.TLS != "required" {
		t.Fatalf("unexpected ztmail options: %+v", opts)
	}

	// RFC 5322 formatting strips header CR/LF injection and sets standard headers.
	raw := string(formatDigestRFC5322(
		"sender@example.com\r\nBcc: evil@example.com",
		"mgr@example.com\n",
		"Digest\r\nX-Injected: 1",
		"Hello\r\n",
		time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC),
	))
	if strings.Contains(raw, "\r\nBcc:") || strings.Contains(raw, "\r\nX-Injected:") {
		t.Fatalf("CRLF header injection survived sanitization: %q", raw)
	}
	if !strings.Contains(raw, "From: sender@example.comBcc: evil@example.com\r\n") ||
		!strings.Contains(raw, "To: mgr@example.com\r\n") ||
		!strings.Contains(raw, "Content-Type: text/plain; charset=UTF-8\r\n\r\nHello\r\n") {
		t.Fatalf("unexpected RFC 5322 message: %q", raw)
	}
}

func TestSyncTriggerContextCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	comp := NewSyncTriggerComponent(newTestSQLProvider(t, &mockSQLHub{}), &stubSyncer{}, SyncTriggerConfig{})
	if _, err := comp.Run(ctx, false, slog.Default()); err == nil {
		t.Fatal("expected canceled context error from SyncTrigger")
	}
}
