package fsutil

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestAtomicWriteFileCreateAndOverwrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	if err := AtomicWriteFile(path, []byte("first"), FilePerm); err != nil {
		t.Fatalf("first AtomicWriteFile: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "first" {
		t.Fatalf("ReadFile=%q err=%v, want first", got, err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != FilePerm {
		t.Fatalf("perm=%o, want %o", st.Mode().Perm(), FilePerm)
	}

	if err := AtomicWriteFile(path, []byte("second"), FilePerm); err != nil {
		t.Fatalf("second AtomicWriteFile: %v", err)
	}
	got, err = os.ReadFile(path)
	if err != nil || string(got) != "second" {
		t.Fatalf("ReadFile=%q err=%v, want second", got, err)
	}

	// Ensure no leftover temp files remain.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Fatalf("unexpected directory entries: %v", entries)
	}
}

func TestAtomicWriteFileMissingDirFails(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "no-such-dir", "file.txt")
	if err := AtomicWriteFile(path, []byte("x"), FilePerm); err == nil {
		t.Fatal("expected error for missing parent directory")
	}
}
