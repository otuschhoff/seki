package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	defaultSQLTimeout   = 20 * time.Second
	mssqlErrPKViolation = 2627
	mssqlErrDupKeyIndex = 2601
	maxSeqInsertRetries = 16

	// TermProto access ErrorByte -> dbo.ZUTRITTSDATEN.ZDB codes.
	zdbGranted = -1
	zdbErr1    = 1
	zdbErr3    = 3
	zdbErr4    = 4
	zdbErr9    = 9
	zdbErr10   = 10
)

// AccessZDBValue maps a TermProto access booking code ("A0"/"a0") and error
// byte or extension prefix ("0;", "2;", "4;", "5;", "8;", ":;", ">;") to the
// legacy dbo.ZUTRITTSDATEN.ZDB integer flag.
func AccessZDBValue(code, errByteOrExt string) int {
	if code == "a0" {
		return 0
	}
	prefix := strings.TrimSpace(errByteOrExt)
	if len(prefix) > 0 {
		prefix = prefix[:1]
	}
	switch prefix {
	case "", "0":
		return zdbGranted
	case "2":
		return zdbErr3
	case "4", "5":
		return zdbErr4
	case "8":
		return zdbErr1
	case ":":
		return zdbErr9
	case ">":
		return zdbErr10
	default:
		return 0
	}
}

func isDuplicateKeyErr(err error) bool {
	if err == nil {
		return false
	}
	var sqlNumErr interface{ SQLErrorNumber() int32 }
	if errors.As(err, &sqlNumErr) {
		n := sqlNumErr.SQLErrorNumber()
		return n == mssqlErrPKViolation || n == mssqlErrDupKeyIndex
	}
	msg := err.Error()
	return strings.Contains(msg, "PRIMARY KEY") || strings.Contains(msg, "duplicate key")
}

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

// retrySeqInsert repeatedly queries nextSeq (typically MAX(lnr)+1) and invokes
// insert(seq) up to maxSeqInsertRetries times when SQL Server returns a
// primary-key / unique-index collision (2627/2601) from concurrent writers.
func retrySeqInsert(ctx context.Context, op string, nextSeq func() (int, error), insert func(seq int) error) error {
	var lastErr error
	for range maxSeqInsertRetries {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("%s canceled: %w", op, ctxErr)
		}
		seq, err := nextSeq()
		if err != nil {
			return err
		}
		err = insert(seq)
		if err == nil {
			return nil
		}
		lastErr = err
		if !isDuplicateKeyErr(err) {
			return err
		}
	}
	return fmt.Errorf("%s after %d sequence collision retries: %w", op, maxSeqInsertRetries, lastErr)
}
