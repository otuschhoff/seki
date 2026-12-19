package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/recorder"
)

// stateReader abstracts read-only state inspection so sekictl can query either
// a live sekid daemon over IPC (*control.Client) or persistent local files/DB
// directly when sekid is stopped (*offlineReader).
type stateReader interface {
	ListTerminals(ctx context.Context) ([]control.TerminalInfo, error)
	GetTerminal(ctx context.Context, id string) (control.TerminalInfo, error)
	ListOrders(ctx context.Context) (control.OrdersResponse, error)
	DBConfig(ctx context.Context) (control.DBConfigResponse, error)
	DBHealth(ctx context.Context) (control.DBHealthResponse, error)
	RecordingStatus(ctx context.Context) (recorder.Status, error)
	RecordingFiles(ctx context.Context) ([]recorder.FileInfo, error)
	RecordingEntries(ctx context.Context, fileName string, limit int, dirFilter string) ([]recorder.Entry, error)
	AuditStatus(ctx context.Context) (audit.Status, error)
	AuditFiles(ctx context.Context, stream string) ([]audit.FileInfo, error)
	AuditConfigEntries(ctx context.Context, fileName string, limit int, terminal, badge, changeType string) ([]audit.ConfigEntry, error)
	AuditTerminalEntries(ctx context.Context, fileName string, limit int, terminal, badge, eventType string) ([]audit.TerminalEntry, error)
}

var (
	_ stateReader = (*control.Client)(nil)
	_ stateReader = (*offlineReader)(nil)
)

type offlineReader struct {
	cfgPath        string
	TimeAccessCfgPath string
	logger         *slog.Logger
}

func (o *rootOpts) offline() *offlineReader {
	cfgPath := strings.TrimSpace(o.configPath)
	if cfgPath == "" {
		cfgPath = "seki.json"
	}
	l := o.logger
	if l == nil {
		l = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &offlineReader{
		cfgPath:        cfgPath,
		TimeAccessCfgPath: strings.TrimSpace(o.TimeAccessConfigPath),
		logger:         l,
	}
}

// query executes fn against live sekid IPC unless --offline is set.
// If live IPC fails and an explicit --config or --bridge-config was provided,
// it transparently falls back to offline local-disk/DB inspection.
func queryState[T any](o *rootOpts, errOut io.Writer, fn func(stateReader) (T, error)) (res T, isOffline bool, err error) {
	if o.offlineMode {
		res, err = fn(o.offline())
		return res, true, err
	}
	res, err = fn(o.client())
	if err == nil {
		return res, false, nil
	}
	if strings.TrimSpace(o.configPath) == "" && strings.TrimSpace(o.TimeAccessConfigPath) == "" {
		return res, false, err
	}
	if errOut != nil {
		_, _ = fmt.Fprintf(errOut, "note: sekid unreachable (%v); falling back to offline inspection\n", err)
	}
	res, offErr := fn(o.offline())
	if offErr != nil {
		return res, true, fmt.Errorf("live IPC failed (%v) and offline inspection failed: %w", err, offErr)
	}
	return res, true, nil
}

func (r *offlineReader) loadConfig() (config.Config, error) {
	return config.Load(r.cfgPath)
}

func (r *offlineReader) ListTerminals(_ context.Context) ([]control.TerminalInfo, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	out := make([]control.TerminalInfo, 0, len(cfg.Terminals))
	for _, tc := range cfg.Terminals {
		out = append(out, control.TerminalInfo{
			Name:             tc.Name,
			TerminalID:       tc.TerminalID(),
			Address:          tc.TermProtoAddress(),
			IP:               tc.IP,
			Port:             tc.Port,
			GID:              tc.GID,
			DID:              tc.DID,
			DeviceRangeStart: tc.DeviceRangeStart,
			DeviceRangeEnd:   tc.DeviceRangeEnd,
			Model:            tc.Model,
			ProgramNumber:    tc.ProgramNumber,
			DSTExtended:      tc.IsDSTExtended(),
			BPS:              tc.BPS,
			Mode:             tc.Mode,
			Type:             tc.Type,
			Flags:            tc.Flags,
			Encoding:         string(tc.Encoding),
			Disabled:         tc.Disabled,
		})
	}
	return out, nil
}

func (r *offlineReader) GetTerminal(ctx context.Context, id string) (control.TerminalInfo, error) {
	terms, err := r.ListTerminals(ctx)
	if err != nil {
		return control.TerminalInfo{}, err
	}
	want := strings.TrimSpace(id)
	for _, ti := range terms {
		if strings.EqualFold(ti.TerminalID, want) ||
			strings.EqualFold(ti.Name, want) ||
			ti.Address == want ||
			strings.EqualFold(ti.IP, want) {
			return ti, nil
		}
	}
	return control.TerminalInfo{}, fmt.Errorf("terminal %q not found in %s", want, r.cfgPath)
}

func (r *offlineReader) ListOrders(_ context.Context) (control.OrdersResponse, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return control.OrdersResponse{}, err
	}
	store, err := orders.NewStore(filepath.Join(cfg.DataDir, "orders.json"))
	if err != nil {
		return control.OrdersResponse{}, err
	}
	return control.OrdersResponse{
		Orders: store.List(cfg.ClientName, cfg.StreamName),
	}, nil
}

func (r *offlineReader) openRecorder() (*recorder.Recorder, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	dir := cfg.Recording.Dir
	if dir == "" {
		dir = filepath.Join(cfg.DataDir, "recordings")
	}
	return recorder.New(dir, false, cfg.Recording.MaxBytes, cfg.Recording.SegmentBytes, r.logger)
}

func (r *offlineReader) RecordingStatus(_ context.Context) (recorder.Status, error) {
	rec, err := r.openRecorder()
	if err != nil {
		return recorder.Status{}, err
	}
	defer rec.Close()
	return rec.Status(), nil
}

