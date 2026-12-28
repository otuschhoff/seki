//go:build windows

package fsutil

// syncDir is a no-op on Windows because directory handles cannot be flushed
// with FlushFileBuffers without backup privileges and MoveFileExW commits
// metadata atomically via NTFS journaling.
func syncDir(string) error {
	return nil
}
