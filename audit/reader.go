package audit

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/otuschhoff/seki/termproto"
)

const (
	defaultReadLimit        = 100
	maxReadLimit            = 5000
	scanInitBufSize         = 4096
	minInboundRecordLen     = 5
	shortBookingMinLen      = 22
	bookingBadgeWidth       = 5
	y0SevenDigitMinLen      = 12 // 7-digit badge + 3-char header + 2-digit group (e.g. "000011300410...")
	y0SevenDigitBadgeLen    = 7
	y0CompactSeqStart       = 5
	y0CompactSeqEnd         = 7
	y0CompactGroupEnd       = 9
	changeTypeOperatingMode = "operating_mode"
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
		return nil, fmt.Errorf("read audit dir %q: %w", dir, err)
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
		case strings.HasPrefix(name, sqlPrefix):
			st = StreamSQL
		case strings.HasPrefix(name, bridgePrefix):
			st = StreamBridge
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
	return readFilteredEntries(dir, StreamConfig, configPrefix, fileName, limit, terminal, badge, changeType,
		func(e ConfigEntry) (string, string, string, string, string) {
			return e.TerminalID, e.TerminalName, e.Address, e.Badge, e.ChangeType
		},
	)
}

// ReadTerminalEntries reads up to limit terminal-originated swipe/event audit entries matching filters.
func (t *Trail) ReadTerminalEntries(fileName string, limit int, terminal, badge, eventType string) ([]TerminalEntry, error) {
	return ReadTerminalEntriesFromDir(t.dir, fileName, limit, terminal, badge, eventType)
}

// ReadTerminalEntriesFromDir reads terminal audit entries from dir without constructing a Trail writer.
func ReadTerminalEntriesFromDir(dir, fileName string, limit int, terminal, badge, eventType string) ([]TerminalEntry, error) {
	return readFilteredEntries(dir, StreamTerminal, terminalPrefix, fileName, limit, terminal, badge, eventType,
		func(e TerminalEntry) (string, string, string, string, string) {
			return e.TerminalID, e.TerminalIP, e.Address, e.Badge, e.EventType
		},
	)
}

// ReadSQLEntries reads up to limit SQL query audit entries matching opFilter and errorsOnly.
func (t *Trail) ReadSQLEntries(fileName string, limit int, opFilter string, errorsOnly bool) ([]SQLEntry, error) {
	return ReadSQLEntriesFromDir(t.dir, fileName, limit, opFilter, errorsOnly)
}

// ReadSQLEntriesFromDir reads SQL query audit entries from dir without constructing a Trail writer.
func ReadSQLEntriesFromDir(dir, fileName string, limit int, opFilter string, errorsOnly bool) ([]SQLEntry, error) {
	targets, err := resolveTargetsInDir(dir, StreamSQL, sqlPrefix, fileName)
	if err != nil {
		return nil, err
	}
	wantOp := strings.ToLower(strings.TrimSpace(opFilter))
	return readAuditEntries(dir, targets, fileName != "", clampLimit(limit), func(e SQLEntry) bool {
		if wantOp != "" && !strings.Contains(strings.ToLower(e.Op), wantOp) {
			return false
		}
		if errorsOnly && strings.TrimSpace(e.Error) == "" {
			return false
		}
		return true
	})
}

// ReadBridgeEntries reads up to limit LegacyBridge audit entries matching channelFilter and errorsOnly.
func (t *Trail) ReadBridgeEntries(fileName string, limit int, channelFilter string, errorsOnly bool) ([]BridgeEntry, error) {
	return ReadBridgeEntriesFromDir(t.dir, fileName, limit, channelFilter, errorsOnly)
}

