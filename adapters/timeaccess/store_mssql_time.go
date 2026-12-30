package timeaccess

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	buzeitenTypeWork         = "A"
	buzeitenTypeBusinessTrip = "D"
	buzeitenSourceTerminal   = "A"
	buzeitenZeroHHMM         = "00:00"
	buzeitenTimeLayout       = "15:04"
	hhmmPartCount            = 2
	minutesPerHour           = 60
	maxBuzeitenInsertRetries = 8
)

// timeBookingText returns the legacy-compatible BDTEXT value for time bookings:
// B3/B4 (business trip) carry their 2-char code, while B0/B1/B2 and others use "".
func timeBookingText(code string) string {
	switch code {
	case "B3", "B4":
		return code
	default:
		return ""
	}
}

// calcElapsedHHMM returns the "HH:MM" elapsed duration between fromHHMM and toHHMM,
// or "" if either value is empty/malformed or toHHMM precedes fromHHMM.
func calcElapsedHHMM(fromHHMM, toHHMM string) string {
	fMin, ok1 := parseHHMMMinutes(fromHHMM)
	tMin, ok2 := parseHHMMMinutes(toHHMM)
	if !ok1 || !ok2 || tMin < fMin {
		return ""
	}
	diff := tMin - fMin
	return fmt.Sprintf("%02d:%02d", diff/minutesPerHour, diff%minutesPerHour)
}

func parseHHMMMinutes(s string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != hhmmPartCount {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*minutesPerHour + m, true
}

func (s *MSSQLStore) recordTimeBookingInBuzeiten(ctx context.Context, finr, penr int, b ParsedBooking) error {
	if penr <= 0 {
		return nil
	}
	day := time.Date(b.Timestamp.Year(), b.Timestamp.Month(), b.Timestamp.Day(), 0, 0, 0, 0, b.Timestamp.Location())
	hhmm := b.Timestamp.Format(buzeitenTimeLayout)

	openLnr, openAK, hasOpen, err := s.findOpenBuzeitenRow(ctx, finr, penr, day)
	if err != nil {
		return err
	}
	if err := s.applyBuzeitenTransition(ctx, finr, penr, day, hhmm, b.Code, b.TerminalIdx, openLnr, openAK, hasOpen); err != nil {
		return err
	}
	if ptr := s.onTimeBooking.Load(); ptr != nil && *ptr != nil {
		(*ptr)(ctx, finr, penr, day)
	}
	return s.queueTarifbearbeitung(ctx, finr, penr, day)
}

func (s *MSSQLStore) applyBuzeitenTransition(
	ctx context.Context,
	finr, penr int,
	day time.Time,
	hhmm, code string,
	termIdx, openLnr int,
	openAK string,
	hasOpen bool,
) error {
	closeOpen := func() error {
		if !hasOpen {
			return nil
		}
		return s.closeBuzeitenRow(ctx, finr, penr, day, openLnr, openAK, hhmm)
	}
	switch code {
	case "B2", "B5":
		if hasOpen {
			return closeOpen()
		}
		return s.insertBuzeitenRow(ctx, finr, penr, day, "", hhmm, buzeitenTypeWork, termIdx)
	case "B0":
		if hasOpen {
			return closeOpen()
		}
		return s.insertBuzeitenRow(ctx, finr, penr, day, hhmm, "", buzeitenTypeWork, termIdx)
	case "B3", "B4":
		if err := closeOpen(); err != nil {
			return err
		}
		bzbs := buzeitenTypeWork
		if code == "B4" {
			bzbs = buzeitenTypeBusinessTrip
		}
		return s.insertBuzeitenRow(ctx, finr, penr, day, hhmm, "", bzbs, termIdx)
	default:
		// B1 (clock-in), B6 (break end), BA/BB: open a new work interval.
		return s.insertBuzeitenRow(ctx, finr, penr, day, hhmm, "", buzeitenTypeWork, termIdx)
	}
}

func (s *MSSQLStore) findOpenBuzeitenRow(ctx context.Context, finr, penr int, day time.Time) (int, string, bool, error) {
	started := time.Now()
	const q = `SELECT TOP 1 BZLNR, COALESCE(BZAK, COALESCE(BZUK, ''))
		FROM dbo.BUZEITEN
		WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag
		  AND COALESCE(BZLKZ, 0) = 0
		  AND COALESCE(BZUG, '') = '' AND COALESCE(BZAG, '') = ''
		ORDER BY BZLNR DESC`
	var lnr int
	var ak string
	err := s.db.QueryRowContext(ctx, q,
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
	).Scan(&lnr, &ak)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			s.traceSQL("Buzeiten.FindOpen", q, started, 0, nil)
			return 0, "", false, nil
		}
		s.traceSQL("Buzeiten.FindOpen", q, started, 0, err)
		return 0, "", false, fmt.Errorf("query open BUZEITEN row: %w", err)
	}
	s.traceSQL("Buzeiten.FindOpen", q, started, 1, nil)
	return lnr, strings.TrimSpace(ak), true, nil
}

