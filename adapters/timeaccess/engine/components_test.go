package engine

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockSQLRes struct{ n int64 }

func (m mockSQLRes) LastInsertId() (int64, error) { return 0, nil }
func (m mockSQLRes) RowsAffected() (int64, error) { return m.n, nil }

type mockSQLRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *mockSQLRows) Columns() []string { return r.cols }
func (r *mockSQLRows) Close() error      { return nil }
func (r *mockSQLRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

type mockSQLHub struct {
	mu      sync.Mutex
	execs   []string
	onQuery func(q string) (driver.Rows, error)
	onExec  func(q string) (driver.Result, error)
}

type mockConnector struct{ h *mockSQLHub }

func (c mockConnector) Connect(context.Context) (driver.Conn, error) { return mockConn{h: c.h}, nil }
func (c mockConnector) Driver() driver.Driver                        { return nil }

type mockConn struct{ h *mockSQLHub }

func (c mockConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c mockConn) Close() error                        { return nil }
func (c mockConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c mockConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if c.h.onQuery == nil {
		return &mockSQLRows{}, nil
	}
	return c.h.onQuery(q)
}

func (c mockConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.h.mu.Lock()
	c.h.execs = append(c.h.execs, q)
	fn := c.h.onExec
	c.h.mu.Unlock()
	if fn != nil {
		return fn(q)
	}
	return mockSQLRes{n: 1}, nil
}

type mockProvider struct{ db *sql.DB }

func (m mockProvider) DB() *sql.DB                                         { return m.db }
func (m mockProvider) TraceSQL(_, _ string, _ time.Time, _ int64, _ error) {}

func newTestSQLProvider(t *testing.T, h *mockSQLHub) SQLProvider {
	t.Helper()
	db := sql.OpenDB(mockConnector{h: h})
	t.Cleanup(func() { _ = db.Close() })
	return mockProvider{db: db}
}

func TestBadgeExportAtomicWriteAndDryRun(t *testing.T) {
	t.Parallel()
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			if strings.Contains(q, "FROM dbo.PERSONAL") {
				return &mockSQLRows{
					cols: []string{"badge", "ext"},
					data: [][]driver.Value{{"10042", "EXT-A"}, {"10043", "EXT-B"}},
				}, nil
			}
			return &mockSQLRows{}, nil
		},
	}
	outPath := filepath.Join(t.TempDir(), "badges.dat")
	comp := NewBadgeExportComponent(newTestSQLProvider(t, h), BadgeExportConfig{OutputPath: outPath})

	res, err := comp.Run(t.Context(), true, slog.Default())
	if err != nil || res.Items != 2 {
		t.Fatalf("dry-run: res=%+v err=%v", res, err)
	}
	if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected no file on dry-run, stat=%v", statErr)
	}

	res, err = comp.Run(t.Context(), false, slog.Default())
	if err != nil || res.Items != 2 {
		t.Fatalf("real run: res=%+v err=%v", res, err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read exported file: %v", err)
	}
	want := "10042,0,0,EXT-A\r\n10043,0,0,EXT-B\r\n"
	if string(raw) != want {
		t.Fatalf("exported CSV = %q, want %q", string(raw), want)
	}
}

func TestDigestMailerGroupsByRecipientAndClearsQueue(t *testing.T) {
	t.Parallel()
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			if strings.Contains(q, "FROM dbo.SAMMELEMAIL") {
				return &mockSQLRows{
					cols: []string{"id", "wb", "email", "name", "req", "abs", "from"},
					data: [][]driver.Value{
						{int64(1), int64(10), "mgr@example.com", "mgr", int64(501), true, "noreply@example.com"},
						{int64(2), int64(10), "mgr@example.com", "mgr", int64(502), false, "noreply@example.com"},
					},
				}, nil
			}
			return &mockSQLRows{}, nil
		},
	}
	comp := NewDigestMailerComponent(newTestSQLProvider(t, h), DigestMailerConfig{
		Domain:  "corp.example.com",
		Relay:   "mailgw.corp.example.com:25",
		From:    "timemgmt@example.com",
		Subject: "Digest",
	})
	var sentBodies []string
	comp.sender = func(_ context.Context, _, to, _, body string) error {
		if to != "mgr@example.com" {
			t.Errorf("unexpected recipient %q", to)
		}
		sentBodies = append(sentBodies, body)
		return nil
	}

	res, err := comp.Run(t.Context(), false, slog.Default())
	if err != nil || res.Items != 1 || len(sentBodies) != 1 {
		t.Fatalf("Run: res=%+v err=%v sent=%d", res, err, len(sentBodies))
	}
	if !strings.Contains(sentBodies[0], "Absence request #501") || !strings.Contains(sentBodies[0], "Booking correction request #502") {
		t.Fatalf("unexpected digest body: %q", sentBodies[0])
	}
	// 2 delivered QueueIDs -> 2 pairs of per-ID DELETE statements (never blanket table truncate!).
	if len(h.execs) != 4 {
		t.Fatalf("expected 4 per-ID queue DELETE execs, got %d", len(h.execs))
	}
	for _, q := range h.execs {
		if !strings.Contains(q, "WHERE") {
			t.Fatalf("expected race-safe WHERE clause on queue delete, got %q", q)
		}
	}
}

type stubSyncer struct {
	allCalls   int
	badgeCalls []BadgeTarget
}

func (s *stubSyncer) SyncAll(context.Context) error { s.allCalls++; return nil }
func (s *stubSyncer) SyncBadges(_ context.Context, t []BadgeTarget) error {
	s.badgeCalls = append(s.badgeCalls, t...)
	return nil
}

func TestSyncTriggerFlagsAndBadgeQueue(t *testing.T) {
	t.Parallel()
	h := &mockSQLHub{
		onQuery: func(q string) (driver.Rows, error) {
			switch {
			case strings.Contains(q, "FROM dbo.FLAGS"):
				return &mockSQLRows{cols: []string{"flw"}, data: [][]driver.Value{{"TRUE"}}}, nil
			case strings.Contains(q, "FROM dbo.AUSWEISWARTESCHLANGE"):
				return &mockSQLRows{cols: []string{"f", "p"}, data: [][]driver.Value{{int64(1), float64(42)}}}, nil
			default:
				return &mockSQLRows{}, nil
			}
		},
	}
	syncer := &stubSyncer{}
	comp := NewSyncTriggerComponent(newTestSQLProvider(t, h), syncer, SyncTriggerConfig{})
	res, err := comp.Run(t.Context(), false, slog.Default())
	if err != nil || res.Items != 3 || syncer.allCalls != 2 || len(syncer.badgeCalls) != 1 {
		t.Fatalf("Run: res=%+v err=%v all=%d badges=%+v", res, err, syncer.allCalls, syncer.badgeCalls)
	}
}

func TestNewDefaultEngineRegistersAllEightComponentsDisabledByDefault(t *testing.T) {
	t.Parallel()
	eng, dayCalc, err := NewDefaultEngine(DefaultConfig(), newTestSQLProvider(t, &mockSQLHub{}), &stubSyncer{}, slog.Default())
	if err != nil || dayCalc == nil {
		t.Fatalf("NewDefaultEngine: err=%v dayCalc=%v", err, dayCalc)
	}
	statuses := eng.ListStatus()
	if len(statuses) != 8 {
		t.Fatalf("expected 8 components, got %d", len(statuses))
	}
	for _, st := range statuses {
		if st.Enabled {
			t.Fatalf("expected component %q disabled by default", st.ID)
		}
	}
}
