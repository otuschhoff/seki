// Package audit maintains two independent, persistent, UTC-timestamped NDJSON
// audit trails separate from raw UDP I/O recordings:
//  1. Config/Authorization audit (`config-YYYY-MM-DD.ndjson`): badge authorizations
//     (Y0), revocations (Y1), access rules (>3p), clock/DST/mode/commit changes sent to terminals.
//  2. Terminal-originated event audit (`terminal-YYYY-MM-DD.ndjson`): time bookings,
//     access swipes, and status records originating from physical terminals.
package audit

import (
	"bufio"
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

const (
	// StreamConfig identifies the authorization/config change audit trail.
	StreamConfig = "config"
	// StreamTerminal identifies the terminal-originated swipe/event audit trail.
	StreamTerminal = "terminal"

	// DefaultMaxBytes is the default combined audit storage cap (512 MiB; 0 = unlimited).
	DefaultMaxBytes int64 = 512 << 20

	configPrefix    = "config-"
	terminalPrefix  = "terminal-"
	fileSuffix      = ".ndjson"
	dayLayout       = "2006-01-02"
	scanMaxLineSize = 256 * 1024
)

// ConfigEntry records one authorization or configuration change sent to a terminal.
type ConfigEntry struct {
	Timestamp    time.Time `json:"ts_utc"`
	TerminalID   string    `json:"terminal_id"`
	TerminalName string    `json:"terminal_name,omitempty"`
	Address      string    `json:"address"`
	Badge        string    `json:"badge,omitempty"`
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

// FileInfo describes one daily audit NDJSON file on disk.
type FileInfo struct {
	Stream     string    `json:"stream"`
	Name       string    `json:"name"`
	SizeBytes  int64     `json:"size_bytes"`
	ModifiedAt time.Time `json:"modified_at"`
}

// Status reports live runtime state and storage statistics for both audit streams.
type Status struct {
	ConfigEnabled   bool   `json:"config_enabled"`
	TerminalEnabled bool   `json:"terminal_enabled"`
	Dir             string `json:"dir"`
	MaxBytes        int64  `json:"max_bytes"`
	CurrentBytes    int64  `json:"current_bytes"`
	ConfigFiles     int    `json:"config_files"`
	TerminalFiles   int    `json:"terminal_files"`
	ConfigEntries   uint64 `json:"config_entries"`
	TerminalEntries uint64 `json:"terminal_entries"`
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

func (dw *dailyWriter) write(dir string, ts time.Time, line []byte) (string, error) {
	dw.mu.Lock()
	defer dw.mu.Unlock()
	day := ts.UTC().Format(dayLayout)
	if dw.file == nil || dw.day != day {
		if dw.file != nil {
			_ = dw.file.Close()
			dw.file = nil
		}
		if err := os.MkdirAll(dir, fsutil.DirPerm); err != nil {
			return "", err
		}
		name := dw.prefix + day + fileSuffix
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, fsutil.FilePerm)
		if err != nil {
			return "", err
		}
		dw.file = f
		dw.day = day
	}
	if _, err := dw.file.Write(line); err != nil {
		_ = dw.file.Close()
		dw.file = nil
		dw.day = ""
		return "", err
	}
	return dw.prefix + day + fileSuffix, nil
}

// Trail manages the persistent config-change and terminal-event audit streams.
type Trail struct {
	dir    string
	logger *slog.Logger

	configEnabled   atomic.Bool
	terminalEnabled atomic.Bool
	configCount     atomic.Uint64
	terminalCount   atomic.Uint64
	retiredFiles    atomic.Uint64

	cfgWriter  dailyWriter
	termWriter dailyWriter

	retMu    sync.Mutex
	maxBytes int64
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
		dir:        dir,
		logger:     logger.With("component", "audit-trail"),
		cfgWriter:  dailyWriter{prefix: configPrefix},
		termWriter: dailyWriter{prefix: terminalPrefix},
		maxBytes:   maxBytes,
	}
	t.configEnabled.Store(configEnabled)
	t.terminalEnabled.Store(terminalEnabled)
	if configEnabled || terminalEnabled {
		if err := os.MkdirAll(dir, fsutil.DirPerm); err != nil {
			return nil, fmt.Errorf("create audit dir %q: %w", dir, err)
		}
	}
	return t, nil
}

// SetConfigEnabled toggles authorization/config change auditing at runtime.
func (t *Trail) SetConfigEnabled(on bool) error {
	if on {
		if err := os.MkdirAll(t.dir, fsutil.DirPerm); err != nil {
			return fmt.Errorf("create audit dir %q: %w", t.dir, err)
		}
		t.configEnabled.Store(true)
		t.logger.Info("config/authorization audit trail enabled", "dir", t.dir)
		return nil
	}
	t.configEnabled.Store(false)
	_ = t.cfgWriter.close()
	t.logger.Info("config/authorization audit trail disabled")
	return nil
}

// SetTerminalEnabled toggles terminal-originated swipe/event auditing at runtime.
func (t *Trail) SetTerminalEnabled(on bool) error {
	if on {
		if err := os.MkdirAll(t.dir, fsutil.DirPerm); err != nil {
			return fmt.Errorf("create audit dir %q: %w", t.dir, err)
		}
		t.terminalEnabled.Store(true)
		t.logger.Info("terminal-event audit trail enabled", "dir", t.dir)
		return nil
	}
	t.terminalEnabled.Store(false)
	_ = t.termWriter.close()
	t.logger.Info("terminal-event audit trail disabled")
	return nil
}

// SetMaxBytes updates the combined audit storage cap (0 = unlimited) and immediately
// enforces retention if needed.
func (t *Trail) SetMaxBytes(maxBytes int64) error {
	if maxBytes < 0 {
		return errors.New("max_bytes must be >= 0")
	}
	t.retMu.Lock()
	t.maxBytes = maxBytes
	t.enforceRetentionLocked("", "")
	t.retMu.Unlock()
	t.logger.Info("audit trail max storage updated", "max_bytes", maxBytes)
	return nil
}

// Close closes open audit file handles.
func (t *Trail) Close() error {
	return errors.Join(t.cfgWriter.close(), t.termWriter.close())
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
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	activeFile, err := t.cfgWriter.write(t.dir, ev.Timestamp, raw)
	if err != nil {
		t.logger.Warn("failed writing config audit entry", "err", err)
		return
	}
	t.configCount.Add(1)
	t.maybeEnforceRetention(activeFile, "")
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
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	activeFile, err := t.termWriter.write(t.dir, ev.Timestamp, raw)
	if err != nil {
		t.logger.Warn("failed writing terminal audit entry", "err", err)
		return
	}
	t.terminalCount.Add(1)
	t.maybeEnforceRetention("", activeFile)
}

// Status returns live toggle state, file counts, and storage utilization.
func (t *Trail) Status() Status {
	files, _ := t.ListFiles("")
	var totalBytes int64
	var cfgFiles, termFiles int
	for _, f := range files {
		totalBytes += f.SizeBytes
		if f.Stream == StreamConfig {
			cfgFiles++
		} else if f.Stream == StreamTerminal {
			termFiles++
		}
	}
	t.retMu.Lock()
	maxB := t.maxBytes
	t.retMu.Unlock()
	return Status{
		ConfigEnabled:   t.configEnabled.Load(),
		TerminalEnabled: t.terminalEnabled.Load(),
		Dir:             t.dir,
		MaxBytes:        maxB,
		CurrentBytes:    totalBytes,
		ConfigFiles:     cfgFiles,
		TerminalFiles:   termFiles,
		ConfigEntries:   t.configCount.Load(),
		TerminalEntries: t.terminalCount.Load(),
		RetiredFiles:    t.retiredFiles.Load(),
	}
}

// ListFiles lists audit NDJSON files filtered by stream ("config", "terminal", or "" for both).
func (t *Trail) ListFiles(stream string) ([]FileInfo, error) {
	entries, err := os.ReadDir(t.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	stream = strings.ToLower(strings.TrimSpace(stream))
	out := make([]FileInfo, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !strings.HasSuffix(name, fileSuffix) {
			continue
		}
		var st string
		switch {
		case strings.HasPrefix(name, configPrefix):
			st = StreamConfig
		case strings.HasPrefix(name, terminalPrefix):
			st = StreamTerminal
		default:
			continue
		}
		if stream != "" && st != stream {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		out = append(out, FileInfo{
			Stream:     st,
			Name:       name,
			SizeBytes:  info.Size(),
			ModifiedAt: info.ModTime().UTC(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ReadConfigEntries reads up to limit authorization/config audit entries matching filters.
func (t *Trail) ReadConfigEntries(fileName string, limit int, terminal, badge, changeType string) ([]ConfigEntry, error) {
	targets, err := t.resolveTargets(StreamConfig, configPrefix, fileName)
	if err != nil {
		return nil, err
	}
	limit = clampLimit(limit)
	terminal = strings.ToLower(strings.TrimSpace(terminal))
	badge = strings.TrimLeft(strings.TrimSpace(badge), "0")
	changeType = strings.ToLower(strings.TrimSpace(changeType))

	var out []ConfigEntry
	for _, path := range targets {
		f, err := os.Open(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		var fileEntries []ConfigEntry
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 4096), scanMaxLineSize)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var e ConfigEntry
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				continue
			}
			if terminal != "" &&
				!strings.Contains(strings.ToLower(e.TerminalID), terminal) &&
				!strings.Contains(strings.ToLower(e.TerminalName), terminal) &&
				!strings.EqualFold(e.Address, terminal) {
				continue
			}
			if badge != "" && strings.TrimLeft(e.Badge, "0") != badge {
				continue
			}
			if changeType != "" && !strings.EqualFold(e.ChangeType, changeType) {
				continue
			}
			fileEntries = append(fileEntries, e)
		}
		_ = f.Close()
		if fileName != "" {
			if len(fileEntries) > limit {
				fileEntries = fileEntries[len(fileEntries)-limit:]
			}
			return fileEntries, nil
		}
		for i := len(fileEntries) - 1; i >= 0 && len(out) < limit; i-- {
			out = append(out, fileEntries[i])
		}
		if len(out) >= limit {
			break
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// ReadTerminalEntries reads up to limit terminal-originated swipe/event audit entries matching filters.
func (t *Trail) ReadTerminalEntries(fileName string, limit int, terminal, badge, eventType string) ([]TerminalEntry, error) {
	targets, err := t.resolveTargets(StreamTerminal, terminalPrefix, fileName)
	if err != nil {
		return nil, err
	}
	limit = clampLimit(limit)
	terminal = strings.ToLower(strings.TrimSpace(terminal))
	badge = strings.TrimLeft(strings.TrimSpace(badge), "0")
	eventType = strings.ToLower(strings.TrimSpace(eventType))

	var out []TerminalEntry
	for _, path := range targets {
		f, err := os.Open(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		var fileEntries []TerminalEntry
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 4096), scanMaxLineSize)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var e TerminalEntry
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				continue
			}
			if terminal != "" &&
				!strings.Contains(strings.ToLower(e.TerminalID), terminal) &&
				!strings.Contains(strings.ToLower(e.TerminalIP), terminal) &&
				!strings.EqualFold(e.Address, terminal) {
				continue
			}
			if badge != "" && strings.TrimLeft(e.Badge, "0") != badge {
				continue
			}
			if eventType != "" && !strings.EqualFold(e.EventType, eventType) {
				continue
			}
			fileEntries = append(fileEntries, e)
		}
		_ = f.Close()
		if fileName != "" {
			if len(fileEntries) > limit {
				fileEntries = fileEntries[len(fileEntries)-limit:]
			}
			return fileEntries, nil
		}
		for i := len(fileEntries) - 1; i >= 0 && len(out) < limit; i-- {
			out = append(out, fileEntries[i])
		}
		if len(out) >= limit {
			break
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

func (t *Trail) resolveTargets(stream, prefix, fileName string) ([]string, error) {
	if fileName != "" {
		clean := filepath.Base(fileName)
		if clean != fileName || !strings.HasPrefix(clean, prefix) || !strings.HasSuffix(clean, fileSuffix) {
			return nil, fmt.Errorf("invalid %s audit file name %q", stream, fileName)
		}
		return []string{filepath.Join(t.dir, clean)}, nil
	}
	files, err := t.ListFiles(stream)
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(files))
	for i := len(files) - 1; i >= 0; i-- {
		targets = append(targets, filepath.Join(t.dir, files[i].Name))
	}
	return targets, nil
}

func (t *Trail) maybeEnforceRetention(activeCfg, activeTerm string) {
	t.retMu.Lock()
	defer t.retMu.Unlock()
	if t.maxBytes <= 0 {
		return
	}
	t.enforceRetentionLocked(activeCfg, activeTerm)
}

func (t *Trail) enforceRetentionLocked(activeCfg, activeTerm string) {
	if t.maxBytes <= 0 {
		return
	}
	files, err := t.ListFiles("")
	if err != nil || len(files) <= 1 {
		return
	}
	// Sort oldest by ModifiedAt so oldest day across either stream retires first.
	sort.Slice(files, func(i, j int) bool {
		if !files[i].ModifiedAt.Equal(files[j].ModifiedAt) {
			return files[i].ModifiedAt.Before(files[j].ModifiedAt)
		}
		return files[i].Name < files[j].Name
	})
	var total int64
	for _, f := range files {
		total += f.SizeBytes
	}
	for _, f := range files {
		if total <= t.maxBytes {
			break
		}
		if f.Name == activeCfg || f.Name == activeTerm {
			continue
		}
		if err := os.Remove(filepath.Join(t.dir, f.Name)); err == nil {
			total -= f.SizeBytes
			t.retiredFiles.Add(1)
		}
	}
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return 100
	}
	if limit > 5000 {
		return 5000
	}
	return limit
}

// ParseOutboundCommand classifies a TermProto outbound command record (prefixed with
// 2-byte TermProto address + space) into (changeType, badge, details).
func ParseOutboundCommand(record string) (changeType, badge, details string) {
	body := strings.TrimSpace(record)
	if len(record) >= 3 {
		body = strings.TrimSpace(record[2:])
	}
	switch {
	case strings.HasPrefix(body, "Y0"):
		rest := body[2:]
		if len(rest) >= 5 {
			badge = rest[:5]
			if len(rest) >= 9 {
				details = fmt.Sprintf("seq=%s group=%s", rest[5:7], rest[7:9])
			} else if len(rest) > 5 {
				details = rest[5:]
			}
		} else {
			badge = rest
		}
		return "badge_authorize", badge, details
	case strings.HasPrefix(body, "Y1"):
		return "badge_revoke", strings.TrimSpace(body[2:]), ""
	case body == "Y9":
		return "master_commit", "", ""
	case strings.HasPrefix(body, ">3p"):
		return "access_rule", "", body[3:]
	case strings.HasPrefix(body, ">3E01"):
		return "dst_schedule", "", body[5:]
	case body == ">9":
		return "param_commit", "", ""
	case strings.HasPrefix(body, "U1"):
		return "clock_sync", "", body[2:]
	case body == "T0":
		return "operating_mode", "", "Online"
	case body == "T1":
		return "operating_mode", "", "Offline"
	case body == "T2":
		return "operating_mode", "", "Autonomous"
	case body == "T8":
		return "program_read", "", ""
	default:
		return "raw_command", "", body
	}
}

// ParseInboundRecord classifies a TermProto inbound DataEight record into
// (addr, eventType, code, badge).
func ParseInboundRecord(record string) (addr, eventType, code, badge string) {
	if len(record) >= 2 {
		addr = record[:2]
	}
	if len(record) < 5 {
		return addr, "other", "", ""
	}
	code = strings.TrimSpace(record[3:5])
	switch {
	case code == "A0" || code == "a0":
		eventType = "access_booking"
	case strings.HasPrefix(code, "B"):
		eventType = "time_booking"
	case strings.HasPrefix(code, "S") || strings.HasPrefix(code, "U"):
		eventType = "status"
	default:
		eventType = "other"
	}
	// Extract badge from standard 31+ char TimeAccess layout (cols 27..31, 0-based [26:31])
	// or 27-char hardware layout ("AN0A01YYMMDDHHMM00200100113", last 5 digits).
	if eventType == "time_booking" || eventType == "access_booking" {
		if len(record) >= 31 {
			badge = strings.TrimSpace(record[26:31])
		} else if len(record) >= 22 {
			badge = strings.TrimSpace(record[len(record)-5:])
		}
	}
	return addr, eventType, code, badge
}