func (s *MSSQLStore) closeBuzeitenRow(ctx context.Context, finr, penr int, day time.Time, lnr int, openAK, outHHMM string) error {
	ist := calcElapsedHHMM(openAK, outHHMM)
	started := time.Now()
	const q = `UPDATE dbo.BUZEITEN
		SET BZUG = @out, BZAG = @out, BZIST = @ist
		WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag AND BZLNR = @lnr`
	_, err := s.db.ExecContext(ctx, q,
		sql.Named("out", outHHMM),
		sql.Named("ist", ist),
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
		sql.Named("lnr", lnr),
	)
	s.traceSQL("Buzeiten.Close", q, started, 1, err)
	if err != nil {
		return fmt.Errorf("close BUZEITEN row %d: %w", lnr, err)
	}
	return nil
}

func (s *MSSQLStore) insertBuzeitenRow(ctx context.Context, finr, penr int, day time.Time, inHHMM, outHHMM, bzbs string, termIdx int) error {
	const nextQ = `SELECT COALESCE(MAX(BZLNR), 0) + 1 FROM dbo.BUZEITEN WHERE BZFINR = @finr AND BZPENR = @penr AND BZTAG = @tag`
	const insQ = `INSERT INTO dbo.BUZEITEN
		(BZFINR, BZPENR, BZTAG, BZLNR, BZUK, BZUG, BZAK, BZAG, BZIST, BZBS, BZLKZ, BZTP2, BZPAUSE, BZNV, BZM, BZFT, BZBEM, BZAEND, BZDGE, BZAGP, BZGAZ, BZPRO, BZTERMINAL)
		VALUES
		(@finr, @penr, @tag, @lnr, @uk, @ug, @ak, @ag, '', @bs, 0, 0, @zero, @zero, @src, 0, '', '', 0, 0, 0, 0, @term)`

	var lastErr error
	for range maxBuzeitenInsertRetries {
		started := time.Now()
		var nextLnr int
		err := s.db.QueryRowContext(ctx, nextQ,
			sql.Named("finr", finr),
			sql.Named("penr", penr),
			sql.Named("tag", day),
		).Scan(&nextLnr)
		s.traceSQL("Buzeiten.NextLnr", nextQ, started, 1, err)
		if err != nil {
			return fmt.Errorf("next BUZEITEN BZLNR: %w", err)
		}

		insStarted := time.Now()
		_, err = s.db.ExecContext(ctx, insQ,
			sql.Named("finr", finr),
			sql.Named("penr", penr),
			sql.Named("tag", day),
			sql.Named("lnr", nextLnr),
			sql.Named("uk", inHHMM),
			sql.Named("ug", outHHMM),
			sql.Named("ak", inHHMM),
			sql.Named("ag", outHHMM),
			sql.Named("bs", bzbs),
			sql.Named("zero", buzeitenZeroHHMM),
			sql.Named("src", buzeitenSourceTerminal),
			sql.Named("term", termIdx),
		)
		s.traceSQL("Buzeiten.Insert", insQ, insStarted, 1, err)
		if err == nil {
			return nil
		}
		lastErr = err
		if !isSQLDuplicateKeyError(err) {
			return fmt.Errorf("insert BUZEITEN: %w", err)
		}
	}
	return fmt.Errorf("insert BUZEITEN after %d retries: %w", maxBuzeitenInsertRetries, lastErr)
}

func (s *MSSQLStore) queueTarifbearbeitung(ctx context.Context, finr, penr int, day time.Time) error {
	started := time.Now()
	const q = `UPDATE dbo.TARIFBEARBEITUNGEN SET TBZEIT = GETDATE()
		WHERE TBFINR = @finr AND TBPENR = @penr AND TBTAG = @tag AND TBKZ = 0;
		IF @@ROWCOUNT = 0
			INSERT INTO dbo.TARIFBEARBEITUNGEN (TBFINR, TBPENR, TBTAG, TBKZ, TBZEIT)
			VALUES (@finr, @penr, @tag, 0, GETDATE());`
	_, err := s.db.ExecContext(ctx, q,
		sql.Named("finr", finr),
		sql.Named("penr", penr),
		sql.Named("tag", day),
	)
	s.traceSQL("Tarifbearbeitung.Queue", q, started, 1, err)
	if err != nil {
		return fmt.Errorf("queue TARIFBEARBEITUNGEN: %w", err)
	}
	return nil
}
