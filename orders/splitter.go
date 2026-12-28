// Package orders implements TermProto staging file parsing/splitting (SEND.REC,
// ZUTRITT.*, PARA.rec), persistent order storage, and the in-process ControlPlane.
package orders

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/otuschhoff/seki/charset"
	"github.com/otuschhoff/seki/internal/fsutil"
	"github.com/otuschhoff/seki/termproto"
)

const (
	termprotoFileHeader = "000-00"
	minRecordLineLen    = termproto.AddrLen + 1
	utf16BytesPerUnit   = 2
	crlfLen             = 2
	scannerInitBuf      = 4096
	scannerMaxBuf       = 64 * 1024
	maxStagingFileSz    = 32 * 1024 * 1024 // 32 MiB safety cap for staging files

	bomUTF16LE = "\xFF\xFE"
	bomUTF16BE = "\xFE\xFF"
	bomUTF8    = "\xEF\xBB\xBF"
)

// SplitResult maps a 2-byte TermProto terminal address (e.g. "@@", "A@", "CA")
// to the ordered list of records destined for that terminal.
type SplitResult struct {
	ByAddress      map[string][]string
	HasResetHeader bool // true if "000-00" header line was present (PARA.rec / ZUTRITT.*)
	Skipped        int
}

// SplitFile reads a staged TimeAccess file (SEND.REC, ZUTRITT.0, ZUTRITT.256, PARA.rec)
// — supporting ISO-8859-1, UTF-8, UTF-16 LE (BOM FF FE), and UTF-16 BE (BOM FE FF) —
// and partitions records by their 2-byte TermProto terminal address prefix.
// Lines such as "000-00" file headers or blank lines are skipped (with HasResetHeader recorded).
func SplitFile(path string) (SplitResult, error) {
	//nolint:gosec // G304: path is a validated staging file path supplied by caller
	f, err := os.Open(path)
	if err != nil {
		return SplitResult{}, fmt.Errorf("open staging file %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	return SplitReader(f)
}

// SplitReader partitions TermProto records from r by their 2-byte terminal address.
// Automatically detects UTF-16 LE/BE BOMs (used by PARA.rec and ZUTRITT.*) as well
// as UTF-8 BOM and ISO-8859-1 (used by SEND.REC).
func SplitReader(r io.Reader) (SplitResult, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxStagingFileSz+1))
	if err != nil {
		return SplitResult{}, fmt.Errorf("read staging file: %w", err)
	}
	return SplitBytes(raw)
}

// SplitBytes partitions TermProto records from an in-memory staging payload by
// their 2-byte terminal address without an intermediate [io.ReadAll] copy.
// Automatically detects UTF-16 LE/BE BOMs, UTF-8 BOM, and ISO-8859-1 encodings.
func SplitBytes(raw []byte) (SplitResult, error) {
	if len(raw) > maxStagingFileSz {
		return SplitResult{}, fmt.Errorf("staging file exceeds %d byte limit", maxStagingFileSz)
	}
	text := decodeStagingBytes(raw)

	res := SplitResult{
		ByAddress: make(map[string][]string),
	}
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, scannerInitBuf), scannerMaxBuf)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, termprotoFileHeader) {
			res.HasResetHeader = true
			res.Skipped++
			continue
		}
		if len(line) < minRecordLineLen {
			res.Skipped++
			continue
		}
		addr := line[:termproto.AddrLen]
		if _, _, ok := termproto.ParseAddress(addr); !ok {
			res.Skipped++
			continue
		}
		res.ByAddress[addr] = append(res.ByAddress[addr], line)
	}
	if err := sc.Err(); err != nil {
		return SplitResult{}, fmt.Errorf("scan staging file: %w", err)
	}
	return res, nil
}

// decodeStagingBytes converts raw staging file bytes into a UTF-8 string.
// TimeAccess writes SEND.REC as ISO-8859-1 and PARA.rec/ZUTRITT.* as UTF-16 LE with BOM.
func decodeStagingBytes(raw []byte) string {
	switch {
	case bytes.HasPrefix(raw, []byte(bomUTF16LE)):
		return charset.DecodeUTF16LE(raw)
	case bytes.HasPrefix(raw, []byte(bomUTF16BE)):
		return charset.DecodeUTF16BE(raw)
	case bytes.HasPrefix(raw, []byte(bomUTF8)):
		return string(raw[len(bomUTF8):])
	default:
		return charset.Decode(raw, charset.ISO88591)
	}
}