// ReadBridgeEntriesFromDir reads LegacyBridge audit entries from dir without constructing a Trail writer.
func ReadBridgeEntriesFromDir(dir, fileName string, limit int, channelFilter string, errorsOnly bool) ([]BridgeEntry, error) {
	targets, err := resolveTargetsInDir(dir, StreamBridge, bridgePrefix, fileName)
	if err != nil {
		return nil, err
	}
	wantCh := strings.ToLower(strings.TrimSpace(channelFilter))
	return readAuditEntries(dir, targets, fileName != "", clampLimit(limit), func(e BridgeEntry) bool {
		if wantCh != "" && !strings.Contains(strings.ToLower(e.Channel), wantCh) {
			return false
		}
		if errorsOnly && strings.TrimSpace(e.Error) == "" && !strings.EqualFold(e.Status, "NACK") && !strings.EqualFold(e.Status, "REJECTED") {
			return false
		}
		return true
	})
}

func readFilteredEntries[T any](
	dir, stream, prefix, fileName string,
	limit int,
	terminal, badge, kindFilter string,
	extract func(T) (string, string, string, string, string),
) ([]T, error) {
	targets, err := resolveTargetsInDir(dir, stream, prefix, fileName)
	if err != nil {
		return nil, err
	}
	terminal = strings.ToLower(strings.TrimSpace(terminal))
	badge = strings.TrimLeft(strings.TrimSpace(badge), "0")
	kindFilter = strings.ToLower(strings.TrimSpace(kindFilter))

	return readAuditEntries(dir, targets, fileName != "", clampLimit(limit), func(e T) bool {
		termID, termSecondary, addr, bdg, kind := extract(e)
		if terminal != "" &&
			!strings.Contains(strings.ToLower(termID), terminal) &&
			!strings.Contains(strings.ToLower(termSecondary), terminal) &&
			!strings.EqualFold(addr, terminal) {
			return false
		}
		if badge != "" && strings.TrimLeft(bdg, "0") != badge {
			return false
		}
		if kindFilter != "" && !strings.EqualFold(kind, kindFilter) {
			return false
		}
		return true
	})
}