func (r *offlineReader) RecordingFiles(_ context.Context) ([]recorder.FileInfo, error) {
	rec, err := r.openRecorder()
	if err != nil {
		return nil, err
	}
	defer rec.Close()
	return rec.ListFiles()
}

func (r *offlineReader) RecordingEntries(_ context.Context, fileName string, limit int, dirFilter string) ([]recorder.Entry, error) {
	rec, err := r.openRecorder()
	if err != nil {
		return nil, err
	}
	defer rec.Close()
	return rec.ReadEntries(fileName, limit, dirFilter)
}

func (r *offlineReader) openAudit() (*audit.Trail, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	dir := cfg.Audit.Dir
	if dir == "" {
		dir = filepath.Join(cfg.DataDir, "audit")
	}
	maxB := cfg.Audit.MaxBytes
	if maxB == 0 && !cfg.Audit.ConfigEnabled && !cfg.Audit.TerminalEnabled {
		maxB = audit.DefaultMaxBytes
	}
	return audit.New(dir, false, false, maxB, r.logger)
}

func (r *offlineReader) AuditStatus(_ context.Context) (audit.Status, error) {
	tr, err := r.openAudit()
	if err != nil {
		return audit.Status{}, err
	}
	defer tr.Close()
	return tr.Status(), nil
}

func (r *offlineReader) AuditFiles(_ context.Context, stream string) ([]audit.FileInfo, error) {
	tr, err := r.openAudit()
	if err != nil {
		return nil, err
	}
	defer tr.Close()
	return tr.ListFiles(stream)
}

func (r *offlineReader) AuditConfigEntries(_ context.Context, fileName string, limit int, terminal, badge, changeType string) ([]audit.ConfigEntry, error) {
	tr, err := r.openAudit()
	if err != nil {
		return nil, err
	}
	defer tr.Close()
	return tr.ReadConfigEntries(fileName, limit, terminal, badge, changeType)
}

func (r *offlineReader) AuditTerminalEntries(_ context.Context, fileName string, limit int, terminal, badge, eventType string) ([]audit.TerminalEntry, error) {
	tr, err := r.openAudit()
	if err != nil {
		return nil, err
	}
	defer tr.Close()
	return tr.ReadTerminalEntries(fileName, limit, terminal, badge, eventType)
}

func (r *offlineReader) resolveTimeAccessBufferPath(accCfg TimeAccess.Config) string {
	if p := strings.TrimSpace(accCfg.BufferFile); p != "" {
		return p
	}
	dir := accCfg.AuditDir
	if dir == "" {
		if cfg, err := r.loadConfig(); err == nil && cfg.DataDir != "" {
			dir = cfg.DataDir
		} else {
			dir = "./data"
		}
	}
	return filepath.Join(dir, "timeaccess_bookings.spool")
}

func (r *offlineReader) DBConfig(_ context.Context) (control.DBConfigResponse, error) {
	if r.TimeAccessCfgPath == "" {
		return control.DBConfigResponse{}, errors.New("offline db config requires --bridge-config <path>")
	}
	accCfg, err := TimeAccess.LoadConfig(r.TimeAccessCfgPath)
	if err != nil {
		return control.DBConfigResponse{}, err
	}
	dsn := TimeAccess.SanitizeDSN(accCfg.SQLDSN)
	return control.DBConfigResponse{
		Configured:    true,
		Mode:          string(accCfg.Mode),
		Driver:        dsn.Driver,
		Server:        dsn.Server,
		Port:          dsn.Port,
		Database:      dsn.Database,
		Username:      dsn.Username,
		Encrypt:       dsn.Encrypt,
		RedactedDSN:   dsn.RedactedDSN,
		Timezone:      accCfg.Timezone,
		SyncTimes:     append([]string(nil), accCfg.SyncTimes...),
		StagingDir:    accCfg.StagingDir,
		AuditDir:      accCfg.AuditDir,
		BufferFile:    r.resolveTimeAccessBufferPath(accCfg),
		WriteAuditLog: accCfg.WriteAuditLog,
		SendDateTime:  accCfg.SendDateTime,
		SendDST:       accCfg.SendDST,
	}, nil
}

func (r *offlineReader) DBHealth(ctx context.Context) (control.DBHealthResponse, error) {
	if r.TimeAccessCfgPath == "" {
		return control.DBHealthResponse{}, errors.New("offline db health requires --bridge-config <path>")
	}
	accCfg, err := TimeAccess.LoadConfig(r.TimeAccessCfgPath)
	if err != nil {
		return control.DBHealthResponse{}, err
	}
	rawStore, err := TimeAccess.OpenMSSQLStoreLazy(accCfg.SQLDSN)
	if err != nil {
		return control.DBHealthResponse{}, err
	}
	defer rawStore.Close()

	bufPath := r.resolveTimeAccessBufferPath(accCfg)
	bs, err := TimeAccess.NewBufferedStore(rawStore, bufPath, accCfg.BufferReplayInterval.Std(), r.logger)
	if err != nil {
		return control.DBHealthResponse{}, err
	}
	st := bs.Stats()

	start := time.Now()
	pingErr := rawStore.Ping(ctx)
	latMS := float64(time.Since(start).Microseconds()) / 1000.0

	resp := control.DBHealthResponse{
		Configured:      true,
		Reachable:       pingErr == nil,
		LatencyMS:       latMS,
		CheckedAt:       time.Now().UTC(),
		BufferedPending: st.PendingCount,
		ReplayedTotal:   st.ReplayedTotal,
		BufferFile:      st.BufferFile,
	}
	if pingErr != nil {
		resp.Error = pingErr.Error()
	}
	return resp, nil
}
