package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/config"
)

const (
	supervisorTick    = 1 * time.Second
	defaultRunTimeout = 10 * time.Minute
	maxRunHistory     = 50
	microsPerMilli    = 1000.0
	triggerSchedule   = "schedule"
	triggerManual     = "manual"
	triggerEvent      = "event"

	statusIdle   = "idle"
	statusOK     = "ok"
	statusDryRun = "dry_run"
	statusError  = "error"
)

// ErrComponentNotFound is returned when a component ID is unknown.
var ErrComponentNotFound = errors.New("engine: component not found")

// ErrComponentBusy is returned when a manual trigger collides with an active run.
var ErrComponentBusy = errors.New("engine: component run already in progress")

// RunResult summarizes a single component execution.
type RunResult struct {
	Items   int
	Summary string
}

// Component is a single independently toggleable, schedulable TimeEngine worker.
type Component interface {
	ID() string
	Name() string
	Description() string
	Run(ctx context.Context, dryRun bool, logger *slog.Logger) (RunResult, error)
}

// JobRun records one completed execution of a component for observability.
type JobRun struct {
	RunID      string  `json:"run_id"`
	Component  string  `json:"component"`
	Trigger    string  `json:"trigger"`
	DryRun     bool    `json:"dry_run"`
	StartedUTC string  `json:"started_utc"`
	DurationMs float64 `json:"duration_ms"`
	Status     string  `json:"status"`
	Items      int     `json:"items"`
	Summary    string  `json:"summary,omitempty"`
	Error      string  `json:"error,omitempty"`
}

// JobStatus is the live snapshot of a component's configuration, schedule, and metrics.
type JobStatus struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Description    string   `json:"description"`
	Enabled        bool     `json:"enabled"`
	DryRun         bool     `json:"dry_run"`
	Running        bool     `json:"running"`
	Interval       string   `json:"interval,omitempty"`
	DailyTimes     []string `json:"daily_times,omitempty"`
	WindowStart    string   `json:"window_start,omitempty"`
	WindowEnd      string   `json:"window_end,omitempty"`
	Weekdays       []string `json:"weekdays,omitempty"`
	LogLevel       string   `json:"log_level,omitempty"`
	ScheduleDesc   string   `json:"schedule_desc"`
	LastRunUTC     string   `json:"last_run_utc,omitempty"`
	LastDurationMs float64  `json:"last_duration_ms"`
	LastStatus     string   `json:"last_status"`
	LastSummary    string   `json:"last_summary,omitempty"`
	LastError      string   `json:"last_error,omitempty"`
	RunsTotal      uint64   `json:"runs_total"`
	RunsFailed     uint64   `json:"runs_failed"`
	ItemsTotal     uint64   `json:"items_total"`
}

// JobConfigUpdate mutates a component's runtime enablement, dry-run, schedule,
// or log level without restarting the daemon.
type JobConfigUpdate struct {
	Enabled     *bool    `json:"enabled,omitempty"`
	DryRun      *bool    `json:"dry_run,omitempty"`
	Interval    *string  `json:"interval,omitempty"`
	DailyTimes  []string `json:"daily_times,omitempty"`
	WindowStart *string  `json:"window_start,omitempty"`
	WindowEnd   *string  `json:"window_end,omitempty"`
	Weekdays    []string `json:"weekdays,omitempty"`
	LogLevel    *string  `json:"log_level,omitempty"`
}

type managedJob struct {
	comp   Component
	runMu  sync.Mutex
	mu     sync.Mutex
	cfg    ComponentConfig
	logger *slog.Logger

	running        bool
	pendingEvent   bool
	lastRunAt      time.Time
	lastDailyStamp string
	lastDurationMs float64
	lastStatus     string
	lastSummary    string
	lastError      string
	runsTotal      uint64
	runsFailed     uint64
	itemsTotal     uint64
	history        []JobRun
}

// Engine coordinates modular TimeEngine components with per-component enable/disable,
// dry-run, schedule evaluation, manual triggers, dedicated loggers, and run history.
type Engine struct {
	loc      *time.Location
	logger   *slog.Logger
	clock    func() time.Time
	onResult func(JobRun)

	mu      sync.RWMutex
	order   []string
	jobs    map[string]*managedJob
	started bool
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	runSeq  atomic.Uint64
}