// readAuditEntries reads matching NDJSON audit entries from targets contained inside dir
// via kernel-enforced [os.OpenRoot] (eliminating TOCTOU symlink and path-traversal races).
func readAuditEntries[T any](dir string, targets []string, singleFile bool, limit int, match func(T) bool) ([]T, error) {
	if len(targets) == 0 {
		return make([]T, 0), nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return make([]T, 0), nil
		}
		return nil, fmt.Errorf("open audit dir %q: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	out := make([]T, 0)
	for _, name := range targets {
		fileEntries, err := readAuditFile(root, name, match)
		if err != nil {
			return nil, err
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
	slices.Reverse(out)
	return out, nil
}

func readAuditFile[T any](root *os.Root, name string, match func(T) bool) ([]T, error) {
	f, err := root.Open(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return make([]T, 0), nil
		}
		return nil, fmt.Errorf("open audit file %q: %w", name, err)
	}
	defer func() { _ = f.Close() }()

	fileEntries := make([]T, 0)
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
		if match(e) {
			fileEntries = append(fileEntries, e)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan audit file %q: %w", name, err)
	}
	return fileEntries, nil
}

func resolveTargetsInDir(dir, stream, prefix, fileName string) ([]string, error) {
	if fileName != "" {
		clean := filepath.Base(fileName)
		if clean != fileName || !strings.HasPrefix(clean, prefix) || !strings.HasSuffix(clean, fileSuffix) {
			return nil, fmt.Errorf("invalid %s audit file name %q", stream, fileName)
		}
		if info, err := os.Lstat(filepath.Join(dir, clean)); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing to read symlink %s audit file %q", stream, fileName)
		}
		return []string{clean}, nil
	}
	files, err := ListFilesInDir(dir, stream)
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(files))
	for _, fi := range slices.Backward(files) {
		targets = append(targets, fi.Name)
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
// Supports both 7-digit production SEND.REC Y0 records ("Y0<badge:7>004<group:2>...")
// and compact 5-digit Y0 records ("Y0<badge:5><seq:2><group:2>").
func ParseOutboundCommand(record string) (string, string, string) {
	body := strings.TrimSpace(record)
	if len(record) >= termproto.AddrLen+1 {
		body = strings.TrimSpace(record[termproto.AddrLen:])
	}
	switch {
	case strings.HasPrefix(body, "Y0"):
		badge, details := parseY0Payload(body[2:])
		return "badge_authorize", badge, details
	case strings.HasPrefix(body, "Y1"):
		return "badge_revoke", strings.TrimSpace(body[2:]), ""
	case body == "Y9":
		return "master_commit", "", ""
	case strings.HasPrefix(body, ">3p"):
		return "access_rule", "", body[3:]
	case strings.HasPrefix(body, ">3lk"):
		return "reader_label", "", body[4:]
	case strings.HasPrefix(body, ">3L"):
		return "reader_list", "", body[3:]
	case strings.HasPrefix(body, ">3E01"):
		return "dst_schedule", "", body[5:]
	case strings.HasPrefix(body, ">8E01"):
		return "dst_read", "", body[5:]
	case body == ">9":
		return "param_commit", "", ""
	case body == "-00":
		return "buffer_reset", "", ""
	case strings.HasPrefix(body, "U1"):
		return "clock_sync", "", body[2:]
	case body == "T0":
		return changeTypeOperatingMode, "", "Online"
	case body == "T1":
		return changeTypeOperatingMode, "", "Offline"
	case body == "T2":
		return changeTypeOperatingMode, "", "Autonomous"
	case body == "T8":
		return "program_read", "", ""
	default:
		return "raw_command", "", body
	}
}

func parseY0Payload(rest string) (string, string) {
	// Production 7-digit Y0 layout: <badge:7><flag:2>4<group:2><mask...>
	// (e.g. "000011300410FFFFFFFF00..." or "000011301400FFFF00...").
	if len(rest) >= y0SevenDigitMinLen && rest[9] == '4' {
		return rest[:y0SevenDigitBadgeLen], fmt.Sprintf("flags=%s group=%s", rest[7:10], rest[10:12])
	}
	// Compact 5-digit Y0 layout: <badge:5><seq:2><group:2>.
	if len(rest) >= bookingBadgeWidth {
		badge := rest[:bookingBadgeWidth]
		if len(rest) >= y0CompactGroupEnd {
			return badge, fmt.Sprintf("seq=%s group=%s", rest[y0CompactSeqStart:y0CompactSeqEnd], rest[y0CompactSeqEnd:y0CompactGroupEnd])
		}
		if len(rest) > bookingBadgeWidth {
			return badge, rest[bookingBadgeWidth:]
		}
		return badge, ""
	}
	return rest, ""
}

// ParseInboundRecord classifies a TermProto inbound DataEight record into
// (addr, eventType, code, badge).
func ParseInboundRecord(record string) (string, string, string, string) {
	var addr string
	if len(record) >= termproto.AddrLen {
		addr = record[:termproto.AddrLen]
	}
	if len(record) < minInboundRecordLen {
		return addr, "other", "", ""
	}
	code := strings.TrimSpace(record[3:5])
	var eventType string
	switch {
	case code == "A0" || code == "a0":
		eventType = "access_booking"
	case strings.HasPrefix(code, "B"):
		eventType = "time_booking"
	case code == "b0":
		eventType = "door_feedback"
	case strings.HasPrefix(code, "S") || strings.HasPrefix(code, "s") ||
		strings.HasPrefix(code, "U") || strings.HasPrefix(code, ">"):
		eventType = "status"
	default:
		eventType = "other"
	}
	// Extract the trailing 5-digit badge after trimming trailing spaces/CRLF/NUL,
	// matching 30-byte live DataEight frames, 31-byte space-padded archive lines,
	// and shorter 22..29-byte hardware layouts without truncating 5-digit badges.
	var badge string
	if eventType == "time_booking" || eventType == "access_booking" || eventType == "door_feedback" {
		trimmed := strings.TrimRight(record, " \r\n\x00")
		if len(trimmed) >= shortBookingMinLen {
			badge = strings.TrimSpace(trimmed[len(trimmed)-bookingBadgeWidth:])
		}
	}
	return addr, eventType, code, badge
}
