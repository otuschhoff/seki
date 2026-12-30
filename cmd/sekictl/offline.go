package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/otuschhoff/seki/adapters/timeaccess"
	"github.com/otuschhoff/seki/audit"
	"github.com/otuschhoff/seki/config"
	"github.com/otuschhoff/seki/control"
	"github.com/otuschhoff/seki/orders"
	"github.com/otuschhoff/seki/recorder"
)

const (
	envConfigPath           = "SEKI_CONFIG"
	envTimeAccessConfigPath = "SEKI_BRIDGE_CONFIG"
	defaultConfigFile       = "seki.json"
	defaultDataDir          = "./data"
	defaultDBPingTimeout    = 10 * time.Second
	offlineTerminalStatus   = "daemon-stopped"
)

func defaultSekiConfigCandidates() []string {
	return []string{
		"seki.yaml",
		"seki.yml",
		"seki.json",
		filepath.Join("local", "seki.yaml"),
		filepath.Join("local", "seki.yml"),
		filepath.Join("local", "seki.json"),
		"/etc/seki/seki.yaml",
		"/etc/seki/seki.yml",
		"/etc/seki/seki.json",
	}
}

func defaultTimeAccessConfigCandidates() []string {
	return []string{
		"bridge.yaml",
		"timeaccess.yml",
		"timeaccess.json",
		filepath.Join("local", "bridge.yaml"),
		filepath.Join("local", "timeaccess.yml"),
		filepath.Join("local", "timeaccess.json"),
		"/etc/seki/bridge.yaml",
		"/etc/seki/timeaccess.yml",
		"/etc/seki/timeaccess.json",
	}
}

