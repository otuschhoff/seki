package timeaccess

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type stubSQLResult struct {
	rowsAffected int64
}

func (r stubSQLResult) LastInsertId() (int64, error) { return 0, nil }
func (r stubSQLResult) RowsAffected() (int64, error) { return r.rowsAffected, nil }

type stubSQLRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *stubSQLRows) Columns() []string { return r.cols }
func (r *stubSQLRows) Close() error      { return nil }
func (r *stubSQLRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

type stubSQLHandler struct {
	mu      sync.Mutex
	queries []string
	execs   []stubSQLExecCall
	onQuery func(query string, args []driver.NamedValue) (driver.Rows, error)
	onExec  func(query string, args []driver.NamedValue) (driver.Result, error)
	pingErr error
}

type stubSQLExecCall struct {
	query string
	args  map[string]any
}

type stubSQLConnector struct{ h *stubSQLHandler }

func (c stubSQLConnector) Connect(context.Context) (driver.Conn, error) {
	return stubSQLConn{h: c.h}, nil
}
func (c stubSQLConnector) Driver() driver.Driver { return nil }

type stubSQLConn struct{ h *stubSQLHandler }

func (c stubSQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c stubSQLConn) Close() error                        { return nil }
func (c stubSQLConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c stubSQLConn) Ping(context.Context) error          { return c.h.pingErr }

func (c stubSQLConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.h.mu.Lock()
	c.h.queries = append(c.h.queries, query)
	fn := c.h.onQuery
	c.h.mu.Unlock()
	if fn == nil {
		return &stubSQLRows{}, nil
	}
	return fn(query, args)
}

func (c stubSQLConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	argMap := make(map[string]any, len(args))
	for _, a := range args {
		argMap[a.Name] = a.Value
	}
	c.h.mu.Lock()
	c.h.execs = append(c.h.execs, stubSQLExecCall{query: query, args: argMap})
	fn := c.h.onExec
	c.h.mu.Unlock()
	if fn == nil {
		return stubSQLResult{rowsAffected: 1}, nil
	}
	return fn(query, args)
}

func newMockMSSQLStore(t *testing.T, h *stubSQLHandler) *MSSQLStore {
	t.Helper()
	db := sql.OpenDB(stubSQLConnector{h: h})
	t.Cleanup(func() { _ = db.Close() })
	return &MSSQLStore{
		db:         db,
		badgeCache: make(map[string]badgeCacheEntry),
	}
}

func TestMSSQLStoreVerifySchemaConformity(t *testing.T) {
	t.Parallel()
	h := &stubSQLHandler{
		onQuery: func(_ string, _ []driver.NamedValue) (driver.Rows, error) {
			var rows [][]driver.Value
			for _, spec := range requiredTimeAccessTableSpecs() {
				for _, perm := range spec.perms {
					exists := int64(1)
					hasPerm := int64(1)
					if spec.table == "dbo.EREIGNIS" {
						exists = 0
						hasPerm = 0
					}
					if spec.table == "dbo.FLAGS" && perm == sqlPermUpdate {
						hasPerm = 0
					}
					rows = append(rows, []driver.Value{spec.table, perm, exists, hasPerm})
				}
			}
			return &stubSQLRows{cols: []string{"tbl", "perm", "tbl_exists", "has_perm"}, data: rows}, nil
		},
	}
	store := newMockMSSQLStore(t, h)
	checks, err := store.VerifySchema(t.Context())
	if err != nil {
		t.Fatalf("VerifySchema: %v", err)
	}
	if len(checks) != len(requiredTimeAccessTableSpecs()) {
		t.Fatalf("got %d table checks, want %d", len(checks), len(requiredTimeAccessTableSpecs()))
	}
	byTable := make(map[string]TableCheck, len(checks))
	for _, c := range checks {
		byTable[c.Table] = c
	}
	if !byTable["dbo.PERSONAL"].OK || !byTable["dbo.PERSONAL"].Exists {
		t.Fatalf("expected dbo.PERSONAL OK, got %+v", byTable["dbo.PERSONAL"])
	}
	if byTable["dbo.EREIGNIS"].Exists || byTable["dbo.EREIGNIS"].OK {
		t.Fatalf("expected dbo.EREIGNIS missing, got %+v", byTable["dbo.EREIGNIS"])
	}
	if byTable["dbo.FLAGS"].OK || len(byTable["dbo.FLAGS"].Missing) != 1 || byTable["dbo.FLAGS"].Missing[0] != sqlPermUpdate {
		t.Fatalf("expected dbo.FLAGS missing UPDATE, got %+v", byTable["dbo.FLAGS"])
	}
}

func TestMSSQLStoreInsertBookingErrorPropagationAndCache(t *testing.T) {
	t.Parallel()
	lookupCalls := 0
	var lookupErr error
	h := &stubSQLHandler{
		onQuery: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FROM dbo.PERSONAL"):
				lookupCalls++
				if lookupErr != nil {
					return nil, lookupErr
				}
				return &stubSQLRows{
					cols: []string{"PEFINR", "PENR"},
					data: [][]driver.Value{{int64(2), float64(1042)}},
				}, nil
			case strings.Contains(query, "COALESCE(MAX(BZLNR)"):
				return &stubSQLRows{
					cols: []string{"next_lnr"},
					data: [][]driver.Value{{int64(1)}},
				}, nil
			default:
				return &stubSQLRows{}, nil
			}
		},
	}
	store := newMockMSSQLStore(t, h)
	ts := time.Date(2026, 12, 22, 8, 30, 0, 0, time.UTC)

	// 1. Access granted booking -> ZUTRITTSDATEN (ZDB=-1, ZDLNR=1) + BUCHUNGSDATEI (BDTEXT="0;") and populates badge cache.
	if err := store.InsertBooking(t.Context(), ParsedBooking{
		Kind: BookingKindAccess, Code: "A0", ErrorByte: "0",
		CompanyID: "1", BadgeID: "00113", TerminalIdx: 257, Timestamp: ts,
	}); err != nil {
		t.Fatalf("InsertBooking granted: %v", err)
	}
	// 2. Access denied booking (non-'0' ErrorByte) for same badge -> hits cache (no 2nd SQL lookup), ZDB=0 & BDTEXT="9;".
	if err := store.InsertBooking(t.Context(), ParsedBooking{
		Kind: BookingKindAccess, Code: "A0", ErrorByte: "9",
		CompanyID: "1", BadgeID: "113", TerminalIdx: 257, Timestamp: ts,
	}); err != nil {
		t.Fatalf("InsertBooking denied: %v", err)
	}
	if lookupCalls != 1 {
		t.Fatalf("expected 1 SQL badge lookup (2nd served from cache), got %d", lookupCalls)
	}
	if h.execs[0].args["zdb"] != int64(-1) || h.execs[0].args["lnr"] != int64(1) || h.execs[0].args["penr"] != int64(1042) {
		t.Fatalf("unexpected granted ZUTRITTSDATEN args: %+v", h.execs[0].args)
	}
	if h.execs[1].args["kz"] != "A0" || h.execs[1].args["text"] != "0;" || h.execs[1].args["aus"] != int64(113) {
		t.Fatalf("unexpected granted BUCHUNGSDATEI args: %+v", h.execs[1].args)
	}
	if h.execs[2].args["zdb"] != int64(0) {
		t.Fatalf("expected ZDB=0 for ErrorByte='9', got %+v", h.execs[2].args)
	}
	if h.execs[3].args["kz"] != "A0" || h.execs[3].args["text"] != "9;" {
		t.Fatalf("expected BDTEXT='9;' for ErrorByte='9', got %+v", h.execs[3].args)
	}

	// 2a. ErrorByte='4' passes through as ZDB=4 and BDTEXT="4;" matching legacy bridge output.
	beforeErr4 := len(h.execs)
	if err := store.InsertBooking(t.Context(), ParsedBooking{
		Kind: BookingKindAccess, Code: "A0", ErrorByte: "4",
		CompanyID: "1", BadgeID: "00113", TerminalIdx: 269, Timestamp: ts,
	}); err != nil {
		t.Fatalf("InsertBooking ErrorByte=4: %v", err)
	}
	if h.execs[beforeErr4].args["zdb"] != int64(4) || h.execs[beforeErr4+1].args["text"] != "4;" {
		t.Fatalf("expected ZDB=4 and BDTEXT='4;', got zdb=%v text=%v", h.execs[beforeErr4].args["zdb"], h.execs[beforeErr4+1].args["text"])
	}

	// 2b. Primary-key collision on ZDLNR=1 automatically retries with ZDLNR=2 (no SELECT required).
	h.onExec = func(query string, args []driver.NamedValue) (driver.Result, error) {
		if strings.Contains(query, "INTO dbo.ZUTRITTSDATEN") {
			for _, a := range args {
				if a.Name == "lnr" && a.Value == int64(1) {
					return nil, errors.New("mssql: Violation of PRIMARY KEY constraint 'aaaaaZUTRITTSDATEN_PK'. Cannot insert duplicate key")
				}
			}
		}
		return driver.RowsAffected(1), nil
	}
	if err := store.InsertBooking(t.Context(), ParsedBooking{
		Kind: BookingKindAccess, Code: "A0", ErrorByte: "0",
		CompanyID: "1", BadgeID: "00113", TerminalIdx: 257, Timestamp: ts,
	}); err != nil {
		t.Fatalf("InsertBooking ZDLNR collision retry: %v", err)
	}
	// Second-to-last exec is the retried ZUTRITTSDATEN insert (last is the dual-written BUCHUNGSDATEI insert).
	if got := h.execs[len(h.execs)-2].args["lnr"]; got != int64(2) {
		t.Fatalf("expected retried ZDLNR=2, got %v", got)
	}
	h.onExec = nil

	// 3. Transient SQL lookup error for uncached badge MUST propagate (never silently fall back to PENR=0).
	lookupErr = errors.New("connection reset by peer")
	if err := store.InsertBooking(t.Context(), ParsedBooking{
		Kind: BookingKindTime, Code: "B1",
		CompanyID: "1", BadgeID: "99999", TerminalIdx: 1, Timestamp: ts, Raw: "@@0B1...",
	}); err == nil || !strings.Contains(err.Error(), "connection reset") {
		t.Fatalf("expected transient SQL error to propagate, got %v", err)
	}

	// 4. Status booking is a clean no-op.
	if err := store.InsertBooking(t.Context(), ParsedBooking{Kind: BookingKindStatus}); err != nil {
		t.Fatalf("status booking should be no-op, got %v", err)
	}

	// 5. Time booking preserves exact >53-bit int64 badge IDs without float64 rounding,
	//    writes empty BDTEXT, inserts BUZEITEN, and queues TARIFBEARBEITUNGEN.
	lookupErr = nil
	const largeBadge int64 = 9007199254740993 // 2^53 + 1 (float64 would round to 9007199254740992)
	beforeExecs := len(h.execs)
	if err := store.InsertBooking(t.Context(), ParsedBooking{
		Kind: BookingKindTime, Code: "B1",
		CompanyID: "1", BadgeID: "9007199254740993", TerminalIdx: 1, Timestamp: ts, Raw: "@@0B1...",
	}); err != nil {
		t.Fatalf("InsertBooking large 64-bit badge: %v", err)
	}
	buchExec := h.execs[beforeExecs]
	if got, ok := buchExec.args["aus"].(int64); !ok || got != largeBadge {
		t.Fatalf("BUCHUNGSDATEI BDAUS arg = %#v (%T), want exact int64(%d)", buchExec.args["aus"], buchExec.args["aus"], largeBadge)
	}
	if got := buchExec.args["text"]; got != "" {
		t.Fatalf("BUCHUNGSDATEI BDTEXT for time booking = %#v, want empty string", got)
	}
	if len(h.execs)-beforeExecs != 3 {
		t.Fatalf("expected 3 SQL execs for B1 (BUCHUNGSDATEI + BUZEITEN + TARIFBEARBEITUNGEN), got %d", len(h.execs)-beforeExecs)
	}
	for _, badBadge := range []string{"NaN", "Inf", "-1", "12.5", "1e5", "abc"} {
		if err := store.InsertBooking(t.Context(), ParsedBooking{
			Kind: BookingKindTime, Code: "B1",
			CompanyID: "1", BadgeID: badBadge, TerminalIdx: 1, Timestamp: ts, Raw: "@@0B1...",
		}); err == nil {
			t.Fatalf("expected invalid badge %q to fail closed", badBadge)
		}
	}
}

