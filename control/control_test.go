package control

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/otuschhoff/seki/termproto"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/orders"
)

type fakeDaemon struct {
	cfg    config.Config
	health []TermProto.TerminalHealth
	ords   []orders.Order
}

func (f *fakeDaemon) Config() config.Config            { return f.cfg }
func (f *fakeDaemon) Health() []TermProto.TerminalHealth { return f.health }
func (f *fakeDaemon) ListOrders() []orders.Order       { return f.ords }
func (f *fakeDaemon) DroppedPackets() uint64           { return 2 }

type fakeDB struct {
	synced bool
}

func (f *fakeDB) DBConfig() DBConfigResponse {
	return DBConfigResponse{
		Configured:  true,
		Mode:        "inmem",
		Driver:      "sqlserver",
		Server:      "sql01.corp.example.com",
		Port:        "1433",
		Database:    "TimeAccess",
		Username:    "TimeAccess",
		Encrypt:     "true",
		RedactedDSN: "sqlserver://TimeAccess:***@sql01.corp.example.com:1433?database=TimeAccess&encrypt=true",
	}
}

func (f *fakeDB) DBHealth(_ context.Context) DBHealthResponse {
	return DBHealthResponse{
		Configured:      true,
		Reachable:       true,
		LatencyMS:       3.4,
		CheckedAt:       time.Now().UTC(),
		BufferedPending: 0,
		ReplayedTotal:   5,
	}
}

func (f *fakeDB) TriggerSync(_ context.Context) error {
	f.synced = true
	return nil
}

func TestControlServerAndClientRoundTrip(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sock := filepath.Join(t.TempDir(), "sekid.sock")
	cfg := config.DefaultConfig()
	fd := &fakeDaemon{
		cfg: cfg,
		health: []TermProto.TerminalHealth{
			{
				Name:          cfg.Terminals[0].Name,
				TerminalID:    cfg.Terminals[0].TerminalID(),
				IP:            cfg.Terminals[0].IP,
				Configured:    true,
				Online:        true,
				PacketsIn:     42,
				PacketsOut:    40,
				BookingsTotal: 7,
			},
		},
	}
	fdb := &fakeDB{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	srv := NewServer(sock, "0.4.0-test", fd, fdb, logger)
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Stop(context.Background()) }()

	cli := NewClient(sock)

	ping, err := cli.Ping(ctx)
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if ping.Status != "ok" || ping.Version != "0.4.0-test" || ping.DroppedPackets != 2 {
		t.Fatalf("unexpected ping: %+v", ping)
	}

	terms, err := cli.ListTerminals(ctx)
	if err != nil {
		t.Fatalf("ListTerminals: %v", err)
	}
	if len(terms) != len(cfg.Terminals) || !terms[0].Online || terms[0].BookingsTotal != 7 {
		t.Fatalf("unexpected terminals: len=%d first=%+v", len(terms), terms[0])
	}

	one, err := cli.GetTerminal(ctx, terms[0].TerminalID)
	if err != nil || one.Name != terms[0].Name {
		t.Fatalf("GetTerminal: %+v err=%v", one, err)
	}

	dbCfg, err := cli.DBConfig(ctx)
	if err != nil || !dbCfg.Configured || dbCfg.Database != "TimeAccess" {
		t.Fatalf("DBConfig: %+v err=%v", dbCfg, err)
	}

	dbHealth, err := cli.DBHealth(ctx)
	if err != nil || !dbHealth.Reachable || dbHealth.ReplayedTotal != 5 {
		t.Fatalf("DBHealth: %+v err=%v", dbHealth, err)
	}

	if err := cli.TriggerDBSync(ctx); err != nil || !fdb.synced {
		t.Fatalf("TriggerDBSync: err=%v synced=%v", err, fdb.synced)
	}
}