func encodeLinesUTF16BEWithBOM(lines []string) []byte {
	estBytes := len(bomUTF16BE)
	for _, l := range lines {
		estBytes += (len(l) + crlfLen) * utf16BytesPerUnit
	}
	out := make([]byte, len(bomUTF16BE), estBytes)
	copy(out, bomUTF16BE)
	for _, l := range lines {
		out = charset.AppendUTF16BE(out, l)
		out = charset.AppendUTF16BE(out, "\r\n")
	}
	return out
}

// validateSinglePathSegment verifies segment is a non-empty single directory
// component containing no path separators, drive prefixes, or "."/".." traversals.
func validateSinglePathSegment(segment string) error {
	if segment == "" || segment == "." || segment == ".." {
		return fmt.Errorf("invalid path segment %q", segment)
	}
	if strings.ContainsAny(segment, `/\:`) || filepath.Base(segment) != segment {
		return fmt.Errorf("path segment %q contains forbidden characters", segment)
	}
	return nil
}

// writeAuditFilesContained writes UTF-16 BE audit split files into
// <dataDir>/<client>/<suffix>/ using kernel-enforced [os.OpenRoot] containment
// so crafted client names or symlinks can never escape dataDir.
func writeAuditFilesContained(dataDir, client, suffix string, byAddr map[string][]string) error {
	if strings.TrimSpace(dataDir) == "" || len(byAddr) == 0 {
		return nil
	}
	if err := validateSinglePathSegment(client); err != nil {
		return fmt.Errorf("invalid audit client %q: %w", client, err)
	}
	if err := validateSinglePathSegment(suffix); err != nil {
		return fmt.Errorf("invalid audit suffix %q: %w", suffix, err)
	}
	if err := os.MkdirAll(dataDir, fsutil.DirPerm); err != nil {
		return fmt.Errorf("create data dir %q: %w", dataDir, err)
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return fmt.Errorf("open data root %q: %w", dataDir, err)
	}
	defer func() { _ = root.Close() }()

	relDir := filepath.Join(client, suffix)
	if err := root.MkdirAll(relDir, fsutil.DirPerm); err != nil {
		return fmt.Errorf("create audit dir %q: %w", relDir, err)
	}
	for addr, lines := range byAddr {
		gid, did, ok := termproto.ParseAddress(addr)
		if !ok {
			continue
		}
		targetRel := filepath.Join(relDir, fmt.Sprintf("terminal%02d%02d.%s", gid, did, suffix))
		tmpRel := targetRel + ".tmp"
		if err := writeFileAtomicallyInRoot(root, tmpRel, targetRel, encodeLinesUTF16BEWithBOM(lines)); err != nil {
			return err
		}
	}
	return nil
}

func writeFileAtomicallyInRoot(root *os.Root, tmpRel, targetRel string, data []byte) error {
	f, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, fsutil.FilePerm)
	if err != nil {
		return fmt.Errorf("create temp audit file %q: %w", tmpRel, err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmpRel)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temp audit file %q: %w", tmpRel, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temp audit file %q: %w", tmpRel, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp audit file %q: %w", tmpRel, err)
	}
	if err := root.Rename(tmpRel, targetRel); err != nil {
		return fmt.Errorf("rename audit file %q: %w", targetRel, err)
	}
	cleanup = false
	return nil
}

// WriteAuditFiles writes per-terminal split files (terminalXXXX.masterRecordDown
// or terminalXXXX.parameterDown) into dir in UTF-16 BE with BOM, per standard UTF-16 BE audit layout.
func WriteAuditFiles(dir, suffix string, byAddr map[string][]string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, fsutil.DirPerm); err != nil {
		return fmt.Errorf("create audit dir %q: %w", dir, err)
	}
	for addr, lines := range byAddr {
		gid, did, ok := termproto.ParseAddress(addr)
		if !ok {
			continue
		}
		fname := filepath.Join(dir, fmt.Sprintf("terminal%02d%02d.%s", gid, did, suffix))
		if err := fsutil.AtomicWriteFile(fname, encodeLinesUTF16BEWithBOM(lines), fsutil.FilePerm); err != nil {
			return fmt.Errorf("write audit file %q: %w", filepath.Base(fname), err)
		}
	}
	return nil
}
