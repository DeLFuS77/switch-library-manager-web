package switchfs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/internal/testnup"
)

// lz4bExtent stores data as a file of codec 2 does, in blocks of 1 << shift bytes: each block an
// LZ4 block when that makes it smaller, else raw. It tells how many blocks are compressed.
func lz4bExtent(data []byte, shift uint) ([]byte, int) {
	size := 1 << shift
	count := (len(data) + size - 1) / size
	le := binary.LittleEndian
	out := make([]byte, lz4bHeaderSize+(count+1)*8)
	copy(out, lz4bMagic)
	le.PutUint32(out[4:], uint32(shift))
	le.PutUint32(out[8:], uint32(count))
	compressed := 0
	for i := 0; i < count; i++ {
		raw := data[i*size : min((i+1)*size, len(data))]
		le.PutUint64(out[lz4bHeaderSize+i*8:], uint64(len(out)))
		block := lz4CompressHC(raw, 16)
		if len(block) >= len(raw) {
			block = raw
		} else {
			compressed++
		}
		out = append(out, block...)
	}
	le.PutUint64(out[lz4bHeaderSize+count*8:], uint64(len(out)))
	return out, compressed
}

// lz4bData is a file whose blocks of 4 KiB are, in turn, text LZ4 makes smaller and noise it
// does not, the last one short.
func lz4bData() []byte {
	var data []byte
	for i := 0; i < 6; i++ {
		if i%3 == 2 {
			data = append(data, nupNoise(4096, int64(i))...)
		} else {
			data = append(data, bytes.Repeat([]byte("block of text LZ4 makes smaller "), 128)...)
		}
	}
	return append(data, []byte("and a short last block")...)
}

// lz4bGame is a game with a file of codec 2 in blocks of 4 KiB and one in blocks of 64 KiB, with
// files raw and with zstd beside them.
func lz4bGame(t *testing.T) []testnup.Package {
	t.Helper()
	small, compressed := lz4bExtent(lz4bData(), 12)
	big := append(bytes.Repeat([]byte("a big file of the romfs "), 10_000), nupNoise(70_000, 9)...)
	large, _ := lz4bExtent(big, 16)
	if compressed == 0 || compressed == 7 {
		t.Fatalf("the blocks are not mixed: %d of 7 compressed", compressed)
	}
	return []testnup.Package{{TitleId: 0x0400486024DEC000, Kind: testnup.Base, Version: 0,
		Meta: []testnup.Record{{Type: testnup.TitleName, Payload: []byte("Made-up Quest")}, {Type: testnup.Icon, Payload: testnup.Jpeg}},
		Files: []testnup.File{
			{Path: "exefs/main", Data: nupNoise(3000, 1)},
			{Path: "exefs/main.npdm", Data: []byte("NPDM made up")},
			{Path: "romfs/small.bin", Data: lz4bData(), Stored: small, Codec: nupCodecLz4b},
			{Path: "romfs/large.bin", Data: big, Stored: large, Codec: nupCodecLz4b},
			{Path: "romfs/zstd.bin", Data: bytes.Repeat([]byte("zstd "), 1000), Zstd: true},
		}}}
}

// A NUP with files of codec 2 (LZ4B) is read, with its metadata and icon, and checked whole: each
// file decompressed block by block against its SHA-256. Eglantine and Lichii are told not to
// open it.
func TestVerifyNupLz4b(t *testing.T) {
	path := writeNup(t, testnup.Build(lz4bGame(t)))
	container, err := ReadNup(path)
	if err != nil {
		t.Fatal(err)
	}
	if meta := container.Metadata(); len(meta) != 1 {
		t.Fatalf("metadata: %v", meta)
	}
	if icon, err := container.Icon(); err != nil || !bytes.Equal(icon, testnup.Jpeg) {
		t.Fatalf("icon: %d bytes, %v", len(icon), err)
	}
	for _, threads := range []int{1, 3} {
		check, err := VerifyFile(WithThreads(context.Background(), threads), path, nil)
		if err != nil {
			t.Fatalf("%d threads: %v", threads, err)
		}
		if check.Emulators == nil || len(check.Emulators.Refused) != 1 || check.Emulators.Refused[0].Text != nupIssueLz4bs ||
			check.Emulators.Refused[0].Args[0] != "2" {
			t.Fatalf("emulators: %+v", check.Emulators)
		}
	}
}

