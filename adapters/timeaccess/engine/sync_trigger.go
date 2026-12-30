package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"
)

const (
	flagRegenerate = 5555
	flagSendStaged = 5556
)

// SyncTriggerComponent watches dbo.FLAGS (5555/5556) and drains
// dbo.AUSWEISWARTESCHLANGE to trigger native TermProto terminal syncs directly.
type SyncTriggerComponent struct {
	sql    SQLProvider
	syncer SyncActions
	cfg    SyncTriggerConfig

	mu             sync.Mutex
	lastQueueCheck time.Time
}

// NewSyncTriggerComponent constructs a SyncTriggerComponent.
func NewSyncTriggerComponent(sqlStore SQLProvider, syncer SyncActions, cfg SyncTriggerConfig) *SyncTriggerComponent {
	return &SyncTriggerComponent{sql: sqlStore, syncer: syncer, cfg: cfg}
}

// ID returns the unique component identifier.
func (c *SyncTriggerComponent) ID() string { return ComponentSyncTrigger }

// Name returns the human-readable component name.
func (c *SyncTriggerComponent) Name() string { return "Portal Sync Trigger (FLAGS & Badge Queue)" }

// Description explains what SyncTriggerComponent maintains.
func (c *SyncTriggerComponent) Description() string {
	return "Polls dbo.FLAGS (5555/5556) and dbo.AUSWEISWARTESCHLANGE to drive native TermProto provisioning"
}

// Run checks FLAGS 5555/5556 and (on BadgeQueueInterval) drains AUSWEISWARTESCHLANGE.
func (c *SyncTriggerComponent) Run(ctx context.Context, dryRun bool, logger *slog.Logger) (RunResult, error) {
	if c.syncer == nil && !dryRun {
		return RunResult{}, errors.New("sync_trigger: terminal sync handler is not attached")
	}

	triggered, actions, err := c.processSyncFlags(ctx, dryRun, logger)
	if err != nil {
		return RunResult{Items: triggered}, err
	}
	qCount, qAction, err := c.processBadgeQueue(ctx, dryRun, logger)
	if err != nil {
		return RunResult{Items: triggered}, err
	}
	triggered += qCount
	if qAction != "" {
		actions = append(actions, qAction)
	}
	if len(actions) == 0 {
		return RunResult{Items: 0, Summary: "no sync flags or queued badges"}, nil
	}
	return RunResult{Items: triggered, Summary: strings.Join(actions, "; ")}, nil
}

func (c *SyncTriggerComponent) processSyncFlags(ctx context.Context, dryRun bool, logger *slog.Logger) (int, []string, error) {
	triggered := 0
	var actions []string
	for _, flagNr := range []int{flagRegenerate, flagSendStaged} {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return triggered, actions, fmt.Errorf("sync_trigger canceled: %w", ctxErr)
		}
		active, err := c.checkFlag(ctx, flagNr)
		if err != nil {
			return triggered, actions, err
		}
		if !active {
			continue
		}
		triggered++
		if dryRun {
			actions = append(actions, fmt.Sprintf("dry-run FLAG %d", flagNr))
			logger.InfoContext(ctx, "sync_trigger dry-run saw active flag", "flag", flagNr)
			continue
		}
		if err := c.resetFlag(ctx, flagNr); err != nil {
			return triggered, actions, err
		}
		if err := c.syncer.SyncAll(ctx); err != nil {
			return triggered, actions, fmt.Errorf("sync_trigger flag %d SyncAll: %w", flagNr, err)
		}
		actions = append(actions, fmt.Sprintf("FLAG %d -> SyncAll", flagNr))
	}
	return triggered, actions, nil
}

