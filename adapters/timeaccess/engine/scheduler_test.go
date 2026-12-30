package engine

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otuschhoff/seki/config"
)

type stubComp struct {
	id    string
	calls atomic.Int32
	fn    func(ctx context.Context, dryRun bool) (RunResult, error)
}

func (s *stubComp) ID() string          { return s.id }
func (s *stubComp) Name() string        { return "Stub " + s.id }
func (s *stubComp) Description() string { return "test component" }
func (s *stubComp) Run(ctx context.Context, dryRun bool, _ *slog.Logger) (RunResult, error) {
	s.calls.Add(1)
	if s.fn != nil {
		return s.fn(ctx, dryRun)
	}
	return RunResult{Items: 1, Summary: "ok"}, nil
}

func TestTimeUtilParsingFormattingAndOverlap(t *testing.T) {
	t.Parallel()
	if m, ok := ParseHHMM("24:00"); !ok || m != 1440 {
		t.Fatalf("ParseHHMM(24:00) = (%d, %v)", m, ok)
	}
	if m, ok := ParseSignedHHMM("-01:20"); !ok || m != -80 {
		t.Fatalf("ParseSignedHHMM(-01:20) = (%d, %v)", m, ok)
	}
	if got := FormatSignedHHMM(-80); got != "-01:20" {
		t.Fatalf("FormatSignedHHMM(-80) = %q", got)
	}
	if got := FormatTariffValue(42.0 + 58.0/60.0); got != "42:58" {
		t.Fatalf("FormatTariffValue = %q", got)
	}
	if got := OverlapMinutes(18*60, 26*60, 20*60, 24*60); got != 240 {
		t.Fatalf("OverlapMinutes = %d, want 240", got)
	}
	wed := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	if ISOWeekday(wed) != 3 {
		t.Fatalf("ISOWeekday(Wed) = %d, want 3", ISOWeekday(wed))
	}
	if MonthWeekSlot(wed) != 5 {
		t.Fatalf("MonthWeekSlot(2026-12-30) = %d, want 5", MonthWeekSlot(wed))
	}
}

func TestEngineToggleScheduleDryRunAndManualTrigger(t *testing.T) {
	t.Parallel()
	eng := NewEngine(time.UTC, slog.Default())
	fakeNow := time.Date(2026, 12, 30, 8, 30, 0, 0, time.UTC) // Wednesday
	eng.clock = func() time.Time { return fakeNow }

	var seenDryRun atomic.Bool
	comp := &stubComp{
		id: "sample",
		fn: func(_ context.Context, dryRun bool) (RunResult, error) {
			seenDryRun.Store(dryRun)
			return RunResult{Items: 3, Summary: "processed 3 items"}, nil
		},
	}
	if err := eng.Register(comp, ComponentConfig{
		Enabled:     false,
		DryRun:      true,
		Interval:    config.Duration(5 * time.Minute),
		WindowStart: "07:00",
		WindowEnd:   "20:00",
		Weekdays:    []string{"Mon", "Tue", "Wed", "Thu", "Fri"},
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Disabled component does not run on tick.
	eng.tickOnce(t.Context())
	eng.wg.Wait()
	if comp.calls.Load() != 0 {
		t.Fatalf("expected 0 calls while disabled, got %d", comp.calls.Load())
	}

	// Manual trigger works even while disabled and supports dry_run override.
	dryFalse := false
	run, err := eng.Trigger(t.Context(), "sample", &dryFalse)
	if err != nil {
		t.Fatalf("Trigger: %v", err)
	}
	if run.Status != statusOK || run.Items != 3 || seenDryRun.Load() {
		t.Fatalf("unexpected manual trigger run: %+v", run)
	}

	// Enable via UpdateConfig -> scheduled tick runs in configured dry_run=true mode.
	en := true
	st, err := eng.UpdateConfig("sample", JobConfigUpdate{Enabled: &en})
	if err != nil || !st.Enabled || !st.DryRun {
		t.Fatalf("UpdateConfig: st=%+v err=%v", st, err)
	}
	fakeNow = fakeNow.Add(6 * time.Minute)
	eng.tickOnce(t.Context())
	eng.wg.Wait()
	if comp.calls.Load() != 2 || !seenDryRun.Load() {
		t.Fatalf("expected scheduled dry-run call, calls=%d dryRun=%v", comp.calls.Load(), seenDryRun.Load())
	}

	// Outside weekday (Sunday) -> does not run.
	fakeNow = time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)
	eng.tickOnce(t.Context())
	eng.wg.Wait()
	if comp.calls.Load() != 2 {
		t.Fatalf("expected Sunday tick skipped, got calls=%d", comp.calls.Load())
	}

	// Verify run history (newest first).
	runs, ok := eng.ListRuns("sample", 10)
	if !ok || len(runs) != 2 || runs[0].Status != statusDryRun || runs[1].Trigger != triggerManual {
		t.Fatalf("unexpected run history: %+v (ok=%v)", runs, ok)
	}

	// Error reporting increments runs_failed.
	comp.fn = func(_ context.Context, _ bool) (RunResult, error) {
		return RunResult{}, errors.New("db timeout")
	}
	if _, err := eng.Trigger(t.Context(), "sample", nil); err == nil {
		t.Fatal("expected trigger error")
	}
	finalSt, _ := eng.GetStatus("sample")
	if finalSt.RunsTotal != 3 || finalSt.RunsFailed != 1 || finalSt.LastStatus != statusError {
		t.Fatalf("unexpected final status: %+v", finalSt)
	}
}
