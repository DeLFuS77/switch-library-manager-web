package web

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// How a file is stored is read once while the file stays the same, and again when it changes.
func TestStorageCacheReadsAFileOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Game.nsz")
	if err := os.WriteFile(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	cache := storageCache{reader: func(string) (string, error) {
		reads++
		return "solid", nil
	}}
	for i := 0; i < 3; i++ {
		if storage, err := cache.read(path); err != nil || storage != "solid" {
			t.Fatalf("%q %v", storage, err)
		}
	}
	if reads != 1 {
		t.Fatalf("read %d times, want once", reads)
	}
	// the file replaced
	if err := os.WriteFile(path, []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.read(path); err != nil || reads != 2 {
		t.Fatalf("a changed file is read again: %d %v", reads, err)
	}
	// a file gone is not taken from what was kept
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.read(path); err == nil {
		t.Fatal("a file gone gives an error")
	}
}