// NewEngine creates an empty Engine using loc and logger.
func NewEngine(loc *time.Location, logger *slog.Logger) *Engine {
	if loc == nil {
		loc = time.Local
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Engine{
		loc:    loc,
		logger: logger.With("component", "timeengine"),
		clock:  time.Now,
		jobs:   make(map[string]*managedJob),
	}
}

// SetOnRunComplete installs a callback invoked after every component run.
func (e *Engine) SetOnRunComplete(fn func(JobRun)) {
	e.mu.Lock()
	e.onResult = fn
	e.mu.Unlock()
}

// Register adds a Component with its initial ComponentConfig.
func (e *Engine) Register(comp Component, cfg ComponentConfig) error {
	if comp == nil || strings.TrimSpace(comp.ID()) == "" {
		return errors.New("engine: component with non-empty ID is required")
	}
	if err := validateComponentConfig(comp.ID(), cfg); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	id := comp.ID()
	if _, exists := e.jobs[id]; exists {
		return fmt.Errorf("engine: duplicate component %q", id)
	}
	e.order = append(e.order, id)
	e.jobs[id] = &managedJob{
		comp:       comp,
		cfg:        cloneComponentConfig(cfg),
		logger:     buildComponentLogger(e.logger, id, cfg.LogLevel),
		lastStatus: statusIdle,
	}
	return nil
}

// Start starts the background supervisor loop for scheduled component runs.
func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	e.cancel = cancel
	e.started = true
	enabledCount := 0
	for _, id := range e.order {
		if job := e.jobs[id]; job != nil && job.isEnabled() {
			enabledCount++
		}
	}
	e.mu.Unlock()

	e.logger.InfoContext(ctx, "time engine supervisor started", "components", len(e.order), "enabled", enabledCount)
	e.wg.Go(func() {
		e.loop(runCtx)
	})
	return nil
}

// Stop cancels scheduled ticks and waits for any in-flight component runs to finish.
func (e *Engine) Stop(ctx context.Context) error {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return nil
	}
	e.started = false
	cancel := e.cancel
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() {
		e.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("stop time engine: %w", ctx.Err())
	}
}

func (e *Engine) loop(ctx context.Context) {
	defer func() {
		if rec := recover(); rec != nil {
			e.logger.ErrorContext(ctx, "panic recovered in time engine supervisor loop", "panic", rec, "stack", string(debug.Stack()))
		}
	}()
	ticker := time.NewTicker(supervisorTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.tickOnce(ctx)
		}
	}
}

func (e *Engine) tickOnce(ctx context.Context) {
	now := e.clock().In(e.loc)
	e.mu.RLock()
	jobs := make([]*managedJob, 0, len(e.order))
	for _, id := range e.order {
		if job := e.jobs[id]; job != nil {
			jobs = append(jobs, job)
		}
	}
	e.mu.RUnlock()

	for _, job := range jobs {
		dryRun, due := job.checkDue(now)
		if !due {
			continue
		}
		j := job
		dr := dryRun
		e.wg.Go(func() {
			_, _ = e.executeJob(ctx, j, triggerSchedule, dr)
		})
	}
}

// Trigger runs the specified component on demand, optionally overriding dry_run.
func (e *Engine) Trigger(ctx context.Context, id string, dryRunOverride *bool) (JobRun, error) {
	e.mu.RLock()
	job := e.jobs[id]
	e.mu.RUnlock()
	if job == nil {
		return JobRun{}, fmt.Errorf("%w: %s", ErrComponentNotFound, id)
	}
	job.mu.Lock()
	dryRun := job.cfg.DryRun
	job.mu.Unlock()
	if dryRunOverride != nil {
		dryRun = *dryRunOverride
	}
	return e.executeJob(ctx, job, triggerManual, dryRun)
}

// NotifyEvent runs an enabled component asynchronously in response to a domain
// event (e.g. a new time booking triggering day_calc). Concurrent notifications
// arriving while a run is already active are coalesced via pendingEvent into a
// single follow-up pass, avoiding goroutine churn and missed updates.
func (e *Engine) NotifyEvent(ctx context.Context, id string) {
	e.mu.RLock()
	job := e.jobs[id]
	started := e.started
	e.mu.RUnlock()
	if !started || job == nil {
		return
	}
	job.mu.Lock()
	if !job.cfg.Enabled {
		job.mu.Unlock()
		return
	}
	if job.running {
		job.pendingEvent = true
		job.mu.Unlock()
		return
	}
	dryRun := job.cfg.DryRun
	job.mu.Unlock()

	e.wg.Go(func() {
		_, _ = e.executeJob(ctx, job, triggerEvent, dryRun)
	})
}