func TestMSSQLStoreBuzeitenPairingAndTarifQueue(t *testing.T) {
	t.Parallel()
	openRow := false
	openLnr := int64(0)
	openAK := ""
	nextLnr := int64(0)

	h := &stubSQLHandler{
		onQuery: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FROM dbo.PERSONAL"):
				return &stubSQLRows{
					cols: []string{"PEFINR", "PENR"},
					data: [][]driver.Value{{int64(2), float64(509)}},
				}, nil
			case strings.Contains(query, "COALESCE(BZAK"):
				if !openRow {
					return &stubSQLRows{cols: []string{"BZLNR", "BZAK"}}, nil
				}
				return &stubSQLRows{
					cols: []string{"BZLNR", "BZAK"},
					data: [][]driver.Value{{openLnr, openAK}},
				}, nil
			case strings.Contains(query, "COALESCE(MAX(BZLNR)"):
				nextLnr++
				return &stubSQLRows{
					cols: []string{"next_lnr"},
					data: [][]driver.Value{{nextLnr}},
				}, nil
			default:
				return &stubSQLRows{}, nil
			}
		},
		onExec: func(query string, args []driver.NamedValue) (driver.Result, error) {
			switch {
			case strings.Contains(query, "INSERT INTO dbo.BUZEITEN"):
				var ug, uk string
				var lnr int64
				for _, a := range args {
					switch a.Name {
					case "lnr":
						lnr, _ = a.Value.(int64)
					case "uk":
						uk, _ = a.Value.(string)
					case "ug":
						ug, _ = a.Value.(string)
					}
				}
				openRow = ug == ""
				if openRow {
					openLnr = lnr
					openAK = uk
				}
			case strings.Contains(query, "UPDATE dbo.BUZEITEN"):
				openRow = false
			}
			return driver.RowsAffected(1), nil
		},
	}
	store := newMockMSSQLStore(t, h)

	// 1. B1 clock-in at 07:38 -> opens BUZEITEN row 1 (BZUK="07:38", BZUG="", BZBS="A") + queues TARIFBEARBEITUNGEN.
	t1 := time.Date(2026, 12, 30, 7, 38, 0, 0, time.UTC)
	if err := store.InsertBooking(t.Context(), ParsedBooking{
		Kind: BookingKindTime, Code: "B1", CompanyID: "2", BadgeID: "00658", TerminalIdx: 769, Timestamp: t1,
	}); err != nil {
		t.Fatalf("B1 clock-in: %v", err)
	}
	if !openRow || openLnr != 1 || openAK != "07:38" {
		t.Fatalf("expected open BUZEITEN row 1 at 07:38, got open=%v lnr=%d ak=%q", openRow, openLnr, openAK)
	}

	// 2. B2 clock-out at 12:07 -> closes row 1 with BZUG="12:07", BZIST="04:29" + queues TARIFBEARBEITUNGEN.
	t2 := time.Date(2026, 12, 30, 12, 7, 0, 0, time.UTC)
	beforeB2 := len(h.execs)
	if err := store.InsertBooking(t.Context(), ParsedBooking{
		Kind: BookingKindTime, Code: "B2", CompanyID: "2", BadgeID: "00658", TerminalIdx: 769, Timestamp: t2,
	}); err != nil {
		t.Fatalf("B2 clock-out: %v", err)
	}
	closeExec := h.execs[beforeB2+1]
	if closeExec.args["out"] != "12:07" || closeExec.args["ist"] != "04:29" {
		t.Fatalf("unexpected BUZEITEN close args: %+v", closeExec.args)
	}

	// 3. B0 auto toggle opens row 2 at 12:40; B4 at 13:15 writes BDTEXT="B4", closes row 2, and opens BZBS="D".
	t3 := time.Date(2026, 12, 30, 12, 40, 0, 0, time.UTC)
	if err := store.InsertBooking(t.Context(), ParsedBooking{
		Kind: BookingKindTime, Code: "B0", CompanyID: "2", BadgeID: "00658", TerminalIdx: 769, Timestamp: t3,
	}); err != nil {
		t.Fatalf("B0 auto clock-in: %v", err)
	}
	t4 := time.Date(2026, 12, 30, 13, 15, 0, 0, time.UTC)
	beforeB4 := len(h.execs)
	if err := store.InsertBooking(t.Context(), ParsedBooking{
		Kind: BookingKindTime, Code: "B4", CompanyID: "2", BadgeID: "00658", TerminalIdx: 769, Timestamp: t4,
	}); err != nil {
		t.Fatalf("B4 Dienstgang: %v", err)
	}
	if h.execs[beforeB4].args["text"] != "B4" {
		t.Fatalf("expected BDTEXT='B4' on B4 booking, got %+v", h.execs[beforeB4].args)
	}
	if h.execs[beforeB4+1].args["ist"] != "00:35" {
		t.Fatalf("expected closed row 2 ist='00:35', got %+v", h.execs[beforeB4+1].args)
	}
	if h.execs[beforeB4+2].args["bs"] != "D" || h.execs[beforeB4+2].args["uk"] != "13:15" {
		t.Fatalf("expected opened Dienstgang row bs='D' uk='13:15', got %+v", h.execs[beforeB4+2].args)
	}
}

