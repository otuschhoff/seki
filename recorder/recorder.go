// Package recorder implements rotating, storage-bounded raw TermProto UDP I/O
// recording for post-mortem debugging and byte-for-byte replay for offline protocol verification.
package recorder

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otuschhoff/seki/internal/fsutil"
)

const (
	// DirectionRX marks an inbound UDP datagram received from a terminal.
	DirectionRX = "rx"
	// DirectionTX marks an outbound UDP datagram sent to a terminal.
	DirectionTX = "tx"

	// DefaultMaxBytes is the default total storage cap (256 MiB) before retiring oldest segments.
	DefaultMaxBytes int64 = 256 << 20
	// DefaultSegmentBytes is the default per-file rotation threshold (16 MiB).
	DefaultSegmentBytes int64 = 16 << 20

	minMaxBytes        int64 = 64 * 1024 // 64 KiB minimum cap
	minSegmentBytes    int64 = 4096      // 4 KiB minimum per-file segment fallback
	segmentHalfDivisor int64 = 2
	filePrefix               = "rawio-"
	fileSuffix               = ".ndjson"
	scanMaxLineSize          = 256 * 1024
	scanInitBufSize          = 4096
	defaultReadLimit         = 100
	maxReadLimit             = 5000
	initRecordLineCap        = 256
	maxPooledRecordCap       = 16 << 10
)

// Entry is one raw UDP datagram captured in NDJSON format for inspection or replay.
type Entry struct {
	Timestamp time.Time `json:"ts_utc"`
	Direction string    `json:"dir"`
	Peer      string    `json:"peer"`
	BlockType uint16    `json:"block_type"`
	Seq       uint16    `json:"seq"`
	Len       int       `json:"len"`
	RawHex    string    `json:"raw_hex"`
}

// FileInfo describes one rotated raw I/O recording segment file on disk.
type FileInfo struct {
	Name       string    `json:"name"`
	SizeBytes  int64     `json:"size_bytes"`
	ModifiedAt time.Time `json:"modified_at"`
}

// Status reports live raw I/O recorder configuration and storage utilization.
type Status struct {
	Enabled         bool   `json:"enabled"`
	Dir             string `json:"dir"`
	MaxBytes        int64  `json:"max_bytes"`
	SegmentBytes    int64  `json:"segment_bytes"`
	CurrentBytes    int64  `json:"current_bytes"`
	FileCount       int    `json:"file_count"`
	EntriesRecorded uint64 `json:"entries_recorded"`
	RetiredFiles    uint64 `json:"retired_files"`
}

// Recorder captures raw UDP datagrams into size-rotated NDJSON files and
// automatically retires the oldest files when total storage exceeds MaxBytes.
type Recorder struct {
	dir    string
	logger *slog.Logger

	enabled      atomic.Bool
	entriesTotal atomic.Uint64
	retiredFiles atomic.Uint64
	linePool     sync.Pool

	mu           sync.Mutex
	maxBytes     int64
	segmentBytes int64
	totalBytes   int64
	fileCount    int
	curFile      *os.File
	curName      string
	curSize      int64
	seqCounter   uint64
}

// New creates a Recorder storing rotated segment files in dir.
func New(dir string, enabled bool, maxBytes, segmentBytes int64, logger *slog.Logger) (*Recorder, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("recorder: dir is required")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if maxBytes < minMaxBytes {
		return nil, fmt.Errorf("recorder: max_bytes must be at least %d bytes", minMaxBytes)
	}
	if segmentBytes <= 0 {
		segmentBytes = DefaultSegmentBytes
	}
	if segmentBytes > maxBytes {
		segmentBytes = maxBytes / segmentHalfDivisor
		if segmentBytes < minSegmentBytes {
			segmentBytes = maxBytes
		}
	}
	if logger == nil {
		logger = slog.Default()
	}
	r := &Recorder{
		dir:          dir,
		logger:       logger.With("component", "raw-recorder"),
		maxBytes:     maxBytes,
		segmentBytes: segmentBytes,
		linePool: sync.Pool{
			New: func() any {
				b := make([]byte, 0, initRecordLineCap)
				return &b
			},
		},
	}
	r.enabled.Store(enabled)
	if enabled {
		if err := os.MkdirAll(dir, fsutil.DirPerm); err != nil {
			return nil, fmt.Errorf("create recorder dir %q: %w", dir, err)
		}
	}
	if files, err := ListFilesInDir(dir); err == nil {
		r.fileCount = len(files)
		for _, f := range files {
			r.totalBytes += f.SizeBytes
		}
	}
	return r, nil
}

// Enabled reports whether raw I/O recording is currently active.
func (r *Recorder) Enabled() bool {
	return r.enabled.Load()
}

