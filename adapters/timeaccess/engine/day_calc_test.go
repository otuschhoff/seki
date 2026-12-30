package engine

import (
	"testing"
	"time"
)

func TestComputeDaySummaryBreaksGapCreditAndCap(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	deBreaks := []BreakRule{
		{Name: "Pause 1", DurationMin: 30, Threshold: 6 * 60, WindowStart: -1, WindowEnd: -1},
		{Name: "Pause 2", DurationMin: 15, Threshold: 9 * 60, WindowStart: -1, WindowEnd: -1},
	}
	cap10h := []RoundingRule{
		{Target: "I", FromMin: 10 * 60, ToMin: 23*60 + 59, Action: "B"},
	}

	// 1. 08:00-16:30 continuous (8h30m) -> deducts 30m statutory break -> 08:00 actual, 00:00 balance.
	out1 := ComputeDaySummary(DayCalcInput{
		Day:               day,
		Plan:              DayPlan{TargetMin: 8 * 60, FrameStartMin: -1, FrameEndMin: -1},
		Intervals:         []WorkInterval{{SeqNo: 1, RawIn: "08:00", RawOut: "16:30", BookingKey: "A"}},
		BreakRules:        deBreaks,
		RoundingRules:     cap10h,
		ExistingTargetMin: -1,
	})
	if out1.BreakMin != 30 || out1.ActualMin != 8*60 || out1.BalanceMin != 0 || len(out1.Breaks) != 1 {
		t.Fatalf("case 1 unexpected: %+v", out1)
	}

	// 2. Explicitly clocked 30m lunch gap (08:00-12:00 + 12:30-16:30) -> 0m extra break deducted!
	out2 := ComputeDaySummary(DayCalcInput{
		Day:  day,
		Plan: DayPlan{TargetMin: 8 * 60, FrameStartMin: -1, FrameEndMin: -1},
		Intervals: []WorkInterval{
			{SeqNo: 1, RawIn: "08:00", RawOut: "12:00", BookingKey: "A"},
			{SeqNo: 2, RawIn: "12:30", RawOut: "16:30", BookingKey: "A"},
		},
		BreakRules:        deBreaks,
		RoundingRules:     cap10h,
		ExistingTargetMin: -1,
	})
	if out2.BreakMin != 0 || out2.ActualMin != 8*60 || out2.BalanceMin != 0 {
		t.Fatalf("case 2 unexpected: %+v", out2)
	}

	// 3. 11h15m continuous work (07:00-18:15) -> 45m break -> 10h30m net -> 10h00m ArbZG cap (+30m uncredited)!
	out3 := ComputeDaySummary(DayCalcInput{
		Day:               day,
		Plan:              DayPlan{TargetMin: 8 * 60, FrameStartMin: -1, FrameEndMin: -1},
		Intervals:         []WorkInterval{{SeqNo: 1, RawIn: "07:00", RawOut: "18:15", BookingKey: "A"}},
		BreakRules:        deBreaks,
		RoundingRules:     cap10h,
		ExistingTargetMin: -1,
	})
	if out3.BreakMin != 45 || out3.ActualMin != 10*60 || out3.UncreditedMin != 30 || out3.BalanceMin != 2*60 {
		t.Fatalf("case 3 unexpected: %+v", out3)
	}

	// 4. Full-day absence (no punches) -> credits full TargetMin (0 balance).
	out4 := ComputeDaySummary(DayCalcInput{
		Day:               day,
		Plan:              DayPlan{TargetMin: 8 * 60, FrameStartMin: -1, FrameEndMin: -1},
		FullDayAbsence:    true,
		ExistingTargetMin: -1,
	})
	if out4.ActualMin != 8*60 || out4.BalanceMin != 0 {
		t.Fatalf("case 4 unexpected: %+v", out4)
	}
}
