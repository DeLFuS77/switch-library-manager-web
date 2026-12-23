package edensync

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A save another program reads for a moment as it is replaced (an antivirus, a backup) goes in
// all the same: Windows refuses to move a folder with a file open inside.
func TestReplaceWaitsForAFileBeingRead(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "save")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data.bin"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	archive := zip.NewWriter(&data)
	entry, err := archive.Create("data.bin")
	if err != nil {
		t.Fatal(err)
	}
	entry.Write([]byte("new"))
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	reading, err := os.Open(filepath.Join(dir, "data.bin"))
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		time.Sleep(100 * time.Millisecond)
		reading.Close()
	}()
	err = ReplaceFromZip(dir, bytes.NewReader(data.Bytes()), int64(data.Len()))
	<-closed
	if err != nil {
		t.Fatal(err)
	}
	if content, _ := os.ReadFile(filepath.Join(dir, "data.bin")); string(content) != "new" {
		t.Fatalf("the save: %q", content)
	}
	if entries, _ := os.ReadDir(filepath.Dir(dir)); len(entries) != 1 {
		t.Fatalf("left behind: %v", entries)
	}
}