// SetEnabled enables or disables raw I/O recording at runtime.
func (r *Recorder) SetEnabled(on bool) error {
	if on {
		if err := os.MkdirAll(r.dir, fsutil.DirPerm); err != nil {
			return fmt.Errorf("create recorder dir %q: %w", r.dir, err)
		}
		r.enabled.Store(true)
		r.logger.Info("raw I/O recording enabled", "dir", r.dir)
		return nil
	}
	r.enabled.Store(false)
	r.mu.Lock()
	if err := r.closeActiveLocked(); err != nil {
		r.logger.Warn("failed closing active recording segment on disable", "err", err)
	}
	r.mu.Unlock()
	r.logger.Info("raw I/O recording disabled")
	return nil
}

// SetMaxBytes updates the storage cap at runtime and immediately retires oldest
// segment files if current usage exceeds the new cap.
func (r *Recorder) SetMaxBytes(maxBytes int64) error {
	if maxBytes < minMaxBytes {
		return fmt.Errorf("max_bytes must be at least %d bytes", minMaxBytes)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.maxBytes = maxBytes
	if r.segmentBytes > maxBytes {
		r.segmentBytes = maxBytes / segmentHalfDivisor
		if r.segmentBytes < minSegmentBytes {
			r.segmentBytes = maxBytes
		}
	}
	r.enforceRetentionLocked()
	r.logger.Info("raw I/O recorder max storage updated", "max_bytes", maxBytes, "segment_bytes", r.segmentBytes)
	return nil
}

// Record writes one raw UDP datagram entry when recording is enabled.
// Fast-path returns immediately with zero allocations when disabled.
func (r *Recorder) Record(dir string, peer netip.AddrPort, blockType, seq uint16, raw []byte) {
	if !r.enabled.Load() {
		return
	}
	now := time.Now().UTC()
	bp, ok := r.linePool.Get().(*[]byte)
	if !ok {
		b := make([]byte, 0, initRecordLineCap)
		bp = &b
	}
	line := (*bp)[:0]
	defer func() {
		if cap(line) <= maxPooledRecordCap {
			*bp = line[:0]
			r.linePool.Put(bp)
		}
	}()

	// Format fixed 7-field Entry JSON without reflection or intermediate strings.
	line = append(line, `{"ts_utc":"`...)
	line = now.AppendFormat(line, time.RFC3339Nano)
	line = append(line, `","dir":`...)
	line = strconv.AppendQuote(line, dir)
	line = append(line, `,"peer":"`...)
	line = peer.AppendTo(line)
	line = append(line, `","block_type":`...)
	line = strconv.AppendUint(line, uint64(blockType), 10)
	line = append(line, `,"seq":`...)
	line = strconv.AppendUint(line, uint64(seq), 10)
	line = append(line, `,"len":`...)
	line = strconv.AppendInt(line, int64(len(raw)), 10)
	line = append(line, `,"raw_hex":"`...)
	hexStart := len(line)
	hexLen := hex.EncodedLen(len(raw))
	if cap(line)-hexStart < hexLen+3 {
		grown := make([]byte, hexStart, hexStart+hexLen+3)
		copy(grown, line)
		line = grown
	}
	line = line[:hexStart+hexLen]
	hex.Encode(line[hexStart:], raw)
	line = append(line, '"', '}', '\n')

	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.enabled.Load() {
		return
	}
	if r.curFile == nil || (r.curSize > 0 && r.curSize+int64(len(line)) > r.segmentBytes) {
		if err := r.rotateLocked(now); err != nil {
			r.logger.Warn("raw I/O recorder rotate failed", "err", err)
			return
		}
		r.enforceRetentionLocked()
	}
	n, err := r.curFile.Write(line)
	if err != nil {
		r.logger.Warn("raw I/O recorder write failed", "err", err)
		if cerr := r.closeActiveLocked(); cerr != nil {
			r.logger.Warn("raw I/O recorder close after write error failed", "err", cerr)
		}
		return
	}
	r.curSize += int64(n)
	r.totalBytes += int64(n)
	r.entriesTotal.Add(1)
}

func (r *Recorder) closeActiveLocked() error {
	if r.curFile == nil {
		return nil
	}
	err := r.curFile.Close()
	r.curFile = nil
	r.curName = ""
	r.curSize = 0
	return err
}

// Close flushes and closes the active segment file.
func (r *Recorder) Close() error {
	r.enabled.Store(false)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closeActiveLocked()
}

// Status returns current recorder settings, file count, and disk usage in O(1) time.
func (r *Recorder) Status() Status {
	r.mu.Lock()
	maxB := r.maxBytes
	segB := r.segmentBytes
	totalBytes := r.totalBytes
	fileCount := r.fileCount
	r.mu.Unlock()
	return Status{
		Enabled:         r.enabled.Load(),
		Dir:             r.dir,
		MaxBytes:        maxB,
		SegmentBytes:    segB,
		CurrentBytes:    totalBytes,
		FileCount:       fileCount,
		EntriesRecorded: r.entriesTotal.Load(),
		RetiredFiles:    r.retiredFiles.Load(),
	}
}

// ListFiles returns all raw I/O recording segment files sorted oldest to newest.
func (r *Recorder) ListFiles() ([]FileInfo, error) {
	return ListFilesInDir(r.dir)
}

// ListFilesInDir lists raw I/O recording segment files in dir without constructing a writer.
func ListFilesInDir(dir string) ([]FileInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read recording dir %q: %w", dir, err)
	}
	out := make([]FileInfo, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() || de.Type()&os.ModeSymlink != 0 {
			continue
		}
		name := de.Name()
		if !strings.HasPrefix(name, filePrefix) || !strings.HasSuffix(name, fileSuffix) {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		out = append(out, FileInfo{
			Name:       name,
			SizeBytes:  info.Size(),
			ModifiedAt: info.ModTime().UTC(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ReadEntries reads up to limit entries (default 100, newest-first when fileName == ""
// across latest files, or in file order from a specific segment fileName).
func (r *Recorder) ReadEntries(fileName string, limit int, dirFilter string) ([]Entry, error) {
	return ReadEntriesFromDir(r.dir, fileName, limit, dirFilter)
}

// ReadEntriesFromDir reads raw I/O entries from dir without constructing a Recorder writer.
// Files are opened via kernel-enforced [os.OpenRoot] to eliminate symlink/traversal TOCTOU races.
func ReadEntriesFromDir(dir, fileName string, limit int, dirFilter string) ([]Entry, error) {
	if limit <= 0 {
		limit = defaultReadLimit
	}
	if limit > maxReadLimit {
		limit = maxReadLimit
	}
	dirFilter = strings.ToLower(strings.TrimSpace(dirFilter))

	targets, err := resolveRecordingTargets(dir, fileName)
	if err != nil {
		return nil, err
	}
	if len(targets) == 0 {
		return make([]Entry, 0), nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return make([]Entry, 0), nil
		}
		return nil, fmt.Errorf("open recording dir %q: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	out := make([]Entry, 0)
	for _, name := range targets {
		fileEntries, err := readRecordingFile(root, name, dirFilter)
		if err != nil {
			return nil, err
		}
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
	slices.Reverse(out)
	return out, nil
}

func resolveRecordingTargets(dir, fileName string) ([]string, error) {
	if fileName != "" {
		clean := filepath.Base(fileName)
		if clean != fileName || !strings.HasPrefix(clean, filePrefix) || !strings.HasSuffix(clean, fileSuffix) {
			return nil, fmt.Errorf("invalid recording file name %q", fileName)
		}
		if info, err := os.Lstat(filepath.Join(dir, clean)); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("refusing to read symlink recording file %q", fileName)
		}
		return []string{clean}, nil
	}
	files, err := ListFilesInDir(dir)
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(files))
	for _, fi := range slices.Backward(files) {
		targets = append(targets, fi.Name)
	}
	return targets, nil
}

func readRecordingFile(root *os.Root, name, dirFilter string) ([]Entry, error) {
	f, err := root.Open(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return make([]Entry, 0), nil
		}
		return nil, fmt.Errorf("open recording %q: %w", name, err)
	}
	defer func() { _ = f.Close() }()

	fileEntries := make([]Entry, 0)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, scanInitBufSize), scanMaxLineSize)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e Entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if dirFilter != "" && !strings.EqualFold(e.Direction, dirFilter) {
			continue
		}
		fileEntries = append(fileEntries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan recording %q: %w", name, err)
	}
	return fileEntries, nil
}

func (r *Recorder) rotateLocked(now time.Time) error {
	if err := r.closeActiveLocked(); err != nil {
		r.logger.Warn("failed closing previous recording segment on rotate", "err", err)
	}
	if err := os.MkdirAll(r.dir, fsutil.DirPerm); err != nil {
		return fmt.Errorf("create recorder dir %q: %w", r.dir, err)
	}
	root, err := os.OpenRoot(r.dir)
	if err != nil {
		return fmt.Errorf("open recorder root %q: %w", r.dir, err)
	}
	defer func() { _ = root.Close() }()

	r.seqCounter++
	name := fmt.Sprintf("%s%s-%04d%s", filePrefix, now.UTC().Format("20060102-150405Z"), r.seqCounter, fileSuffix)
	f, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, fsutil.FilePerm)
	if err != nil {
		return fmt.Errorf("open recording segment %q: %w", name, err)
	}
	r.curFile = f
	r.curName = name
	r.curSize = 0
	r.fileCount++
	return nil
}

func (r *Recorder) enforceRetentionLocked() {
	files, err := ListFilesInDir(r.dir)
	if err != nil {
		return
	}
	var total int64
	for _, f := range files {
		total += f.SizeBytes
	}
	remaining := len(files)
	if remaining > 1 {
		for _, f := range files {
			if total <= r.maxBytes {
				break
			}
			// Never delete the currently active open segment file.
			if f.Name == r.curName {
				continue
			}
			if err := os.Remove(filepath.Join(r.dir, f.Name)); err == nil {
				total -= f.SizeBytes
				remaining--
				r.retiredFiles.Add(1)
			}
		}
	}
	r.totalBytes = total
	r.fileCount = remaining
}
