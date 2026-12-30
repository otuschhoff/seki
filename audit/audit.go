// Package audit maintains two independent, persistent, UTC-timestamped NDJSON
// audit trails separate from raw UDP I/O recordings:
//  1. Config/Authorization audit (`config-YYYY-MM-DD.ndjson`): badge authorizations
//     (Y0), revocations (Y1), access rules (>3p), clock/DST/mode/commit changes sent to terminals.
//  2. Terminal-originated event audit (`terminal-YYYY-MM-DD.ndjson`): time bookings,
//     access swipes, and status records originating from physical terminals.
package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/internal/fsutil"
)

const microsPerMilli = 1000.0

const (
	// StreamConfig identifies the authorization/config change audit trail.
	StreamConfig = "config"
	// StreamTerminal identifies the terminal-originated swipe/event audit trail.
	StreamTerminal = "terminal"
	// StreamSQL identifies the SQL query trace audit trail (sql-YYYY-MM-DD.ndjson).
	StreamSQL = "sql"
	// StreamBridge identifies the LegacyBridge interaction audit trail (bridge-YYYY-MM-DD.ndjson).
	StreamBridge = "bridge"

	// DefaultMaxBytes is the default combined audit storage cap (512 MiB; 0 = unlimited).
	DefaultMaxBytes int64 = 512 << 20

	configPrefix     = "config-"
	terminalPrefix   = "terminal-"
	sqlPrefix        = "sql-"
	bridgePrefix     = "bridge-"
	fileSuffix       = ".ndjson"
	dayLayout        = "2006-01-02"
	scanMaxLineSize  = 256 * 1024
	maxBridgePayload = 2048
)

// ConfigEntry records one authorization or configuration change sent to a terminal
// or applied by an administrator via control IPC.
type ConfigEntry struct {
	Timestamp    time.Time `json:"ts_utc"`
	TerminalID   string    `json:"terminal_id"`
	TerminalName string    `json:"terminal_name,omitempty"`
	Address      string    `json:"address"`
	Badge        string    `json:"badge,omitempty"`
	Actor        string    `json:"actor,omitempty"`
	ChangeType   string    `json:"change_type"`
	Details      string    `json:"details,omitempty"`
	AckStatus    string    `json:"ack_status"`
	Error        string    `json:"error,omitempty"`
}

// TerminalEntry records one swipe, timelog, or event originating from a terminal.
type TerminalEntry struct {
	Timestamp  time.Time `json:"ts_utc"`
	TerminalID string    `json:"terminal_id"`
	TerminalIP string    `json:"terminal_ip,omitempty"`
	Address    string    `json:"address"`
	Badge      string    `json:"badge,omitempty"`
	EventType  string    `json:"event_type"`
	Code       string    `json:"code,omitempty"`
	Seq        uint16    `json:"seq"`
	Raw        string    `json:"raw,omitempty"`
}

// SQLEntry records one parameterized SQL statement executed against the TimeAccess database.
type SQLEntry struct {
	Timestamp  time.Time `json:"ts_utc"`
	Op         string    `json:"op"`
	Query      string    `json:"query"`
	DurationMs float64   `json:"duration_ms"`
	Rows       int64     `json:"rows"`
	Error      string    `json:"error,omitempty"`
}

