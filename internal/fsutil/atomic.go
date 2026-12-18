// Package fsutil provides crash-safe atomic file persistence helpers shared
// across seki packages.
package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
)

const (
	// DirPerm is the standard permission mode for seki data/audit directories.
	DirPerm os.FileMode = 0o750
	// FilePerm is the standard permission mode for seki state/audit/config files.
	FilePerm os.FileMode = 0o640
)

// AtomicWriteFile writes data to a temporary file in path's directory, sets perm,
// fsyncs the file, and atomically renames it into place.
func AtomicWriteFile(path string, data []byte, perm os.FileMode) error {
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