func runComponentSafe(ctx context.Context, comp Component, dryRun bool, logger *slog.Logger) (RunResult, error) {
	var (
		res RunResult
		err error
	)
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				stack := string(debug.Stack())
				logger.ErrorContext(ctx, "component panicked during execution", "panic", rec, "stack", stack)
				err = fmt.Errorf("panic in component %s: %v", comp.ID(), rec)
			}
		}()
		res, err = comp.Run(ctx, dryRun, logger)
	}()
	if err != nil {
		return res, fmt.Errorf("component %s: %w", comp.ID(), err)
	}
	return res, nil
}

func (e *Engine) executeJob(ctx context.Context, job *managedJob, trigger string, dryRun bool) (JobRun, error) {
	if !job.runMu.TryLock() {
		if trigger == triggerEvent {
			job.mu.Lock()
			job.pendingEvent = true
			job.mu.Unlock()
		}
		return JobRun{}, fmt.Errorf("%w: %s", ErrComponentBusy, job.comp.ID())
	}
	defer job.runMu.Unlock()

	run, err := e.runJobOnceLocked(ctx, job, trigger, dryRun)

	// Drain at most one coalesced follow-up event pass per loop if new events
	// arrived while the run was in flight.
	for ctx.Err() == nil {
		job.mu.Lock()
		followUp := job.pendingEvent && job.cfg.Enabled
		job.pendingEvent = false
		followDry := job.cfg.DryRun
		job.mu.Unlock()
		if !followUp {
			break
		}
		_, _ = e.runJobOnceLocked(ctx, job, triggerEvent, followDry)
	}
	return run, err
}

func (e *Engine) runJobOnceLocked(ctx context.Context, job *managedJob, trigger string, dryRun bool) (JobRun, error) {
	runCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		runCtx, cancel = context.WithTimeout(ctx, defaultRunTimeout)
		defer cancel()
	}

	startedAt := e.clock().UTC()
	job.mu.Lock()
	job.running = true
	logger := job.logger
	job.mu.Unlock()

	res, err := runComponentSafe(runCtx, job.comp, dryRun, logger)
	elapsed := e.clock().UTC().Sub(startedAt)
	durMs := float64(elapsed.Microseconds()) / microsPerMilli

	run := JobRun{
		RunID:      fmt.Sprintf("run-%d", e.runSeq.Add(1)),
		Component:  job.comp.ID(),
		Trigger:    trigger,
		DryRun:     dryRun,
		StartedUTC: startedAt.Format(time.RFC3339Nano),
		DurationMs: durMs,
		Items:      res.Items,
		Summary:    res.Summary,
	}
	logRunOutcome(ctx, logger, &run, err)
	job.recordRun(startedAt, run)

	e.mu.RLock()
	cb := e.onResult
	e.mu.RUnlock()
	if cb != nil && (res.Items > 0 || err != nil || trigger == triggerManual) {
		e.invokeCallbackSafe(ctx, cb, run)
	}
	if err != nil {
		return run, fmt.Errorf("run component %s: %w", job.comp.ID(), err)
	}
	return run, nil
}

func (e *Engine) invokeCallbackSafe(ctx context.Context, cb func(JobRun), run JobRun) {
	defer func() {
		if rec := recover(); rec != nil {
			e.logger.ErrorContext(ctx, "panic recovered in engine onResult callback", "job", run.Component, "panic", rec)
		}
	}()
	cb(run)
}

func logRunOutcome(ctx context.Context, logger *slog.Logger, run *JobRun, err error) {
	switch {
	case err != nil:
		run.Status = statusError
		run.Error = err.Error()
		logger.ErrorContext(ctx, "component run failed", "trigger", run.Trigger, "dry_run", run.DryRun, "duration_ms", run.DurationMs, "err", err)
	case run.DryRun:
		run.Status = statusDryRun
		if run.Items > 0 || run.Trigger == triggerManual {
			logger.InfoContext(ctx, "component dry-run completed", "trigger", run.Trigger, "items", run.Items, "duration_ms", run.DurationMs, "summary", run.Summary)
		} else {
			logger.DebugContext(ctx, "component dry-run idle", "trigger", run.Trigger, "duration_ms", run.DurationMs)
		}
	default:
		run.Status = statusOK
		if run.Items > 0 || run.Trigger == triggerManual {
			logger.InfoContext(ctx, "component run completed", "trigger", run.Trigger, "items", run.Items, "duration_ms", run.DurationMs, "summary", run.Summary)
		} else {
			logger.DebugContext(ctx, "component run idle", "trigger", run.Trigger, "duration_ms", run.DurationMs)
		}
	}
}

