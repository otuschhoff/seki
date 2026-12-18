// Package orders implements TermProto staging file parsing/splitting (SEND.REC,
// ZUTRITT.*, PARA.rec), persistent order storage, and the in-process ControlPlane.
package orders

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// SplitResult maps a 2-byte TermProto terminal address (e.g. "@@", "A@", "CA")
// to the ordered list of records destined for that terminal.
type SplitResult struct {
	ByAddress map[string][]string
	Skipped   int
}

// SplitFile reads a staged TimeAccess file (SEND.REC, ZUTRITT.0, ZUTRITT.256, PARA.rec)
// and partitions records by their 2-byte TermProto terminal address prefix.
// Lines such as "000-00" file headers or blank lines are skipped.
func SplitFile(path string) (SplitResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return SplitResult{}, fmt.Errorf("open staging file %q: %w", path, err)
	}
	defer f.Close()
	return SplitReader(f)
}

// SplitReader partitions TermProto records from r by their 2-byte terminal address.
func SplitReader(r io.Reader) (SplitResult, error) {
	res := SplitResult{
		ByAddress: make(map[string][]string),
	}
	sc := bufio.NewScanner(r)
	// Allow long parameter lines up to 64 KiB.
	sc.Buffer(make([]byte, 4096), 64*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		// Skip TermProto file header markers like "000-00"
		if strings.HasPrefix(line, "000-00") {
			res.Skipped++
			continue
		}
		if len(line) < 3 {
			res.Skipped++
			continue
		}
		// Valid TermProto terminal addresses have two ASCII bytes >= '@' (64) and <= 127.
		b0, b1 := line[0], line[1]
		if b0 < '@' || b0 > 127 || b1 < '@' || b1 > 127 {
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

// WriteAuditFiles writes per-terminal split files (terminalXXXX.masterRecordDown
// or terminalXXXX.parameterDown) into dir for operational auditability.
func WriteAuditFiles(dir, suffix string, byAddr map[string][]string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create audit dir %q: %w", dir, err)
	}
	for addr, lines := range byAddr {
		if len(addr) != 2 {
			continue
		}
		gid := int(addr[0]) - 64
		did := int(addr[1]) - 64
		fname := filepath.Join(dir, fmt.Sprintf("terminal%02d%02d.%s", gid, did, suffix))
		content := strings.Join(lines, "\r\n") + "\r\n"
		if err := atomicWriteFile(fname, []byte(content), 0o640); err != nil {
			return err
		}
	}
	return nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file in %q: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
