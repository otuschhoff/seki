package audit

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	defaultReadLimit = 100
	maxReadLimit     = 5000
	scanInitBufSize  = 4096
)

// ListFiles lists audit NDJSON files filtered by stream ("config", "terminal", or "" for both).
func (t *Trail) ListFiles(stream string) ([]FileInfo, error) {
	return ListFilesInDir(t.dir, stream)
}

// ListFilesInDir lists audit NDJSON files in dir without constructing a writer.
func ListFilesInDir(dir, stream string) ([]FileInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	stream = strings.ToLower(strings.TrimSpace(stream))
	out := make([]FileInfo, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() || de.Type()&os.ModeSymlink != 0 {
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
	return ReadConfigEntriesFromDir(t.dir, fileName, limit, terminal, badge, changeType)
}

// ReadConfigEntriesFromDir reads config audit entries from dir without constructing a Trail writer.
func ReadConfigEntriesFromDir(dir, fileName string, limit int, terminal, badge, changeType string) ([]ConfigEntry, error) {
	targets, err := resolveTargetsInDir(dir, StreamConfig, configPrefix, fileName)
	if err != nil {
		return nil, err
	}
	terminal = strings.ToLower(strings.TrimSpace(terminal))
	badge = strings.TrimLeft(strings.TrimSpace(badge), "0")
	changeType = strings.ToLower(strings.TrimSpace(changeType))

	return readAuditEntries(targets, fileName != "", clampLimit(limit), func(e ConfigEntry) bool {
		if terminal != "" &&
			!strings.Contains(strings.ToLower(e.TerminalID), terminal) &&
			!strings.Contains(strings.ToLower(e.TerminalName), terminal) &&
			!strings.EqualFold(e.Address, terminal) {
			return false
		}
		if badge != "" && strings.TrimLeft(e.Badge, "0") != badge {
			return false
		}
		if changeType != "" && !strings.EqualFold(e.ChangeType, changeType) {
			return false
		}
		return true
	})
}

// ReadTerminalEntries reads up to limit terminal-originated swipe/event audit entries matching filters.
func (t *Trail) ReadTerminalEntries(fileName string, limit int, terminal, badge, eventType string) ([]TerminalEntry, error) {
	return ReadTerminalEntriesFromDir(t.dir, fileName, limit, terminal, badge, eventType)
}

// ReadTerminalEntriesFromDir reads terminal audit entries from dir without constructing a Trail writer.
func ReadTerminalEntriesFromDir(dir, fileName string, limit int, terminal, badge, eventType string) ([]TerminalEntry, error) {
	targets, err := resolveTargetsInDir(dir, StreamTerminal, terminalPrefix, fileName)
	if err != nil {
		return nil, err
	}
	terminal = strings.ToLower(strings.TrimSpace(terminal))
	badge = strings.TrimLeft(strings.TrimSpace(badge), "0")
	eventType = strings.ToLower(strings.TrimSpace(eventType))

	return readAuditEntries(targets, fileName != "", clampLimit(limit), func(e TerminalEntry) bool {
		if terminal != "" &&
			!strings.Contains(strings.ToLower(e.TerminalID), terminal) &&
			!strings.Contains(strings.ToLower(e.TerminalIP), terminal) &&
			!strings.EqualFold(e.Address, terminal) {
			return false
		}
		if badge != "" && strings.TrimLeft(e.Badge, "0") != badge {
			return false
		}
		if eventType != "" && !strings.EqualFold(e.EventType, eventType) {
			return false
		}
		return true
	})
}

func readAuditEntries[T any](targets []string, singleFile bool, limit int, match func(T) bool) ([]T, error) {
	var out []T
	for _, path := range targets {
		f, err := os.Open(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		var fileEntries []T
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, scanInitBufSize), scanMaxLineSize)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var e T
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				continue
			}
			if !match(e) {
				continue
			}
			fileEntries = append(fileEntries, e)
		}
		scanErr := sc.Err()
		_ = f.Close()
		if scanErr != nil {
			return nil, fmt.Errorf("scan audit file %q: %w", filepath.Base(path), scanErr)
		}
		if singleFile {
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

func resolveTargetsInDir(dir, stream, prefix, fileName string) ([]string, error) {
	if fileName != "" {
		clean := filepath.Base(fileName)
		if clean != fileName || !strings.HasPrefix(clean, prefix) || !strings.HasSuffix(clean, fileSuffix) {
			return nil, fmt.Errorf("invalid %s audit file name %q", stream, fileName)
		}
		target := filepath.Join(dir, clean)
		if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing to read symlink %s audit file %q", stream, fileName)
		}
		return []string{target}, nil
	}
	files, err := ListFilesInDir(dir, stream)
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(files))
	for i := len(files) - 1; i >= 0; i-- {
		targets = append(targets, filepath.Join(dir, files[i].Name))
	}
	return targets, nil
}

func clampLimit(limit int) int {
	if limit <= 0 {
		return defaultReadLimit
	}
	if limit > maxReadLimit {
		return maxReadLimit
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