func (c *SyncTriggerComponent) processBadgeQueue(ctx context.Context, dryRun bool, logger *slog.Logger) (int, string, error) {
	if !c.shouldCheckBadgeQueue() {
		return 0, "", nil
	}
	targets, err := c.loadBadgeQueue(ctx)
	if err != nil || len(targets) == 0 {
		return 0, "", err
	}
	if dryRun {
		logger.InfoContext(ctx, "sync_trigger dry-run saw queued badges", "count", len(targets))
		return len(targets), fmt.Sprintf("dry-run %d queued badge(s)", len(targets)), nil
	}
	if err := c.syncer.SyncBadges(ctx, targets); err != nil {
		return 0, "", fmt.Errorf("sync_trigger SyncBadges: %w", err)
	}
	if err := c.clearBadgeQueue(ctx, targets); err != nil {
		return len(targets), "", err
	}
	return len(targets), fmt.Sprintf("%d queued badge(s) synced", len(targets)), nil
}

func (c *SyncTriggerComponent) shouldCheckBadgeQueue() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	iv := c.cfg.BadgeQueueInterval.Std()
	if iv <= 0 || c.lastQueueCheck.IsZero() || now.Sub(c.lastQueueCheck) >= iv {
		c.lastQueueCheck = now
		return true
	}
	return false
}

func (c *SyncTriggerComponent) checkFlag(ctx context.Context, flagNr int) (bool, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return false, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT COALESCE(LTRIM(RTRIM(FLW)), '') FROM dbo.FLAGS WHERE FLNR = @nr`
	var val string
	err = db.QueryRowContext(qCtx, q, sql.Named("nr", flagNr)).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		c.sql.TraceSQL("SyncTrigger.CheckFlag", q, started, 0, nil)
		return false, nil
	}
	c.sql.TraceSQL("SyncTrigger.CheckFlag", q, started, 1, err)
	if err != nil {
		return false, fmt.Errorf("query FLAGS %d: %w", flagNr, err)
	}
	return strings.EqualFold(val, "TRUE") || val == "1", nil
}

func (c *SyncTriggerComponent) resetFlag(ctx context.Context, flagNr int) error {
	const q = `UPDATE dbo.FLAGS SET FLW = 'FALSE' WHERE FLNR = @nr`
	return execTraced(ctx, c.sql, "SyncTrigger.ResetFlag", q, sql.Named("nr", flagNr))
}

func (c *SyncTriggerComponent) loadBadgeQueue(ctx context.Context) ([]BadgeTarget, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, c.sql)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT AWFINR, AWPENR FROM dbo.AUSWEISWARTESCHLANGE ORDER BY AWFINR, AWPENR`
	rows, err := db.QueryContext(qCtx, q)
	if err != nil {
		c.sql.TraceSQL("SyncTrigger.LoadBadgeQueue", q, started, 0, err)
		return nil, fmt.Errorf("query AUSWEISWARTESCHLANGE: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []BadgeTarget
	for rows.Next() {
		var finr int
		var penr float64
		if err := rows.Scan(&finr, &penr); err != nil {
			return nil, fmt.Errorf("scan AUSWEISWARTESCHLANGE: %w", err)
		}
		out = append(out, BadgeTarget{CompanyID: finr, EmployeeNo: int(math.Round(penr))})
	}
	rerr := rows.Err()
	c.sql.TraceSQL("SyncTrigger.LoadBadgeQueue", q, started, int64(len(out)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate AUSWEISWARTESCHLANGE: %w", rerr)
	}
	return out, nil
}

func (c *SyncTriggerComponent) clearBadgeQueue(ctx context.Context, targets []BadgeTarget) error {
	const q = `DELETE FROM dbo.AUSWEISWARTESCHLANGE WHERE AWFINR = @finr AND AWPENR = @penr`
	for _, t := range targets {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("clear badge queue canceled: %w", ctxErr)
		}
		if err := execTraced(ctx, c.sql, "SyncTrigger.DeleteBadgeQueue", q,
			sql.Named("finr", t.CompanyID), sql.Named("penr", t.EmployeeNo),
		); err != nil {
			return err
		}
	}
	return nil
}