// ListStatus returns the live status of all registered components in registration order.
func (e *Engine) ListStatus() []JobStatus {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]JobStatus, 0, len(e.order))
	for _, id := range e.order {
		if job := e.jobs[id]; job != nil {
			out = append(out, job.snapshot())
		}
	}
	return out
}

// GetStatus returns the live status of a single component.
func (e *Engine) GetStatus(id string) (JobStatus, bool) {
	e.mu.RLock()
	job := e.jobs[id]
	e.mu.RUnlock()
	if job == nil {
		return JobStatus{}, false
	}
	return job.snapshot(), true
}

// ListRuns returns recent executions of a component (newest first).
func (e *Engine) ListRuns(id string, limit int) ([]JobRun, bool) {
	e.mu.RLock()
	job := e.jobs[id]
	e.mu.RUnlock()
	if job == nil {
		return nil, false
	}
	return job.listHistory(limit), true
}

// UpdateConfig updates a component's runtime enablement, dry-run, schedule, or log level.
func (e *Engine) UpdateConfig(id string, upd JobConfigUpdate) (JobStatus, error) {
	e.mu.RLock()
	job := e.jobs[id]
	e.mu.RUnlock()
	if job == nil {
		return JobStatus{}, fmt.Errorf("%w: %s", ErrComponentNotFound, id)
	}
	job.mu.Lock()
	next, err := applyJobConfigUpdate(id, job.cfg, upd)
	if err != nil {
		job.mu.Unlock()
		return JobStatus{}, err
	}
	job.cfg = next
	job.logger = buildComponentLogger(e.logger, id, next.LogLevel)
	job.mu.Unlock()

	e.logger.Info("component config updated", "job", id, "enabled", next.Enabled, "dry_run", next.DryRun, "schedule", describeSchedule(next))
	return job.snapshot(), nil
}

func parseIntervalUpdate(iv *string, cur config.Duration) (config.Duration, error) {
	if iv == nil {
		return cur, nil
	}
	s := strings.TrimSpace(*iv)
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid interval %q: %w", s, err)
	}
	return config.Duration(d), nil
}

func applyJobConfigUpdate(id string, cur ComponentConfig, upd JobConfigUpdate) (ComponentConfig, error) {
	next := cloneComponentConfig(cur)
	if upd.Enabled != nil {
		next.Enabled = *upd.Enabled
	}
	if upd.DryRun != nil {
		next.DryRun = *upd.DryRun
	}
	iv, err := parseIntervalUpdate(upd.Interval, next.Interval)
	if err != nil {
		return ComponentConfig{}, err
	}
	next.Interval = iv
	if upd.DailyTimes != nil {
		next.DailyTimes = append([]string(nil), upd.DailyTimes...)
	}
	if upd.WindowStart != nil {
		next.WindowStart = strings.TrimSpace(*upd.WindowStart)
	}
	if upd.WindowEnd != nil {
		next.WindowEnd = strings.TrimSpace(*upd.WindowEnd)
	}
	if upd.Weekdays != nil {
		next.Weekdays = append([]string(nil), upd.Weekdays...)
	}
	if upd.LogLevel != nil {
		next.LogLevel = strings.TrimSpace(*upd.LogLevel)
	}
	if err := validateComponentConfig(id, next); err != nil {
		return ComponentConfig{}, err
	}
	return next, nil
}

func (j *managedJob) isEnabled() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.cfg.Enabled
}

func (j *managedJob) checkDue(nowLocal time.Time) (bool, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.cfg.Enabled || j.running {
		return false, false
	}
	if !weekdayAllowed(nowLocal, j.cfg.Weekdays) || !withinTimeWindow(nowLocal, j.cfg.WindowStart, j.cfg.WindowEnd) {
		return false, false
	}
	if len(j.cfg.DailyTimes) > 0 {
		hhmm := nowLocal.Format("15:04")
		stamp := nowLocal.Format("2006-01-02 15:04")
		if slices.Contains(j.cfg.DailyTimes, hhmm) && j.lastDailyStamp != stamp {
			j.lastDailyStamp = stamp
			return j.cfg.DryRun, true
		}
		return false, false
	}
	if j.cfg.Interval <= 0 {
		return false, false
	}
	if j.lastRunAt.IsZero() || nowLocal.UTC().Sub(j.lastRunAt) >= j.cfg.Interval.Std() {
		j.lastRunAt = nowLocal.UTC()
		return j.cfg.DryRun, true
	}
	return false, false
}

