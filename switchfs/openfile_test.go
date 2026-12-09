package switchfs

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
	"time"
)

// A file that is not there fails at once, with an error that tells so; other errors are tried
// again, as a file another program holds opens a moment later.
func TestOpenFileDoesNotWaitForAMissingFile(t *testing.T) {
	start := time.Now()
	_, err := _openFile(filepath.Join(t.TempDir(), "missing.nsp"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("a missing file is not waited for: %v", elapsed)
	}
	if _, err := OpenFile(filepath.Join(t.TempDir(), "missing.nsp")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a missing file through OpenFile: %v", err)
	}

	// a name no file can have: not a missing file, so it is tried again
	start = time.Now()
	if _, err := _openFile(filepath.Join(t.TempDir(), "bad\x00name.nsp")); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("an invalid name: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 100*time.Millisecond {
		t.Fatalf("other errors are tried again: %v", elapsed)
	}
}
