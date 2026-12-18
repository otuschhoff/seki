// Package orders implements TermProto staging file parsing/splitting (SEND.REC,
// ZUTRITT.*, PARA.rec), persistent order storage, and the in-process ControlPlane.
package orders

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"github.com/otuschhoff/seki/internal/TermProto"
	"github.com/otuschhoff/seki/internal/charset"
	"github.com/otuschhoff/seki/internal/fsutil"
)

const (
	TermProtoFileHeader = "000-00"
	scannerInitBuf    = 4096
	scannerMaxBuf     = 64 * 1024
	maxStagingFileSz  = 32 * 1024 * 1024 // 32 MiB safety cap for staging files
)

var (
	bomUTF16LE = []byte{0xFF, 0xFE}
	bomUTF16BE = []byte{0xFE, 0xFF}
	bomUTF8    = []byte{0xEF, 0xBB, 0xBF}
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
	f, err := os.Open(path)
	if err != nil {
		return SplitResult{}, fmt.Errorf("open staging file %q: %w", path, err)
	}
	defer f.Close()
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
		if strings.HasPrefix(line, TermProtoFileHeader) {
			res.HasResetHeader = true
			res.Skipped++
			continue
		}
		if len(line) < 3 {
			res.Skipped++
			continue
		}
		if _, _, ok := TermProto.ParseAddress(line[:2]); !ok {
			res.Skipped++
			continue
		}
		addr := line[:2]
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
	case bytes.HasPrefix(raw, bomUTF16LE):
		return decodeUTF16(raw[len(bomUTF16LE):], binary.LittleEndian)
	case bytes.HasPrefix(raw, bomUTF16BE):
		return decodeUTF16(raw[len(bomUTF16BE):], binary.BigEndian)
	case bytes.HasPrefix(raw, bomUTF8):
		return string(raw[len(bomUTF8):])
	default:
		return charset.Decode(raw, charset.ISO88591)
	}
}

func decodeUTF16(b []byte, order binary.ByteOrder) string {
	n := len(b) / 2
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = order.Uint16(b[2*i : 2*i+2])
	}
	return string(utf16.Decode(u16))
}

func encodeLinesUTF16BEWithBOM(lines []string) []byte {
	estRunes := 0
	for _, l := range lines {
		estRunes += len(l) + 2
	}
	out := make([]byte, len(bomUTF16BE), len(bomUTF16BE)+estRunes*2)
	copy(out, bomUTF16BE)
	appendRune := func(r rune) {
		if r <= 0xFFFF {
			out = binary.BigEndian.AppendUint16(out, uint16(r))
			return
		}
		r1, r2 := utf16.EncodeRune(r)
		out = binary.BigEndian.AppendUint16(out, uint16(r1))
		out = binary.BigEndian.AppendUint16(out, uint16(r2))
	}
	for _, l := range lines {
		for _, r := range l {
			appendRune(r)
		}
		appendRune('\r')
		appendRune('\n')
	}
	return out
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
		gid, did, ok := TermProto.ParseAddress(addr)
		if !ok {
			continue
		}
		fname := filepath.Join(dir, fmt.Sprintf("terminal%02d%02d.%s", gid, did, suffix))
		if err := fsutil.AtomicWriteFile(fname, encodeLinesUTF16BEWithBOM(lines), fsutil.FilePerm); err != nil {
			return err
		}
	}
	return nil
}