// A byte changed in a compressed block or in a raw one is a damaged file, and so is a table that
// does not hold.
func TestVerifyNupFindsDamagedLz4b(t *testing.T) {
	packages := lz4bGame(t)
	offset, _ := testnup.Extent(testnup.Build(packages), packages, 0, "romfs/small.bin")
	tableEnd := lz4bHeaderSize + 8*8
	for name, change := range map[string]func(nup []byte){
		// the first block is text, compressed; the third noise, raw
		"compressed": func(nup []byte) { nup[offset+tableEnd+5] ^= 0x55 },
		"raw": func(nup []byte) {
			third := binary.LittleEndian.Uint64(nup[offset+lz4bHeaderSize+2*8:])
			nup[offset+int(third)+100] ^= 0x55
		},
		"flags": func(nup []byte) { nup[offset+12] = 1 },
	} {
		nup := testnup.Build(packages)
		change(nup)
		_, err := VerifyFile(context.Background(), writeNup(t, nup), nil)
		found := damagedNup(t, err)
		reason := found["game v0/romfs/small.bin"]
		if len(found) != 1 || reason == "" {
			t.Fatalf("%s: %v", name, found)
		}
		if name == "flags" && !strings.Contains(reason, "LZ4B") {
			t.Errorf("%s: %s", name, reason)
		}
	}
}