func TestAccessZDBValueParity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		code, errByte string
		want          int
	}{
		{"A0", "0", -1},
		{"A0", "", -1},
		{"A0", "2", 3},
		{"A0", "4", 4},
		{"A0", "5", 4},
		{"A0", "8", 1},
		{"A0", ":", 9},
		{"A0", ">", 10},
		{"A0", "A", 0},
		{"A0", "9", 0},
		{"a0", "0", 0},
	}
	for _, tc := range cases {
		if got := accessZDBValue(tc.code, tc.errByte); got != tc.want {
			t.Errorf("accessZDBValue(%q, %q) = %d, want %d", tc.code, tc.errByte, got, tc.want)
		}
	}
}

func TestValidationHelpersReasonCodesPresenceAndErrors(t *testing.T) {
	t.Parallel()
	h := &stubSQLHandler{
		onQuery: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FROM dbo.FEHLGRUENDE"):
				return &stubSQLRows{
					cols: []string{"FGNR", "FGBS", "FGBSF", "FGAE", "FGRUNDUNG"},
					data: [][]driver.Value{
						{"B5", "HAF", "", int64(1), false},
						{"B6", "MW", "", int64(1), false},
						{"BA", "BA", "BAF", int64(0), false},
					},
				}, nil
			case strings.Contains(query, "TEZAULESER"):
				return &stubSQLRows{
					cols: []string{"role"},
					data: [][]driver.Value{{"E"}},
				}, nil
			case strings.Contains(query, "COUNT(*) FROM dbo.BUZEITEN"):
				return &stubSQLRows{
					cols: []string{"cnt"},
					data: [][]driver.Value{{int64(1)}},
				}, nil
			default:
				return &stubSQLRows{}, nil
			}
		},
	}
	store := newMockMSSQLStore(t, h)

	codes, err := store.LoadReasonCodes(t.Context())
	if err != nil {
		t.Fatalf("LoadReasonCodes: %v", err)
	}
	if codes["B5"].BookingKey != "HAF" || !codes["B5"].StartEnd || codes["B6"].BookingKey != "MW" || codes["BA"].FollowUp != "BAF" {
		t.Fatalf("unexpected reason codes: %+v", codes)
	}

	ts := time.Date(2026, 12, 30, 8, 15, 0, 0, time.UTC)
	if err := store.UpdateAccessPresence(t.Context(), 1, 45, 257, ts); err != nil {
		t.Fatalf("UpdateAccessPresence: %v", err)
	}
	if err := store.InsertBookingError(t.Context(), "02001", 658, 0, ts, 769, "B1", "", BookingErrDuplicateSwipe, false); err != nil {
		t.Fatalf("InsertBookingError: %v", err)
	}
	dup, err := store.IsDuplicateTimeBooking(t.Context(), 1, 45, ts, "08:15")
	if err != nil || !dup {
		t.Fatalf("IsDuplicateTimeBooking: got (%v, %v), want (true, nil)", dup, err)
	}
}

