package switchfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// checkCardLayout checks what the tools that look at a card read of its header and layout
// (#177): the secure partition starts where the header says (0x104, 0x18C) and ends the card,
// whose end is told at 0x118; the size of the root header is in whole pages at 0x138 and its
// hash at 0x140; partitions and files sit on whole pages and do not overlap; and each HFS0
// entry holds the hash of its start.
func checkCardLayout(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data[0x100:0x104]) != "HEAD" {
		t.Fatalf("%s: no card header", filepath.Base(path))
	}
	u32 := func(at int) int64 { return int64(binary.LittleEndian.Uint32(data[at:])) }
	u64 := func(at int) int64 { return int64(binary.LittleEndian.Uint64(data[at:])) }
	rootOffset := u64(0x130)
	root, err := readHfs0Header(bytes.NewReader(data), rootOffset)
	if err != nil {
		t.Fatalf("%s: %v", filepath.Base(path), err)
	}
	if int64(len(data))%cardPage != 0 || rootOffset%cardPage != 0 {
		t.Fatalf("%s: not on whole pages", filepath.Base(path))
	}
	checkEntries := func(h *hfs0Header, what string) {
		end := h.dataStart
		for i := 0; i < h.count; i++ {
			start, size := h.dataStart+h.entryOffset(i), h.entrySize(i)
			if start < end {
				t.Fatalf("%s: %s %s overlaps", filepath.Base(path), what, h.name(i))
			}
			end = start + size
			entry := h.entry(i)
			hashed := int64(binary.LittleEndian.Uint32(entry[20:24]))
			if hashed == 0 || hashed > size || sha256.Sum256(data[start:start+hashed]) != [32]byte(entry[32:64]) {
				t.Fatalf("%s: %s %s has no right hash", filepath.Base(path), what, h.name(i))
			}
		}
	}
	checkEntries(root, "partition")
	var secureStart, secureEnd int64 = -1, 0
	last := int64(0)
	for i := 0; i < root.count; i++ {
		start, size := root.dataStart+root.entryOffset(i), root.entrySize(i)
		if start%cardPage != 0 || size%cardPage != 0 {
			t.Fatalf("%s: partition %s not on whole pages", filepath.Base(path), root.name(i))
		}
		if start+size > last {
			last = start + size
		}
		if root.name(i) == "secure" {
			secureStart, secureEnd = start, start+size
			secure, err := readHfs0Header(bytes.NewReader(data), start)
			if err != nil {
				t.Fatal(err)
			}
			checkEntries(secure, "file")
		}
	}
	if secureStart < 0 || secureEnd != last || last != int64(len(data)) {
		t.Fatalf("%s: the secure partition does not end the card", filepath.Base(path))
	}
	if u32(0x104) != secureStart/cardPage || u32(0x18C) != secureStart/cardPage || u32(0x118) != (int64(len(data))-1)/cardPage {
		t.Fatalf("%s: the header does not tell the layout", filepath.Base(path))
	}
	hashed := u64(0x138)
	if hashed != alignedCardPage(int64(len(root.raw))) || sha256.Sum256(data[rootOffset:rootOffset+hashed]) != [32]byte(data[0x140:0x160]) {
		t.Fatalf("%s: the hash of the root header does not match", filepath.Base(path))
	}
}

// A card keeps its header, with its layout told right, through every way of writing one: an
// game split from a SuperXCI, an XCZ and the XCI it gives back, an XCI made from an NSP and a
// card with more titles packed in (#177).
func TestCardHeaderMatchesItsLayout(t *testing.T) {
	initNszKeys(t, "")
	folder := t.TempDir()
	one, two, three := [16]byte{0xd1}, [16]byte{0xd2}, [16]byte{0xd3}
	game := syntheticTitle(t, folder, 0x0100000000040000, ContentMetaType_Application, 0, map[[16]byte][]byte{one: []byte("the game")}, map[[16]byte]byte{one: 1}, ".nsp")
	update := syntheticTitle(t, folder, 0x0100000000040800, ContentMetaType_Patch, 65536, map[[16]byte][]byte{two: []byte("its update")}, map[[16]byte]byte{two: 1}, ".nsp")
	dlc := syntheticTitle(t, folder, 0x0100000000041001, ContentMetaType_AddOnContent, 0, map[[16]byte][]byte{three: []byte("its DLC")}, map[[16]byte]byte{three: 2}, ".nsp")
	card := filepath.Join(folder, "Super.xci")
	writeCard(t, card, []string{game, update, dlc})
	ctx := context.Background()

	// a SuperXCI with one game: the game splits as a card
	plan, err := PlanSplit(card)
	if err != nil {
		t.Fatal(err)
	}
	split := 0
	for i, part := range plan.Parts {
		if part.Cartridge {
			target := filepath.Join(folder, "game.xci")
			if err := WriteSplitPart(ctx, card, part, target, nil); err != nil {
				t.Fatalf("part %d: %v", i, err)
			}
			checkCardLayout(t, target)
			split++
		}
	}
	if split != 1 {
		t.Fatalf("one game card: %+v", plan)
	}

	// an XCZ, and the XCI it gives back
	real := writeCardXci(t, folder)
	original, _ := os.ReadFile(real)
	xcz := filepath.Join(folder, "Game.xcz")
	if _, err := CompressGame(ctx, real, xcz, CompressOptions{}); err != nil {
		t.Fatal(err)
	}
	checkCardLayout(t, xcz)
	xci := filepath.Join(folder, "Back.xci")
	if err := DecompressNsz(ctx, xcz, xci, nil); err != nil {
		t.Fatal(err)
	}
	checkCardLayout(t, xci)
	back, _ := os.ReadFile(xci)
	if !bytes.Equal(back[:0x100], original[:0x100]) || !bytes.Equal(back[0x200:0xF000], original[0x200:0xF000]) {
		t.Fatal("the signature and the area up to the root partition are kept")
	}

	converted := filepath.Join(folder, "Converted.xci")
	if err := ConvertNspToXci(ctx, game, converted, nil); err != nil {
		t.Fatal(err)
	}
	checkCardLayout(t, converted)

	packed := filepath.Join(folder, "Packed.xci")
	if _, _, err := PackIntoCard(ctx, real, []string{writeTitleNsp(t, folder, 0x0100000000010800, 65536, ContentMetaType_Patch, 1)}, packed, nil); err != nil {
		t.Fatal(err)
	}
	checkCardLayout(t, packed)
}

// sameCardPrefix tells whether two cards have the same header and area up to the root
// partition, but for what the header tells of the layout (see sealCard).
func sameCardPrefix(a, b []byte) bool {
	if len(a) < 0xF000 || len(b) < 0xF000 {
		return false
	}
	x, y := bytes.Clone(a[:0xF000]), bytes.Clone(b[:0xF000])
	for _, field := range [][2]int{{0x104, 0x108}, {0x118, 0x11C}, {0x130, 0x160}, {0x18C, 0x190}} {
		clear(x[field[0]:field[1]])
		clear(y[field[0]:field[1]])
	}
	return bytes.Equal(x, y)
}