// BridgeEntry records one interaction with an external LegacyBridge service
// (Helper XML TCP :3001 command, TCP :3005 booking push/ACK, or local staging file parse).
type BridgeEntry struct {
	Timestamp  time.Time `json:"ts_utc"`
	Channel    string    `json:"channel"`
	Direction  string    `json:"dir"`
	Peer       string    `json:"peer,omitempty"`
	Command    string    `json:"command"`
	Status     string    `json:"status"`
	DurationMs float64   `json:"duration_ms,omitempty"`
	File       string    `json:"file,omitempty"`
	Records    int       `json:"records,omitempty"`
	Payload    string    `json:"payload,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// FileInfo describes one daily audit NDJSON file on disk.
type FileInfo struct {
	Stream     string    `json:"stream"`
	Name       string    `json:"name"`
	SizeBytes  int64     `json:"size_bytes"`
	ModifiedAt time.Time `json:"modified_at"`
}

// Status reports live runtime state and storage statistics for all audit streams.
type Status struct {
	ConfigEnabled   bool   `json:"config_enabled"`
	TerminalEnabled bool   `json:"terminal_enabled"`
	SQLEnabled      bool   `json:"sql_enabled"`
	BridgeEnabled   bool   `json:"bridge_enabled"`
	Dir             string `json:"dir"`
	MaxBytes        int64  `json:"max_bytes"`
	CurrentBytes    int64  `json:"current_bytes"`
	ConfigFiles     int    `json:"config_files"`
	TerminalFiles   int    `json:"terminal_files"`
	SQLFiles        int    `json:"sql_files"`
	BridgeFiles     int    `json:"bridge_files"`
	ConfigEntries   uint64 `json:"config_entries"`
	TerminalEntries uint64 `json:"terminal_entries"`
	SQLEntries      uint64 `json:"sql_entries"`
	BridgeEntries   uint64 `json:"bridge_entries"`
	RetiredFiles    uint64 `json:"retired_files"`
}

type dailyWriter struct {
	mu     sync.Mutex
	day    string
	file   *os.File
	prefix string
}

func (dw *dailyWriter) close() error {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if dw.file != nil {
		err := dw.file.Close()
		dw.file = nil
		dw.day = ""
		return err
	}
	return nil
}

func (dw *dailyWriter) activeFileName() string {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	if dw.file == nil || dw.day == "" {
		return ""
	}
	return dw.prefix + dw.day + fileSuffix
}

func (dw *dailyWriter) write(dir string, ts time.Time, line []byte) (bool, error) {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	day := ts.UTC().Format(dayLayout)
	rotated := false
	if dw.file == nil || dw.day != day {
		if dw.file != nil {
			_ = dw.file.Close()
			dw.file = nil
		}
		if err := os.MkdirAll(dir, fsutil.DirPerm); err != nil {
			return false, fmt.Errorf("create audit dir %q: %w", dir, err)
		}
		fname := dw.prefix + day + fileSuffix
		//nolint:gosec // G302: fsutil.FilePerm (0640) allows group-readable operational access for sekictl
		f, err := os.OpenFile(filepath.Join(dir, fname), os.O_CREATE|os.O_WRONLY|os.O_APPEND, fsutil.FilePerm)
		if err != nil {
			return false, fmt.Errorf("open audit file %q: %w", fname, err)
		}
		dw.file = f
		dw.day = day
		rotated = true
	}
	if _, err := dw.file.Write(line); err != nil {
		_ = dw.file.Close()
		dw.file = nil
		dw.day = ""
		return rotated, fmt.Errorf("write audit line: %w", err)
	}
	return rotated, nil
}

// Trail manages the persistent config-change, terminal-event, SQL query, and bridge audit streams.
type Trail struct {
	dir    string
	logger *slog.Logger

	configEnabled   atomic.Bool
	terminalEnabled atomic.Bool
	sqlEnabled      atomic.Bool
	bridgeEnabled   atomic.Bool
	configCount     atomic.Uint64
	terminalCount   atomic.Uint64
	sqlCount        atomic.Uint64
	bridgeCount     atomic.Uint64
	retiredFiles    atomic.Uint64

	cfgWriter    dailyWriter
	termWriter   dailyWriter
	sqlWriter    dailyWriter
	bridgeWriter dailyWriter
	bufPool      sync.Pool

	retMu           sync.Mutex
	maxBytes        int64
	currentBytes    int64
	cfgFileCount    int
	termFileCount   int
	sqlFileCount    int
	bridgeFileCount int
}

// New creates an audit Trail storing daily NDJSON files in dir.
func New(dir string, configEnabled, terminalEnabled bool, maxBytes int64, logger *slog.Logger) (*Trail, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("audit: dir is required")
	}
	if maxBytes < 0 {
		return nil, errors.New("audit: max_bytes must be >= 0")
	}
	if logger == nil {
		logger = slog.Default()
	}
	t := &Trail{
		dir:          dir,
		logger:       logger.With("component", "audit-trail"),
		cfgWriter:    dailyWriter{prefix: configPrefix},
		termWriter:   dailyWriter{prefix: terminalPrefix},
		sqlWriter:    dailyWriter{prefix: sqlPrefix},
		bridgeWriter: dailyWriter{prefix: bridgePrefix},
		bufPool: sync.Pool{
			New: func() any {
				return bytes.NewBuffer(make([]byte, 0, initAuditBufCap))
			},
		},
		maxBytes: maxBytes,
	}
	t.configEnabled.Store(configEnabled)
	t.terminalEnabled.Store(terminalEnabled)
	if configEnabled || terminalEnabled {
		if err := os.MkdirAll(dir, fsutil.DirPerm); err != nil {
			return nil, fmt.Errorf("create audit dir %q: %w", dir, err)
		}
	}
	t.syncUsageLocked()
	return t, nil
}

// SetConfigEnabled toggles authorization/config change auditing at runtime.
func (t *Trail) SetConfigEnabled(on bool) error {
	return t.setStreamEnabled(StreamConfig, &t.configEnabled, &t.cfgWriter, "config/authorization", on)
}

// SetTerminalEnabled toggles terminal-originated swipe/event auditing at runtime.
func (t *Trail) SetTerminalEnabled(on bool) error {
	return t.setStreamEnabled(StreamTerminal, &t.terminalEnabled, &t.termWriter, "terminal-event", on)
}

// SetSQLEnabled toggles SQL query tracing to sql-YYYY-MM-DD.ndjson at runtime.
func (t *Trail) SetSQLEnabled(on bool) error {
	return t.setStreamEnabled(StreamSQL, &t.sqlEnabled, &t.sqlWriter, "sql-query", on)
}

// SQLEnabled reports whether persistent SQL query tracing is currently active.
func (t *Trail) SQLEnabled() bool {
	return t != nil && t.sqlEnabled.Load()
}

// SetBridgeEnabled toggles LegacyBridge interaction auditing (bridge-YYYY-MM-DD.ndjson) at runtime.
func (t *Trail) SetBridgeEnabled(on bool) error {
	return t.setStreamEnabled(StreamBridge, &t.bridgeEnabled, &t.bridgeWriter, "bridge-interaction", on)
}

// BridgeEnabled reports whether persistent LegacyBridge interaction auditing is currently active.
func (t *Trail) BridgeEnabled() bool {
	return t != nil && t.bridgeEnabled.Load()
}

func (t *Trail) setStreamEnabled(stream string, flag *atomic.Bool, writer *dailyWriter, label string, on bool) error {
	if on {
		if err := os.MkdirAll(t.dir, fsutil.DirPerm); err != nil {
			return fmt.Errorf("create audit dir %q: %w", t.dir, err)
		}
		flag.Store(true)
		t.logger.Info(label+" audit trail enabled", "stream", stream, "dir", t.dir)
		return nil
	}
	flag.Store(false)
	if err := writer.close(); err != nil {
		t.logger.Warn("failed closing audit file on disable", "stream", stream, "err", err)
	}
	t.logger.Info(label+" audit trail disabled", "stream", stream)
	return nil
}

// SetMaxBytes updates the combined audit storage cap (0 = unlimited) and immediately
// enforces retention if needed without unlinking currently open daily files.
func (t *Trail) SetMaxBytes(maxBytes int64) error {
	if maxBytes < 0 {
		return errors.New("max_bytes must be >= 0")
	}
	t.retMu.Lock()
	t.maxBytes = maxBytes
	t.enforceRetentionLocked(t.activeFiles())
	t.retMu.Unlock()
	t.logger.Info("audit trail max storage updated", "max_bytes", maxBytes)
	return nil
}

// Close closes open audit file handles.
func (t *Trail) Close() error {
	return errors.Join(t.cfgWriter.close(), t.termWriter.close(), t.sqlWriter.close(), t.bridgeWriter.close())
}

func (t *Trail) activeFiles() [4]string {
	return [4]string{
		t.cfgWriter.activeFileName(),
		t.termWriter.activeFileName(),
		t.sqlWriter.activeFileName(),
		t.bridgeWriter.activeFileName(),
	}
}

const (
	initAuditBufCap      = 256
	maxPooledAuditBufCap = 8 * 1024
)

func (t *Trail) encodeAuditLine(ev any) ([]byte, func(), error) {
	buf, ok := t.bufPool.Get().(*bytes.Buffer)
	if !ok {
		buf = bytes.NewBuffer(make([]byte, 0, initAuditBufCap))
	}
	buf.Reset()
	if err := json.NewEncoder(buf).Encode(ev); err != nil {
		if buf.Cap() <= maxPooledAuditBufCap {
			t.bufPool.Put(buf)
		}
		return nil, func() {}, fmt.Errorf("encode audit entry: %w", err)
	}
	release := func() {
		if buf.Cap() <= maxPooledAuditBufCap {
			t.bufPool.Put(buf)
		}
	}
	return buf.Bytes(), release, nil
}

// RecordConfigChange parses and persists an outbound TermProto terminal command
// when config auditing is enabled. Fast-path returns immediately when disabled.
func (t *Trail) RecordConfigChange(terminalID, terminalName, addr, record, ackStatus string, sendErr error) {
	if !t.configEnabled.Load() {
		return
	}
	changeType, badge, details := ParseOutboundCommand(record)
	ev := ConfigEntry{
		Timestamp:    time.Now().UTC(),
		TerminalID:   terminalID,
		TerminalName: terminalName,
		Address:      addr,
		Badge:        badge,
		ChangeType:   changeType,
		Details:      details,
		AckStatus:    ackStatus,
	}
	if sendErr != nil {
		ev.Error = sendErr.Error()
	}
	t.writeConfigEntry(ev)
}

// RecordAdminAction persists an administrator-initiated control-plane action
// (such as config CRUD, terminal reset, or SQL sync) in the config audit stream
// when config auditing is enabled.
func (t *Trail) RecordAdminAction(actor, changeType, targetID, details string, actionErr error) {
	if t == nil || !t.configEnabled.Load() {
		return
	}
	ackStatus := "ok"
	if actionErr != nil {
		ackStatus = "error"
	}
	ev := ConfigEntry{
		Timestamp:  time.Now().UTC(),
		TerminalID: strings.TrimSpace(targetID),
		Actor:      strings.TrimSpace(actor),
		ChangeType: strings.TrimSpace(changeType),
		Details:    strings.TrimSpace(details),
		AckStatus:  ackStatus,
	}
	if actionErr != nil {
		ev.Error = actionErr.Error()
	}
	t.writeConfigEntry(ev)
}

func (t *Trail) writeConfigEntry(ev ConfigEntry) {
	raw, release, err := t.encodeAuditLine(ev)
	if err != nil {
		return
	}
	defer release()
	rotated, err := t.cfgWriter.write(t.dir, ev.Timestamp, raw)
	if err != nil {
		t.logger.Warn("failed writing config audit entry", "err", err)
		return
	}
	t.configCount.Add(1)
	if rotated {
		t.onRotate()
	} else {
		t.addBytes(int64(len(raw)))
	}
}

// RecordBridgeEvent persists one LegacyBridge interaction (Helper XML :3001 command,
// TCP :3005 booking push/ACK, or local staging file parse) to bridge-YYYY-MM-DD.ndjson
// when bridge auditing is enabled. Fast-path returns immediately when disabled.
func (t *Trail) RecordBridgeEvent(channel, dir, peer, command, status string, dur time.Duration, file string, records int, payload string, opErr error) {
	if t == nil || !t.bridgeEnabled.Load() {
		return
	}
	cleanPayload := collapseWhitespace(payload)
	if len(cleanPayload) > maxBridgePayload {
		cleanPayload = cleanPayload[:maxBridgePayload] + "..."
	}
	ev := BridgeEntry{
		Timestamp:  time.Now().UTC(),
		Channel:    strings.TrimSpace(channel),
		Direction:  strings.TrimSpace(dir),
		Peer:       strings.TrimSpace(peer),
		Command:    strings.TrimSpace(command),
		Status:     strings.TrimSpace(status),
		DurationMs: float64(dur.Microseconds()) / microsPerMilli,
		File:       strings.TrimSpace(file),
		Records:    records,
		Payload:    cleanPayload,
	}
	if opErr != nil {
		ev.Error = strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(opErr.Error()))
	}
	raw, release, err := t.encodeAuditLine(ev)
	if err != nil {
		return
	}
	defer release()
	rotated, err := t.bridgeWriter.write(t.dir, ev.Timestamp, raw)
	if err != nil {
		t.logger.Warn("failed writing bridge audit entry", "err", err)
		return
	}
	t.bridgeCount.Add(1)
	if rotated {
		t.onRotate()
	} else {
		t.addBytes(int64(len(raw)))
	}
}

// RecordSQLQuery persists a parameterized SQL query trace entry to sql-YYYY-MM-DD.ndjson
// when SQL auditing is enabled. Fast-path returns immediately when disabled.
func (t *Trail) RecordSQLQuery(op, query string, dur time.Duration, rows int64, queryErr error) {
	if t == nil || !t.sqlEnabled.Load() {
		return
	}
	ev := SQLEntry{
		Timestamp:  time.Now().UTC(),
		Op:         strings.TrimSpace(op),
		Query:      collapseWhitespace(query),
		DurationMs: float64(dur.Microseconds()) / microsPerMilli,
		Rows:       rows,
	}
	if queryErr != nil {
		ev.Error = strings.NewReplacer("\r", " ", "\n", " ").Replace(strings.TrimSpace(queryErr.Error()))
	}
	raw, release, err := t.encodeAuditLine(ev)
	if err != nil {
		return
	}
	defer release()
	rotated, err := t.sqlWriter.write(t.dir, ev.Timestamp, raw)
	if err != nil {
		t.logger.Warn("failed writing SQL audit entry", "err", err)
		return
	}
	t.sqlCount.Add(1)
	if rotated {
		t.onRotate()
	} else {
		t.addBytes(int64(len(raw)))
	}
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// RecordTerminalEvent parses and persists an inbound terminal-originated swipe/event
// when terminal auditing is enabled. Fast-path returns immediately when disabled.
func (t *Trail) RecordTerminalEvent(ts time.Time, terminalID, terminalIP string, seq uint16, record string) {
	if !t.terminalEnabled.Load() {
		return
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	} else {
		ts = ts.UTC()
	}
	addr, eventType, code, badge := ParseInboundRecord(record)
	ev := TerminalEntry{
		Timestamp:  ts,
		TerminalID: terminalID,
		TerminalIP: terminalIP,
		Address:    addr,
		Badge:      badge,
		EventType:  eventType,
		Code:       code,
		Seq:        seq,
		Raw:        record,
	}
	raw, release, err := t.encodeAuditLine(ev)
	if err != nil {
		return
	}
	defer release()
	rotated, err := t.termWriter.write(t.dir, ev.Timestamp, raw)
	if err != nil {
		t.logger.Warn("failed writing terminal audit entry", "err", err)
		return
	}
	t.terminalCount.Add(1)
	if rotated {
		t.onRotate()
	} else {
		t.addBytes(int64(len(raw)))
	}
}

// Status returns live toggle state, file counts, and storage utilization in O(1) time.
func (t *Trail) Status() Status {
	t.retMu.Lock()
	maxB := t.maxBytes
	totalBytes := t.currentBytes
	cfgFiles := t.cfgFileCount
	termFiles := t.termFileCount
	sqlFiles := t.sqlFileCount
	bridgeFiles := t.bridgeFileCount
	t.retMu.Unlock()
	return Status{
		ConfigEnabled:   t.configEnabled.Load(),
		TerminalEnabled: t.terminalEnabled.Load(),
		SQLEnabled:      t.sqlEnabled.Load(),
		BridgeEnabled:   t.bridgeEnabled.Load(),
		Dir:             t.dir,
		MaxBytes:        maxB,
		CurrentBytes:    totalBytes,
		ConfigFiles:     cfgFiles,
		TerminalFiles:   termFiles,
		SQLFiles:        sqlFiles,
		BridgeFiles:     bridgeFiles,
		ConfigEntries:   t.configCount.Load(),
		TerminalEntries: t.terminalCount.Load(),
		SQLEntries:      t.sqlCount.Load(),
		BridgeEntries:   t.bridgeCount.Load(),
		RetiredFiles:    t.retiredFiles.Load(),
	}
}

func (t *Trail) addBytes(n int64) {
	t.retMu.Lock()
	t.currentBytes += n
	t.retMu.Unlock()
}

func (t *Trail) onRotate() {
	active := t.activeFiles()
	t.retMu.Lock()
	defer t.retMu.Unlock()
	if t.maxBytes > 0 {
		t.enforceRetentionLocked(active)
		return
	}
	t.syncUsageLocked()
}

func (t *Trail) syncUsageLocked() {
	files, err := ListFilesInDir(t.dir, "")
	if err != nil {
		return
	}
	t.currentBytes, t.cfgFileCount, t.termFileCount, t.sqlFileCount, t.bridgeFileCount = tallyAuditFiles(files)
}

func tallyAuditFiles(files []FileInfo) (int64, int, int, int, int) {
	var total int64
	var cfgFiles, termFiles, sqlFiles, bridgeFiles int
	for _, f := range files {
		total += f.SizeBytes
		switch f.Stream {
		case StreamConfig:
			cfgFiles++
		case StreamTerminal:
			termFiles++
		case StreamSQL:
			sqlFiles++
		case StreamBridge:
			bridgeFiles++
		}
	}
	return total, cfgFiles, termFiles, sqlFiles, bridgeFiles
}

func isActiveAuditFile(name string, active [4]string) bool {
	for _, a := range active {
		if a != "" && name == a {
			return true
		}
	}
	return false
}

func (t *Trail) enforceRetentionLocked(active [4]string) {
	files, err := ListFilesInDir(t.dir, "")
	if err != nil {
		return
	}
	// Sort oldest by ModifiedAt so oldest day across any stream retires first.
	sort.Slice(files, func(i, j int) bool {
		if !files[i].ModifiedAt.Equal(files[j].ModifiedAt) {
			return files[i].ModifiedAt.Before(files[j].ModifiedAt)
		}
		return files[i].Name < files[j].Name
	})
	total, cfgFiles, termFiles, sqlFiles, bridgeFiles := tallyAuditFiles(files)
	if t.maxBytes <= 0 || len(files) <= 1 {
		t.currentBytes, t.cfgFileCount, t.termFileCount, t.sqlFileCount, t.bridgeFileCount = total, cfgFiles, termFiles, sqlFiles, bridgeFiles
		return
	}
	for _, f := range files {
		if total <= t.maxBytes {
			break
		}
		if isActiveAuditFile(f.Name, active) {
			continue
		}
		if err := os.Remove(filepath.Join(t.dir, f.Name)); err != nil {
			continue
		}
		total -= f.SizeBytes
		switch f.Stream {
		case StreamConfig:
			cfgFiles--
		case StreamTerminal:
			termFiles--
		case StreamSQL:
			sqlFiles--
		case StreamBridge:
			bridgeFiles--
		}
		t.retiredFiles.Add(1)
	}
	t.currentBytes, t.cfgFileCount, t.termFileCount, t.sqlFileCount, t.bridgeFileCount = total, cfgFiles, termFiles, sqlFiles, bridgeFiles
}
