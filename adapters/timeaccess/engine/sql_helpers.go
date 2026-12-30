package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const defaultSQLTimeout = 20 * time.Second

// SQLProvider supplies the shared SQL Server connection pool and query tracer
// without coupling the engine subpackage back to the parent timeaccess package.
type SQLProvider interface {
	DB() *sql.DB
	TraceSQL(op, query string, started time.Time, rows int64, err error)
}

// BadgeTarget identifies a single employee whose badge record should be pushed.
type BadgeTarget struct {
	CompanyID  int
	EmployeeNo int
}

// SyncActions allows the SyncTrigger component to invoke native TermProto
// provisioning without importing the parent bridge package.
type SyncActions interface {
	SyncAll(ctx context.Context) error
	SyncBadges(ctx context.Context, targets []BadgeTarget) error
}

func sqlCtx(ctx context.Context, sp SQLProvider) (context.Context, context.CancelFunc, *sql.DB, error) {
	if sp == nil || sp.DB() == nil {
		return nil, func() {}, nil, errors.New("engine: SQL store is not initialized")
	}
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}, sp.DB(), nil
	}
	qCtx, cancel := context.WithTimeout(ctx, defaultSQLTimeout)
	return qCtx, cancel, sp.DB(), nil
}

func execTraced(ctx context.Context, sp SQLProvider, op, query string, args ...any) error {
	_, err := execTracedCount(ctx, sp, op, query, args...)
	return err
}

func execTracedCount(ctx context.Context, sp SQLProvider, op, query string, args ...any) (int64, error) {
	qCtx, cancel, db, err := sqlCtx(ctx, sp)
	if err != nil {
		return 0, err
	}
	defer cancel()

	started := time.Now()
	res, err := db.ExecContext(qCtx, query, args...)
	var n int64
	if err == nil && res != nil {
		n, _ = res.RowsAffected()
	}
	sp.TraceSQL(op, query, started, n, err)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", op, err)
	}
	return n, nil
}