// Every rule of the format of the header and the table of offsets is checked before a block is
// read, and a block that is not LZ4 is refused.
func TestLz4bRefusesWhatTheFormatDoesNot(t *testing.T) {
	data := lz4bData()
	good, _ := lz4bExtent(data, 12)
	le := binary.LittleEndian
	count := 7
	tableEnd := lz4bHeaderSize + (count+1)*8
	offset := func(extent []byte, i int) []byte { return extent[lz4bHeaderSize+i*8:] }
	sized := func(size uint64) *uint64 { return &size }
	cases := []struct {
		name   string
		change func(extent []byte) []byte
		// the size of the file, when it is not the one of the data
		size *uint64
	}{
		{"magic", func(e []byte) []byte { e[3] = 'C'; return e }, nil},
		{"block of 2 KiB", func(e []byte) []byte { le.PutUint32(e[4:], 11); return e }, nil},
		{"block of 128 KiB", func(e []byte) []byte { le.PutUint32(e[4:], 17); return e }, nil},
		{"flags", func(e []byte) []byte { le.PutUint32(e[12:], 0x100); return e }, nil},
		{"a block more", func(e []byte) []byte { le.PutUint32(e[8:], uint32(count+1)); return e }, nil},
		{"a block less", func(e []byte) []byte { le.PutUint32(e[8:], uint32(count-1)); return e }, nil},
		{"a byte more in the file", func(e []byte) []byte { return e }, sized(uint64(len(data) + 1))},
		{"a file of 0 bytes", func(e []byte) []byte { return e }, sized(0)},
		{"first block not after the table", func(e []byte) []byte { le.PutUint64(offset(e, 0), uint64(tableEnd+1)); return e }, nil},
		{"an empty block", func(e []byte) []byte { copy(offset(e, 2), offset(e, 1)[:8]); return e }, nil},
		{"offsets going back", func(e []byte) []byte { le.PutUint64(offset(e, 2), le.Uint64(offset(e, 1))-1); return e }, nil},
		{"a block past the data", func(e []byte) []byte { le.PutUint64(offset(e, count-1), uint64(len(e)+1)); return e }, nil},
		{"blocks ending before the data", func(e []byte) []byte { return append(e, 0) }, nil},
		{"a block bigger than it decompresses", func(e []byte) []byte {
			// the third block, raw, given a byte of the fourth
			le.PutUint64(offset(e, 3), le.Uint64(offset(e, 3))+1)
			return e
		}, nil},
		{"a table past the data", func(e []byte) []byte { return e[:tableEnd-1] }, nil},
		{"a damaged LZ4 block", func(e []byte) []byte {
			// the first block, compressed, made of literals that run past it
			e[tableEnd] = 0xF0
			e[tableEnd+1] = 0xFF
			return e
		}, nil},
	}
	for _, c := range cases {
		extent := c.change(append([]byte{}, good...))
		size := uint64(len(data))
		if c.size != nil {
			size = *c.size
		}
		var err error
		var r *lz4bReader
		if r, err = newLz4bReader(bytes.NewReader(extent), uint64(len(extent)), size); err == nil {
			_, err = io.Copy(io.Discard, r)
		}
		if !errors.Is(err, errLz4b) {
			t.Errorf("%s: %v", c.name, err)
		}
	}

	// the good one gives the file back, its raw blocks and its compressed ones
	r, err := newLz4bReader(bytes.NewReader(good), uint64(len(good)), uint64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
}

// A hand-made LZ4 block, literals then a match over them, is read as LZ4 makes it.
func TestLz4bHandMadeBlock(t *testing.T) {
	raw := []byte(strings.Repeat("abcd", 1024))
	// 4 literals "abcd", a match 4 bytes back of all but the last 5 bytes (its length past 4 + 15
	// in bytes of 255 and a last one below), then those 5 bytes as literals
	block := []byte{0x4F, 'a', 'b', 'c', 'd', 4, 0}
	rest := len(raw) - 4 - 5 - lz4MinMatch - 15
	for ; rest >= 255; rest -= 255 {
		block = append(block, 255)
	}
	block = append(append(block, byte(rest), 0x50), raw[len(raw)-5:]...)
	le := binary.LittleEndian
	extent := make([]byte, lz4bHeaderSize+2*8)
	copy(extent, lz4bMagic)
	le.PutUint32(extent[4:], 12)
	le.PutUint32(extent[8:], 1)
	le.PutUint64(extent[lz4bHeaderSize:], uint64(len(extent)))
	le.PutUint64(extent[lz4bHeaderSize+8:], uint64(len(extent)+len(block)))
	extent = append(extent, block...)
	r, err := newLz4bReader(bytes.NewReader(extent), uint64(len(extent)), uint64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("%q, %v", got[:min(len(got), 16)], err)
	}
}

// Codecs past 2 are still refused, and a file of codec 2 of 0 bytes or with no room for its table.
func TestReadNupRefusesWhatLz4bDoesNot(t *testing.T) {
	packages := lz4bGame(t)
	for name, c := range map[string]struct {
		change func(record []byte)
		says   string
	}{
		"codec 3":          {func(r []byte) { r[0x40] = 3 }, "codec 3"},
		"empty":            {func(r []byte) { binary.LittleEndian.PutUint64(r[0x08:], 0) }, "0 bytes is stored with LZ4B"},
		"no room for data": {func(r []byte) { binary.LittleEndian.PutUint64(r[0x18:], 31) }, "no room for its LZ4B blocks"},
	} {
		nup := testnup.Build(packages)
		// the files in the order of their names: exefs/main, exefs/main.npdm, romfs/large.bin,
		// romfs/small.bin...; small.bin is found by its size
		for i := 0; i < 5; i++ {
			setNupFile(nup, 1, i, func(record []byte) {
				if binary.LittleEndian.Uint64(record[0x08:]) == uint64(len(lz4bData())) {
					c.change(record)
				}
			})
		}
		if _, err := ReadNup(writeNup(t, nup)); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
