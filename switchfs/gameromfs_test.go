package switchfs

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

// emptyRomfs is a sound RomFS that holds no file: its root folder alone, as some DLC have it.
func emptyRomfs() []byte {
	const none = 0xFFFFFFFF
	le := binary.LittleEndian
	root := make([]byte, 0x18)
	le.PutUint32(root[0x4:], none)  // sibling
	le.PutUint32(root[0x8:], none)  // first folder
	le.PutUint32(root[0xC:], none)  // first file
	le.PutUint32(root[0x10:], none) // next of its hash
	b := make([]byte, 0x200)
	le.PutUint64(b[0x0:], 0x50)
	le.PutUint64(b[0x18:], 0x50)
	le.PutUint64(b[0x20:], uint64(len(root)))
	le.PutUint64(b[0x38:], 0x50+uint64(len(root)))
	le.PutUint64(b[0x40:], 0)
	le.PutUint64(b[0x48:], 0x100)
	copy(b[0x50:], root)
	return b
}

// A RomFS without files opened with nothing to close is told as one, not a crash.
func TestGameRomfsWithoutFilesNorClose(t *testing.T) {
	b := emptyRomfs()
	g, err := NewGameRomfs(bytes.NewReader(b), uint64(len(b)), nil)
	if g != nil || !errors.Is(err, ErrNoRomfsFiles) {
		t.Fatalf("got %v, %v", g, err)
	}
}

// What a RomFS without files was read from is closed, once.
func TestGameRomfsWithoutFilesCloses(t *testing.T) {
	b := emptyRomfs()
	closed := 0
	g, err := NewGameRomfs(bytes.NewReader(b), uint64(len(b)), func() error {
		closed++
		return nil
	})
	if g != nil || !errors.Is(err, ErrNoRomfsFiles) {
		t.Fatalf("got %v, %v", g, err)
	}
	if closed != 1 {
		t.Fatalf("closed %d times", closed)
	}
}
