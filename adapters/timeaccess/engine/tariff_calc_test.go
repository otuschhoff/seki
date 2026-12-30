package engine

import (
	"math"
	"testing"
	"time"
)

func TestTariffExprDSLAndMacros(t *testing.T) {
	t.Parallel()
	rules := map[int][]TariffRule{
		1: {
			{TariffID: 1, RuleNo: "A00101", Formula: "[*MK30001]"},
			{TariffID: 1, RuleNo: "C00101", Formula: "[*MK30001]"},
		},
		30001: {
			{TariffID: 30001, RuleNo: "A11001", Formula: "[6] - [101]", Target: "6"},
			{TariffID: 30001, RuleNo: "A11021", Formula: "[*ESMW]", Target: "17"},
			{TariffID: 30001, RuleNo: "A11022", Condition: "[17] > 1", Formula: "1", Target: "17"},
			{TariffID: 30001, RuleNo: "A12031", Condition: "[9001] > 0", Formula: "[*ESUG] + ([*ESUH] / 2)", Target: "14"},
			{TariffID: 30001, RuleNo: "A13061", Condition: "weekday([*D],2) = 7", Formula: "[53] + [9013]", Target: "53"},
			{TariffID: 30001, RuleNo: "C11011", Formula: "[100]", Target: "103"},
			{TariffID: 30001, RuleNo: "C11021", Formula: "[100] + [101] + [102] - [105] - [106]", Target: "100"},
			{TariffID: 30001, RuleNo: "C10104", Condition: "[130] > 0 and [130] < [100] and ([*J] > 2015 or ([*J] = 2015 and [*M] >= 10))", Formula: "[104] + ([100] - [130])", Target: "104"},
			{TariffID: 30001, RuleNo: "C10105", Condition: "[130] >= 0 and [130] < [100]", Formula: "[130]", Target: "100"},
		},
	}

	// Daily phase on Sunday 2026-12-27 with 2 MW intervals + 1 half-day vacation (UH) + 4h afternoon.
	sun := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	dayEnv := &TariffEnv{
		Date:      sun,
		Accounts:  map[string]float64{"6": 8.5, "101": 0.5, "9001": 8.0, "9013": 4.0},
		KeyCounts: map[string]float64{"MW": 2, "UH": 1},
	}
	if err := EvaluateTariffPhase('A', rules, 1, dayEnv); err != nil {
		t.Fatalf("EvaluateTariffPhase A: %v", err)
	}
	if math.Abs(dayEnv.Accounts["6"]-8.0) > 1e-6 {
		t.Fatalf("acct 6 = %v, want 8.0", dayEnv.Accounts["6"])
	}
	if math.Abs(dayEnv.Accounts["17"]-1.0) > 1e-6 {
		t.Fatalf("acct 17 (capped MW) = %v, want 1.0", dayEnv.Accounts["17"])
	}
	if math.Abs(dayEnv.Accounts["14"]-0.5) > 1e-6 {
		t.Fatalf("acct 14 (half vacation) = %v, want 0.5", dayEnv.Accounts["14"])
	}
	if math.Abs(dayEnv.Accounts["53"]-4.0) > 1e-6 {
		t.Fatalf("acct 53 (Sunday hours) = %v, want 4.0", dayEnv.Accounts["53"])
	}

	// Monthly phase: carry-over 48h + 5h monthly delta = 53h -> capped at 50h (acct 130), 3h recorded in acct 104!
	monEnv := &TariffEnv{
		Date:     time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC),
		Accounts: map[string]float64{"100": 48.0, "101": 5.0, "130": 50.0},
	}
	if err := EvaluateTariffPhase('C', rules, 1, monEnv); err != nil {
		t.Fatalf("EvaluateTariffPhase C: %v", err)
	}
	if math.Abs(monEnv.Accounts["103"]-48.0) > 1e-6 || math.Abs(monEnv.Accounts["100"]-50.0) > 1e-6 || math.Abs(monEnv.Accounts["104"]-3.0) > 1e-6 {
		t.Fatalf("unexpected monthly accounts: 103=%v 100=%v 104=%v", monEnv.Accounts["103"], monEnv.Accounts["100"], monEnv.Accounts["104"])
	}
}

func TestBucketDayAccountsNightBandsAndFlexDelta(t *testing.T) {
	t.Parallel()
	settings := []TariffSetting{
		{TariffID: 30001, BookingKey: "A", TargetSign: "-", ActualSign: "+", FromMin: -1, ToMin: -1, AccountID: "101"},
		{TariffID: 30001, BookingKey: "A", ActualSign: "+", FromMin: -1, ToMin: -1, AccountID: "6"},
		{TariffID: 30001, BookingKey: "A", TargetSign: "+", FromMin: -1, ToMin: -1, AccountID: "9001"},
		{TariffID: 30001, BookingKey: "A", ActualSign: "+", FromMin: 20 * 60, ToMin: 24 * 60, AccountID: "9015"},
	}
	accts, counts := BucketDayAccounts(DayBucketInput{
		TargetMin: 8 * 60,
		ActualMin: 9 * 60,
		Intervals: []WorkInterval{
			{SeqNo: 1, RawIn: "13:00", RawOut: "22:30", BookingKey: "A"},
		},
	}, settings)
	if math.Abs(accts["101"]-1.0) > 1e-6 {
		t.Fatalf("flex delta 101 = %v, want 1.0", accts["101"])
	}
	if math.Abs(accts["9001"]-8.0) > 1e-6 {
		t.Fatalf("target 9001 = %v, want 8.0", accts["9001"])
	}
	if math.Abs(accts["9015"]-2.5) > 1e-6 {
		t.Fatalf("night band 9015 (20:00-22:30) = %v, want 2.5", accts["9015"])
	}
	if counts["A"] != 1 {
		t.Fatalf("key count A = %v, want 1", counts["A"])
	}
}
