package web

import (
	"bytes"
	"context"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// A big file goes to a FAT32 card as a folder of parts 00, 01… that put together give it back,
// with nothing temporary left, and a second copy keeps the folder already there.
func TestCopySplitTo(t *testing.T) {
	before := sdPartSize
	sdPartSize = 1000
	defer func() { sdPartSize = before }()

	folder := t.TempDir()
	data := make([]byte, 2500)
	rand.New(rand.NewSource(1)).Read(data)
	source := filepath.Join(folder, "game.nsp")
	if err := os.WriteFile(source, data, 0644); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(folder, "card", "Game", "game.nsp")
	var last int64
	if _, err := copySplitTo(context.Background(), source, target, func(n int64) { last = n }); err != nil {
		t.Fatal(err)
	}
	if last != int64(len(data)) {
		t.Errorf("progress ended at %d of %d", last, len(data))
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	var joined []byte
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
		part, _ := os.ReadFile(filepath.Join(target, entry.Name()))
		joined = append(joined, part...)
	}
	if len(names) != 3 || names[0] != "00" || names[2] != "02" {
		t.Errorf("parts %v", names)
	}
	if !bytes.Equal(joined, data) {
		t.Error("the parts do not give the file back")
	}
	if _, err := os.Stat(target + ".part"); !os.IsNotExist(err) {
		t.Error("the temporary folder is left")
	}
	if partsSize(target) != int64(len(data)) {
		t.Errorf("parts size %d", partsSize(target))
	}

	// copied again: the folder is kept as it is
	stamp, _ := os.Stat(filepath.Join(target, "00"))
	if _, err := copySplitTo(context.Background(), source, target, func(int64) {}); err != nil {
		t.Fatal(err)
	}
	again, _ := os.Stat(filepath.Join(target, "00"))
	if !again.ModTime().Equal(stamp.ModTime()) {
		t.Error("a folder of parts already there was written again")
	}

	// stopped: nothing is left
	other := filepath.Join(folder, "card", "Other", "game.nsp")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := copySplitTo(ctx, source, other, func(int64) {}); err == nil {
		t.Error("a stopped copy did not fail")
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Error("a stopped copy left the folder")
	}
	if _, err := os.Stat(other + ".part"); !os.IsNotExist(err) {
		t.Error("a stopped copy left the temporary folder")
	}
}