func (j *managedJob) recordRun(startedAt time.Time, run JobRun) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.running = false
	j.lastRunAt = startedAt
	j.lastDurationMs = run.DurationMs
	j.lastStatus = run.Status
	j.lastSummary = run.Summary
	j.lastError = run.Error
	j.runsTotal++
	if run.Status == statusError {
		j.runsFailed++
	}
	if run.Items > 0 {
		j.itemsTotal += uint64(run.Items)
	}
	if len(j.history) >= maxRunHistory {
		copy(j.history, j.history[1:])
		j.history[len(j.history)-1] = run
	} else {
		j.history = append(j.history, run)
	}
}

func (j *managedJob) snapshot() JobStatus {
	j.mu.Lock()
	defer j.mu.Unlock()
	st := JobStatus{
		ID:             j.comp.ID(),
		Name:           j.comp.Name(),
		Description:    j.comp.Description(),
		Enabled:        j.cfg.Enabled,
		DryRun:         j.cfg.DryRun,
		Running:        j.running,
		DailyTimes:     append([]string(nil), j.cfg.DailyTimes...),
		WindowStart:    j.cfg.WindowStart,
		WindowEnd:      j.cfg.WindowEnd,
		Weekdays:       append([]string(nil), j.cfg.Weekdays...),
		LogLevel:       j.cfg.LogLevel,
		ScheduleDesc:   describeSchedule(j.cfg),
		LastDurationMs: j.lastDurationMs,
		LastStatus:     j.lastStatus,
		LastSummary:    j.lastSummary,
		LastError:      j.lastError,
		RunsTotal:      j.runsTotal,
		RunsFailed:     j.runsFailed,
		ItemsTotal:     j.itemsTotal,
	}
	if j.cfg.Interval > 0 {
		st.Interval = j.cfg.Interval.Std().String()
	}
	if !j.lastRunAt.IsZero() {
		st.LastRunUTC = j.lastRunAt.UTC().Format(time.RFC3339)
	}
	return st
}

func (j *managedJob) listHistory(limit int) []JobRun {
	j.mu.Lock()
	defer j.mu.Unlock()
	n := len(j.history)
	if limit > 0 && limit < n {
		n = limit
	}
	out := make([]JobRun, 0, n)
	for i := len(j.history) - 1; i >= len(j.history)-n; i-- {
		out = append(out, j.history[i])
	}
	return out
}

func cloneComponentConfig(c ComponentConfig) ComponentConfig {
	cp := c
	if len(c.DailyTimes) > 0 {
		cp.DailyTimes = append([]string(nil), c.DailyTimes...)
	}
	if len(c.Weekdays) > 0 {
		cp.Weekdays = append([]string(nil), c.Weekdays...)
	}
	return cp
}

func describeSchedule(c ComponentConfig) string {
	var parts []string
	switch {
	case len(c.DailyTimes) > 0:
		parts = append(parts, "daily at "+strings.Join(c.DailyTimes, ", "))
	case c.Interval > 0:
		parts = append(parts, "every "+c.Interval.Std().String())
	default:
		parts = append(parts, "manual / event-only")
	}
	if c.WindowStart != "" || c.WindowEnd != "" {
		parts = append(parts, fmt.Sprintf("%s-%s", c.WindowStart, c.WindowEnd))
	}
	if len(c.Weekdays) > 0 {
		parts = append(parts, strings.Join(c.Weekdays, ","))
	}
	return strings.Join(parts, " | ")
}

type levelFilterHandler struct {
	inner slog.Handler
	min   slog.Level
}

func (h *levelFilterHandler) Enabled(ctx context.Context, lvl slog.Level) bool {
	return lvl >= h.min && h.inner.Enabled(ctx, lvl)
}

func (h *levelFilterHandler) Handle(ctx context.Context, r slog.Record) error {
	if err := h.inner.Handle(ctx, r); err != nil {
		return fmt.Errorf("log handle: %w", err)
	}
	return nil
}

func (h *levelFilterHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &levelFilterHandler{inner: h.inner.WithAttrs(attrs), min: h.min}
}

func (h *levelFilterHandler) WithGroup(name string) slog.Handler {
	return &levelFilterHandler{inner: h.inner.WithGroup(name), min: h.min}
}

func buildComponentLogger(base *slog.Logger, id, levelStr string) *slog.Logger {
	sub := base.With("component", "timeengine."+id)
	lvl, ok := parseSlogLevel(levelStr)
	if !ok {
		return sub
	}
	return slog.New(&levelFilterHandler{inner: sub.Handler(), min: lvl})
}

func parseSlogLevel(s string) (slog.Level, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn", "warning":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	default:
		return slog.LevelInfo, false
	}
}
