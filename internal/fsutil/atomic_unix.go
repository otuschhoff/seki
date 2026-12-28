//go:build !windows

package fsutil

import (
	"errors"
	"os"
	"syscall"
)

// syncDir fsyncs the containing directory after an atomic rename so the
// updated directory entry survives sudden power loss on POSIX filesystems.
// Filesystems that do not support directory fsync (EINVAL, EROFS, EBADF,
// EPERM, ENOTSUP) are ignored gracefully.
func syncDir(dir string) error {
	//nolint:gosec // G304: dir is the parent directory of the caller's target path
	d, err := os.Open(dir)
	if err != nil {
		return nil
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		if errors.Is(err, syscall.EINVAL) ||
			errors.Is(err, syscall.EROFS) ||
			errors.Is(err, syscall.EBADF) ||
			errors.Is(err, syscall.EPERM) ||
			errors.Is(err, syscall.ENOTSUP) {
			return nil
		}
		return err //nolint:wrapcheck // caller wraps with directory path
	}
	return nil
}