func firstExistingFile(paths ...string) string {
	for _, p := range paths {
		if p == "" {
			continue
		}
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// resolveConfigPath returns explicit --config, SEKI_CONFIG, or the first
// auto-discovered seki config file (or "" if none exist).
func resolveConfigPath(explicit string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv(envConfigPath)); p != "" {
		return p
	}
	return firstExistingFile(defaultSekiConfigCandidates()...)
}

// resolveTimeAccessConfigPath returns explicit --bridge-config, SEKI_BRIDGE_CONFIG,
// a sibling timeaccess.{yaml,yml,json} next to sekiCfgPath, or the first
// auto-discovered timeaccess config file (or "" if none exist).
func resolveTimeAccessConfigPath(explicit, sekiCfgPath string) string {
	if p := strings.TrimSpace(explicit); p != "" {
		return p
	}
	if p := strings.TrimSpace(os.Getenv(envTimeAccessConfigPath)); p != "" {
		return p
	}
	if sekiCfgPath != "" {
		dir := filepath.Dir(sekiCfgPath)
		if p := firstExistingFile(
			filepath.Join(dir, "bridge.yaml"),
			filepath.Join(dir, "timeaccess.yml"),
			filepath.Join(dir, "timeaccess.json"),
		); p != "" {
			return p
		}
	}
	return firstExistingFile(defaultTimeAccessConfigCandidates()...)
}

// stateReader abstracts read-only state inspection so sekictl can query either
// a live sekid daemon over IPC (*control.Client) or persistent local files/DB
// directly when sekid is stopped (*offlineReader).
//
//nolint:interfacebloat // unified live-IPC / offline-disk facade mirroring control.Client read endpoints
type stateReader interface {
	ListTerminals(ctx context.Context) ([]control.TerminalInfo, error)
	GetTerminal(ctx context.Context, id string) (control.TerminalInfo, error)
	ListOrders(ctx context.Context) (control.OrdersResponse, error)
	DBConfig(ctx context.Context) (control.DBConfigResponse, error)
	DBHealth(ctx context.Context) (control.DBHealthResponse, error)
	ListBadges(ctx context.Context) ([]timeaccess.BadgeDirectoryEntry, error)
	ListDoors(ctx context.Context) ([]control.DoorInfo, error)
	ListGroups(ctx context.Context) ([]control.AccessGroupInfo, error)
	RecordingStatus(ctx context.Context) (recorder.Status, error)
	RecordingFiles(ctx context.Context) ([]recorder.FileInfo, error)
	RecordingEntries(ctx context.Context, fileName string, limit int, dirFilter string) ([]recorder.Entry, error)
	AuditStatus(ctx context.Context) (audit.Status, error)
	AuditFiles(ctx context.Context, stream string) ([]audit.FileInfo, error)
	AuditConfigEntries(ctx context.Context, fileName string, limit int, terminal, badge, changeType string) ([]audit.ConfigEntry, error)
	AuditTerminalEntries(ctx context.Context, fileName string, limit int, terminal, badge, eventType string) ([]audit.TerminalEntry, error)
	AuditSQLEntries(ctx context.Context, fileName string, limit int, opFilter string, errorsOnly bool) ([]audit.SQLEntry, error)
	AuditBridgeEntries(ctx context.Context, fileName string, limit int, channelFilter string, errorsOnly bool) ([]audit.BridgeEntry, error)
}

var (
	_ stateReader = (*control.Client)(nil)
	_ stateReader = (*offlineReader)(nil)
)

type offlineReader struct {
	cfgPath       string
	bridgeCfgPath string
	errOut        io.Writer

	cfgOnce sync.Once
	cfg     config.Config
	cfgErr  error

	sqlMu       sync.Mutex
	sqlStore    *timeaccess.MSSQLStore
	sqlStoreErr error
	sqlOpened   bool

	termsMu     sync.Mutex
	sqlTerms    []timeaccess.Terminal
	sqlTermsErr error
	termsLoaded bool
}

func (r *offlineReader) Close() {
	r.sqlMu.Lock()
	st := r.sqlStore
	r.sqlStore = nil
	r.sqlMu.Unlock()
	if st != nil {
		_ = st.Close()
	}
}

// loadTimeAccessConfigWithFallback loads accPath while injecting the companion
// seki config (when sekiPath exists and loads cleanly) so standalone
// bridge.yaml files with mode: "inmem" validate without duplicating `seki:`.
func loadTimeAccessConfigWithFallback(accPath, sekiPath string) (timeaccess.Config, error) {
	var fallback *config.Config
	if sekiPath != "" {
		if sc, err := config.Load(sekiPath); err == nil {
			fallback = &sc
		}
	}
	accCfg, err := timeaccess.LoadConfigWithSeki(accPath, fallback)
	if err != nil {
		return timeaccess.Config{}, fmt.Errorf("load timeaccess config %q: %w", accPath, err)
	}
	return accCfg, nil
}

func (r *offlineReader) loadTimeAccessConfig() (timeaccess.Config, error) {
	return loadTimeAccessConfigWithFallback(r.bridgeCfgPath, r.cfgPath)
}

func isContextCancellation(ctx context.Context, err error) bool {
	return (ctx != nil && ctx.Err() != nil) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}

func (r *offlineReader) openSQLStore(ctx context.Context) (*timeaccess.MSSQLStore, error) {
	r.sqlMu.Lock()
	defer r.sqlMu.Unlock()
	if r.sqlOpened {
		return r.sqlStore, r.sqlStoreErr
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if r.bridgeCfgPath == "" {
		r.sqlOpened = true
		r.sqlStoreErr = errors.New("offline SQL inspection requires --bridge-config <path>")
		return nil, r.sqlStoreErr
	}
	accCfg, err := r.loadTimeAccessConfig()
	if err != nil {
		r.sqlOpened = true
		r.sqlStoreErr = fmt.Errorf("load timeaccess config %q: %w", r.bridgeCfgPath, err)
		return nil, r.sqlStoreErr
	}
	st, err := timeaccess.OpenMSSQLStore(ctx, accCfg.SQLDSN)
	if err != nil {
		wrapped := fmt.Errorf("open timeaccess SQL store: %w", err)
		// Memoize non-cancellation failures per CLI invocation so multi-section
		// commands like `debug bundle --offline` do not repeat dial timeouts, but
		// never poison subsequent calls when only the caller's context was canceled.
		if !isContextCancellation(ctx, err) {
			r.sqlOpened = true
			r.sqlStoreErr = wrapped
		}
		return nil, wrapped
	}
	r.sqlOpened = true
	r.sqlStore = st
	return st, nil
}

func (r *offlineReader) loadSQLTerminals(ctx context.Context) ([]timeaccess.Terminal, error) {
	r.termsMu.Lock()
	defer r.termsMu.Unlock()
	if r.termsLoaded {
		return r.sqlTerms, r.sqlTermsErr
	}
	st, err := r.openSQLStore(ctx)
	if err != nil {
		if !isContextCancellation(ctx, err) {
			r.termsLoaded = true
			r.sqlTermsErr = err
		}
		return nil, err
	}
	terms, err := st.LoadActiveTerminals(ctx)
	if err != nil {
		wrapped := fmt.Errorf("load active SQL terminals: %w", err)
		if !isContextCancellation(ctx, err) {
			r.termsLoaded = true
			r.sqlTermsErr = wrapped
		}
		return nil, wrapped
	}
	r.termsLoaded = true
	r.sqlTerms = terms
	return terms, nil
}

func (o *rootOpts) offline(errOut io.Writer) *offlineReader {
	if o.offlineCache != nil {
		if errOut != nil {
			o.offlineCache.errOut = errOut
		}
		return o.offlineCache
	}
	cfgPath := resolveConfigPath(o.configPath)
	accPath := resolveTimeAccessConfigPath(o.timeaccessConfigPath, cfgPath)
	if cfgPath == "" {
		cfgPath = defaultConfigFile
	}
	o.offlineCache = &offlineReader{
		cfgPath:       cfgPath,
		bridgeCfgPath: accPath,
		errOut:        errOut,
	}
	return o.offlineCache
}

// queryState executes fn against live sekid IPC unless --offline is set.
// If live IPC is unreachable, it gracefully falls back to offline local-disk/DB
// inspection using explicit flags, environment variables, or auto-discovered
// local config files.
//
//nolint:ireturn // generic IPC-with-offline-fallback wrapper returns caller's concrete T
func queryState[T any](o *rootOpts, errOut io.Writer, fn func(stateReader) (T, error)) (T, bool, error) {
	if o.offlineMode || o.offlineFallbackNoted {
		res, err := fn(o.offline(errOut))
		return res, true, err
	}
	cl := o.client()
	defer cl.Close()
	res, err := fn(cl)
	if err == nil {
		return res, false, nil
	}
	cfgPath := resolveConfigPath(o.configPath)
	accPath := resolveTimeAccessConfigPath(o.timeaccessConfigPath, cfgPath)
	if cfgPath == "" && accPath == "" {
		return res, false, err
	}
	o.offlineFallbackNoted = true
	if errOut != nil {
		_, _ = fmt.Fprintf(errOut, "note: sekid unreachable; falling back to offline/direct DB inspection\n")
	}
	res, offErr := fn(o.offline(errOut))
	if offErr != nil {
		return res, true, fmt.Errorf("live IPC failed (%w) and offline inspection failed: %w", err, offErr)
	}
	return res, true, nil
}

func (r *offlineReader) loadConfig() (config.Config, error) {
	r.cfgOnce.Do(func() {
		r.cfg, r.cfgErr = config.Load(r.cfgPath)
	})
	return r.cfg, r.cfgErr
}

func (r *offlineReader) ListTerminals(_ context.Context) ([]control.TerminalInfo, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	out := make([]control.TerminalInfo, 0, len(cfg.Terminals))
	for _, tc := range cfg.Terminals {
		out = append(out, control.TerminalInfoFromConfig(tc, nil))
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
		if control.MatchTerminal(ti, want) {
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
	store, err := orders.NewStore(cfg.OrdersPath())
	if err != nil {
		return control.OrdersResponse{}, fmt.Errorf("open order store: %w", err)
	}
	return control.OrdersResponse{
		Orders: store.List(cfg.ClientName, cfg.StreamName),
	}, nil
}

func (r *offlineReader) RecordingStatus(_ context.Context) (recorder.Status, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return recorder.Status{}, err
	}
	dir := cfg.RecordingDir()
	files, err := recorder.ListFilesInDir(dir)
	if err != nil {
		return recorder.Status{}, fmt.Errorf("list recording files: %w", err)
	}
	var totalBytes int64
	for _, f := range files {
		totalBytes += f.SizeBytes
	}
	maxB := cfg.Recording.MaxBytes
	if maxB <= 0 {
		maxB = recorder.DefaultMaxBytes
	}
	segB := cfg.Recording.SegmentBytes
	if segB <= 0 {
		segB = recorder.DefaultSegmentBytes
	}
	return recorder.Status{
		Enabled:      cfg.Recording.Enabled,
		Dir:          dir,
		MaxBytes:     maxB,
		SegmentBytes: segB,
		CurrentBytes: totalBytes,
		FileCount:    len(files),
	}, nil
}

func (r *offlineReader) RecordingFiles(_ context.Context) ([]recorder.FileInfo, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	files, err := recorder.ListFilesInDir(cfg.RecordingDir())
	if err != nil {
		return nil, fmt.Errorf("list recording files: %w", err)
	}
	return files, nil
}

func (r *offlineReader) RecordingEntries(_ context.Context, fileName string, limit int, dirFilter string) ([]recorder.Entry, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	entries, err := recorder.ReadEntriesFromDir(cfg.RecordingDir(), fileName, limit, dirFilter)
	if err != nil {
		return nil, fmt.Errorf("read recording entries: %w", err)
	}
	return entries, nil
}

func (r *offlineReader) AuditStatus(_ context.Context) (audit.Status, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return audit.Status{}, err
	}
	dir := cfg.AuditDir()
	files, err := audit.ListFilesInDir(dir, "")
	if err != nil {
		return audit.Status{}, fmt.Errorf("list audit files: %w", err)
	}
	var totalBytes int64
	var cfgFiles, termFiles, sqlFiles, bridgeFiles int
	for _, f := range files {
		totalBytes += f.SizeBytes
		switch f.Stream {
		case audit.StreamConfig:
			cfgFiles++
		case audit.StreamTerminal:
			termFiles++
		case audit.StreamSQL:
			sqlFiles++
		case audit.StreamBridge:
			bridgeFiles++
		}
	}
	maxB := cfg.Audit.MaxBytes
	if maxB == 0 && !cfg.Audit.ConfigEnabled && !cfg.Audit.TerminalEnabled && !cfg.Audit.SQLEnabled && !cfg.Audit.BridgeEnabled {
		maxB = audit.DefaultMaxBytes
	}
	return audit.Status{
		ConfigEnabled:   cfg.Audit.ConfigEnabled,
		TerminalEnabled: cfg.Audit.TerminalEnabled,
		SQLEnabled:      cfg.Audit.SQLEnabled,
		BridgeEnabled:   cfg.Audit.BridgeEnabled,
		Dir:             dir,
		MaxBytes:        maxB,
		CurrentBytes:    totalBytes,
		ConfigFiles:     cfgFiles,
		TerminalFiles:   termFiles,
		SQLFiles:        sqlFiles,
		BridgeFiles:     bridgeFiles,
	}, nil
}

func (r *offlineReader) AuditFiles(_ context.Context, stream string) ([]audit.FileInfo, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	files, err := audit.ListFilesInDir(cfg.AuditDir(), stream)
	if err != nil {
		return nil, fmt.Errorf("list audit files: %w", err)
	}
	return files, nil
}

func (r *offlineReader) AuditConfigEntries(_ context.Context, fileName string, limit int, terminal, badge, changeType string) ([]audit.ConfigEntry, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	entries, err := audit.ReadConfigEntriesFromDir(cfg.AuditDir(), fileName, limit, terminal, badge, changeType)
	if err != nil {
		return nil, fmt.Errorf("read config audit entries: %w", err)
	}
	return entries, nil
}

func (r *offlineReader) AuditTerminalEntries(_ context.Context, fileName string, limit int, terminal, badge, eventType string) ([]audit.TerminalEntry, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	entries, err := audit.ReadTerminalEntriesFromDir(cfg.AuditDir(), fileName, limit, terminal, badge, eventType)
	if err != nil {
		return nil, fmt.Errorf("read terminal audit entries: %w", err)
	}
	return entries, nil
}

func (r *offlineReader) AuditSQLEntries(_ context.Context, fileName string, limit int, opFilter string, errorsOnly bool) ([]audit.SQLEntry, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	entries, err := audit.ReadSQLEntriesFromDir(cfg.AuditDir(), fileName, limit, opFilter, errorsOnly)
	if err != nil {
		return nil, fmt.Errorf("read sql audit entries: %w", err)
	}
	return entries, nil
}

func (r *offlineReader) AuditBridgeEntries(_ context.Context, fileName string, limit int, channelFilter string, errorsOnly bool) ([]audit.BridgeEntry, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	entries, err := audit.ReadBridgeEntriesFromDir(cfg.AuditDir(), fileName, limit, channelFilter, errorsOnly)
	if err != nil {
		return nil, fmt.Errorf("read bridge audit entries: %w", err)
	}
	return entries, nil
}

func (r *offlineReader) resolveTimeAccessBufferPath(accCfg timeaccess.Config) string {
	if p := strings.TrimSpace(accCfg.BufferFile); p != "" {
		return p
	}
	dir := accCfg.AuditDir
	if dir == "" {
		if cfg, err := r.loadConfig(); err == nil && cfg.DataDir != "" {
			dir = cfg.DataDir
		} else {
			dir = defaultDataDir
		}
	}
	return filepath.Join(dir, timeaccess.DefaultBufferFileName)
}

func (r *offlineReader) DBConfig(_ context.Context) (control.DBConfigResponse, error) {
	if r.bridgeCfgPath == "" {
		return control.DBConfigResponse{}, errors.New("offline db config requires --bridge-config <path>")
	}
	accCfg, err := r.loadTimeAccessConfig()
	if err != nil {
		return control.DBConfigResponse{}, fmt.Errorf("load timeaccess config: %w", err)
	}
	dsn := timeaccess.SanitizeDSN(accCfg.SQLDSN)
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
	if r.bridgeCfgPath == "" {
		return control.DBHealthResponse{}, errors.New("offline db health requires --bridge-config <path>")
	}
	accCfg, err := r.loadTimeAccessConfig()
	if err != nil {
		return control.DBHealthResponse{}, fmt.Errorf("load timeaccess config: %w", err)
	}
	rawStore, err := timeaccess.OpenMSSQLStoreLazy(accCfg.SQLDSN)
	if err != nil {
		return control.DBHealthResponse{}, fmt.Errorf("open timeaccess SQL store: %w", err)
	}
	defer func() { _ = rawStore.Close() }()

	bufPath := r.resolveTimeAccessBufferPath(accCfg)
	st := timeaccess.ReadBufferStats(bufPath)

	pingCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		pingCtx, cancel = context.WithTimeout(ctx, defaultDBPingTimeout)
		defer cancel()
	}
	start := time.Now()
	pingErr := rawStore.Ping(pingCtx)
	latMS := float64(time.Since(start).Microseconds()) / float64(time.Millisecond/time.Microsecond)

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

func (r *offlineReader) ListBadges(ctx context.Context) ([]timeaccess.BadgeDirectoryEntry, error) {
	rawStore, err := r.openSQLStore(ctx)
	if err != nil {
		return nil, err
	}
	badges, err := rawStore.LoadBadgeDirectory(ctx)
	if err != nil {
		return nil, fmt.Errorf("load badge directory: %w", err)
	}
	return badges, nil
}

func (r *offlineReader) tryLoadSQLTerminals(ctx context.Context) []timeaccess.Terminal {
	if r.bridgeCfgPath == "" {
		return nil
	}
	terms, err := r.loadSQLTerminals(ctx)
	if err != nil {
		if r.errOut != nil {
			_, _ = fmt.Fprintf(r.errOut, "note: SQL door enrichment unavailable (%v); showing config-only doors\n", err)
		}
		return nil
	}
	return terms
}

func (r *offlineReader) ListDoors(ctx context.Context) ([]control.DoorInfo, error) {
	cfg, err := r.loadConfig()
	if err != nil {
		return nil, err
	}
	return control.BuildDoorMappings(cfg, r.tryLoadSQLTerminals(ctx)), nil
}

func (r *offlineReader) ListGroups(ctx context.Context) ([]control.AccessGroupInfo, error) {
	var cfg config.Config
	if loadedCfg, cfgErr := r.loadConfig(); cfgErr == nil {
		cfg = loadedCfg
	}
	if r.bridgeCfgPath == "" {
		if len(cfg.AccessGroups) > 0 || len(cfg.AccessRules) > 0 {
			doors := control.BuildDoorMappings(cfg, nil)
			return control.BuildAccessGroups(nil, nil, nil, doors, cfg.AccessGroups, cfg.AccessRules), nil
		}
		return nil, errors.New("offline group inspection requires --bridge-config <path>")
	}
	rawStore, err := r.openSQLStore(ctx)
	if err != nil {
		return nil, err
	}

	var (
		groups   []timeaccess.AccessGroup
		rules    []timeaccess.AccessRule
		badges   []timeaccess.BadgeDirectoryEntry
		sqlTerms []timeaccess.Terminal
		gErr     error
		rErr     error
		bErr     error
		tErr     error
		wg       sync.WaitGroup
	)
	runSafe := func(label string, errDst *error, fn func() error) {
		wg.Go(func() {
			defer func() {
				if rec := recover(); rec != nil {
					*errDst = fmt.Errorf("internal panic in %s: %v", label, rec)
				}
			}()
			*errDst = fn()
		})
	}
	runSafe("LoadAccessGroups", &gErr, func() error {
		var e error
		groups, e = rawStore.LoadAccessGroups(ctx)
		if e != nil {
			return fmt.Errorf("load access groups: %w", e)
		}
		return nil
	})
	runSafe("LoadAccessRules", &rErr, func() error {
		var e error
		rules, e = rawStore.LoadAccessRules(ctx)
		if e != nil {
			return fmt.Errorf("load access rules: %w", e)
		}
		return nil
	})
	runSafe("LoadBadgeDirectory", &bErr, func() error {
		var e error
		badges, e = rawStore.LoadBadgeDirectory(ctx)
		if e != nil {
			return fmt.Errorf("load badge directory: %w", e)
		}
		return nil
	})
	runSafe("loadSQLTerminals", &tErr, func() error {
		var e error
		sqlTerms, e = r.loadSQLTerminals(ctx)
		return e
	})
	wg.Wait()

	if gErr != nil {
		return nil, gErr
	}
	if rErr != nil {
		return nil, rErr
	}
	if bErr != nil {
		return nil, bErr
	}
	if tErr != nil {
		return nil, tErr
	}
	doors := control.BuildDoorMappings(cfg, sqlTerms)
	return control.BuildAccessGroups(groups, rules, badges, doors, cfg.AccessGroups, cfg.AccessRules), nil
}