func TestMSSQLStoreQueueFlagsGroupsAndNilGuard(t *testing.T) {
	t.Parallel()
	var nilStore MSSQLStore
	if err := nilStore.Ping(t.Context()); err == nil {
		t.Fatal("expected error on nil DB Ping")
	}

	h := &stubSQLHandler{
		onQuery: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "AUSWEISWARTESCHLANGE"):
				return &stubSQLRows{
					cols: []string{"AWFINR", "AWPENR"},
					data: [][]driver.Value{{int64(1), float64(10042)}, {int64(1), float64(10043)}},
				}, nil
			case strings.Contains(query, "ZUTRITTSGRUPPEN"):
				return &stubSQLRows{
					cols: []string{"ZGLNR", "ZGBEZGR", "ZGNAME", "ZGLKZ"},
					data: [][]driver.Value{{int64(1), "01", "All Doors", int64(0)}},
				}, nil
			default:
				return &stubSQLRows{}, nil
			}
		},
		onExec: func(query string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "FLAGS") && len(args) > 0 && args[0].Value == int64(5555) {
				return stubSQLResult{rowsAffected: 1}, nil
			}
			return stubSQLResult{rowsAffected: 0}, nil
		},
	}
	store := newMockMSSQLStore(t, h)

	if err := store.Ping(t.Context()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	items, err := store.PopBadgeQueue(t.Context())
	if err != nil || len(items) != 2 || items[0].EmployeeNo != 10042 || items[1].EmployeeNo != 10043 {
		t.Fatalf("PopBadgeQueue = (%+v, %v)", items, err)
	}
	if set, err := store.PollAndClearFlag(t.Context(), 5555); err != nil || !set {
		t.Fatalf("PollAndClearFlag(5555) = (%v, %v), want (true, nil)", set, err)
	}
	if set, err := store.PollAndClearFlag(t.Context(), 5556); err != nil || set {
		t.Fatalf("PollAndClearFlag(5556) = (%v, %v), want (false, nil)", set, err)
	}
	groups, err := store.LoadAccessGroups(t.Context())
	if err != nil || len(groups) != 1 || groups[0].Code != "01" || groups[0].Name != "All Doors" {
		t.Fatalf("LoadAccessGroups = (%+v, %v)", groups, err)
	}
	if err := store.WriteEvent(t.Context(), 1, "test event"); err != nil {
		t.Fatalf("WriteEvent: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
