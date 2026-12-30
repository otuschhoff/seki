package timeaccess

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"
)

// Standard TimeAccess booking validation error codes written to dbo.STEMPELFEHLER.SFFENR.
const (
	BookingErrOutsideEmployment = 10000
	BookingErrUnknownBadge      = 10010
	BookingErrUnknownCode       = 10015
	BookingErrMissingTripStart  = 10025
	BookingErrDuplicateSwipe    = 10026
	BookingErrUnknownReason     = 10027
	BookingErrTerminalNoTime    = 10030
	BookingErrInactiveEmployee  = 10050
	BookingErrTerminalMismatch  = 10060
	BookingErrUnknownTerminal   = 10070

	reasonCodeCacheTTL = 5 * time.Minute
	maxErrorSeqRetries = 16
	duplicateWindowMin = 1
)

// ReasonCode describes a dbo.FEHLGRUENDE mapping from a 2-char terminal reason
// code (e.g. B3, B4, B5, B6, BA, BB) to its booking key (BZBS) and optional
// follow-up booking key (FGBSF).
type ReasonCode struct {
	Code       string
	BookingKey string
	FollowUp   string
	StartEnd   bool
	Rounding   bool
}

// LoadReasonCodes loads dbo.FEHLGRUENDE into a map keyed by FGNR (cached for 5m).
func (s *MSSQLStore) LoadReasonCodes(ctx context.Context) (map[string]ReasonCode, error) {
	now := time.Now()
	s.reasonMu.RLock()
	if len(s.reasonCache) > 0 && now.Before(s.reasonExp) {
		out := make(map[string]ReasonCode, len(s.reasonCache))
		maps.Copy(out, s.reasonCache)
		s.reasonMu.RUnlock()
		return out, nil
	}
	s.reasonMu.RUnlock()

	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT LTRIM(RTRIM(FGNR)), COALESCE(LTRIM(RTRIM(FGBS)), ''),
		COALESCE(LTRIM(RTRIM(FGBSF)), ''), COALESCE(FGAE, 0), COALESCE(FGRUNDUNG, 0)
		FROM dbo.FEHLGRUENDE`
	rows, err := s.db.QueryContext(qCtx, q)
	if err != nil {
		s.traceSQL("LoadReasonCodes", q, started, 0, err)
		return nil, fmt.Errorf("query FEHLGRUENDE: %w", err)
	}
	defer func() { _ = rows.Close() }()

	res := make(map[string]ReasonCode)
	for rows.Next() {
		var rc ReasonCode
		var ae int
		var rnd bool
		if err := rows.Scan(&rc.Code, &rc.BookingKey, &rc.FollowUp, &ae, &rnd); err != nil {
			return nil, fmt.Errorf("scan FEHLGRUENDE: %w", err)
		}
		rc.StartEnd = ae != 0
		rc.Rounding = rnd
		if rc.Code != "" {
			res[rc.Code] = rc
		}
	}
	rerr := rows.Err()
	s.traceSQL("LoadReasonCodes", q, started, int64(len(res)), rerr)
	if rerr != nil {
		return nil, fmt.Errorf("iterate FEHLGRUENDE: %w", rerr)
	}

	s.reasonMu.Lock()
	s.reasonCache = res
	s.reasonExp = now.Add(reasonCodeCacheTTL)
	s.reasonMu.Unlock()

	out := make(map[string]ReasonCode, len(res))
	maps.Copy(out, res)
	return out, nil
}

// UpdateAccessPresence maintains dbo.ZKTAUE_ANWESEND when an access-granted
// swipe occurs on a reader marked as entry ('E') or exit ('A') in TEZAULESER.
func (s *MSSQLStore) UpdateAccessPresence(ctx context.Context, finr, penr, terminalIdx int, ts time.Time) error {
	if penr <= 0 {
		return nil
	}
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return err
	}
	defer cancel()

	started := time.Now()
	const roleQ = `SELECT COALESCE(LTRIM(RTRIM(TEZAULESER)), '') FROM dbo.TERMINALS WHERE TEINDEX = @idx`
	var role string
	err = s.db.QueryRowContext(qCtx, roleQ, sql.Named("idx", terminalIdx)).Scan(&role)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.traceSQL("Presence.ReaderRole", roleQ, started, 0, nil)
			return nil
		}
		s.traceSQL("Presence.ReaderRole", roleQ, started, 0, err)
		return fmt.Errorf("query TERMINALS.TEZAULESER: %w", err)
	}
	s.traceSQL("Presence.ReaderRole", roleQ, started, 1, nil)

	switch strings.ToUpper(role) {
	case "A":
		delStart := time.Now()
		const delQ = `DELETE FROM dbo.ZKTAUE_ANWESEND WHERE ZSFINR = @finr AND ZSPENR = @penr`
		_, err := s.db.ExecContext(qCtx, delQ, sql.Named("finr", finr), sql.Named("penr", penr))
		s.traceSQL("Presence.Exit", delQ, delStart, 1, err)
		if err != nil {
			return fmt.Errorf("delete ZKTAUE_ANWESEND: %w", err)
		}
	case "E":
		upStart := time.Now()
		const upQ = `UPDATE dbo.ZKTAUE_ANWESEND SET ZSLAE = @ts, ZSTE = @te WHERE ZSFINR = @finr AND ZSPENR = @penr;
			IF @@ROWCOUNT = 0
				INSERT INTO dbo.ZKTAUE_ANWESEND (ZSFINR, ZSPENR, ZSLAE, ZSTE) VALUES (@finr, @penr, @ts, @te);`
		_, err := s.db.ExecContext(qCtx, upQ,
			sql.Named("finr", finr),
			sql.Named("penr", penr),
			sql.Named("ts", ts),
			sql.Named("te", terminalIdx),
		)
		s.traceSQL("Presence.Entry", upQ, upStart, 1, err)
		if err != nil {
			return fmt.Errorf("upsert ZKTAUE_ANWESEND: %w", err)
		}
	}
	return nil
}

// InsertBookingError records a rejected or invalid booking into dbo.STEMPELFEHLER
// using the standard TimeAccess error codes (10000..10070).
func (s *MSSQLStore) InsertBookingError(ctx context.Context, companyKey string, badgeNum int64, seqNo int, ts time.Time, terminalIdx int, code, ext string, errCode int, dst bool) error {
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return err
	}
	defer cancel()

	const insQ = `INSERT INTO dbo.STEMPELFEHLER
		(SFOK, SFFK, SFAUS, SFFO, SFZEIT, SFLNR, SFTI, SFKZ, SFKST, SFFENR, SFSZ)
		VALUES (0, @fk, @aus, @fo, @zeit, @lnr, @ti, @kz, @kst, @fenr, @sz)`
	var lastErr error
	for lnr := 1; lnr <= maxErrorSeqRetries; lnr++ {
		started := time.Now()
		_, err := s.db.ExecContext(qCtx, insQ,
			sql.Named("fk", strings.TrimSpace(companyKey)),
			sql.Named("aus", badgeNum),
			sql.Named("fo", seqNo),
			sql.Named("zeit", ts),
			sql.Named("lnr", lnr),
			sql.Named("ti", terminalIdx),
			sql.Named("kz", strings.TrimSpace(code)),
			sql.Named("kst", strings.TrimSpace(ext)),
			sql.Named("fenr", errCode),
			sql.Named("sz", dst),
		)
		s.traceSQL("InsertBookingError", insQ, started, 1, err)
		if err == nil {
			return nil
		}
		lastErr = err
		if !isSQLDuplicateKeyError(err) {
			return fmt.Errorf("insert STEMPELFEHLER: %w", err)
		}
	}
	return fmt.Errorf("insert STEMPELFEHLER after %d retries: %w", maxErrorSeqRetries, lastErr)
}

// IsDuplicateTimeBooking checks whether an identical-minute non-deleted
// BUZEITEN punch already exists for (finr, penr, day, hhmm), matching
// Terminal.keineDoppelte = True.
func (s *MSSQLStore) IsDuplicateTimeBooking(ctx context.Context, finr, penr int, day time.Time, hhmm string) (bool, error) {
	qCtx, cancel, err := s.queryCtx(ctx)
	if err != nil {
		return false, err
	}
	defer cancel()

	started := time.Now()
	const q = `SELECT COUNT(*) FROM dbo.BUZEITEN
		WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag
		  AND COALESCE(BZLKZ, 0) = 0
		  AND (COALESCE(BZUK, '') = @hhmm OR COALESCE(BZUG, '') = @hhmm)`
	var cnt int
	err = s.db.QueryRowContext(qCtx, q,
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
		sql.Named("hhmm", strings.TrimSpace(hhmm)),
	).Scan(&cnt)
	s.traceSQL("Buzeiten.CheckDuplicate", q, started, int64(cnt), err)
	if err != nil {
		return false, fmt.Errorf("check duplicate BUZEITEN punch: %w", err)
	}
	return cnt >= duplicateWindowMin, nil
}
