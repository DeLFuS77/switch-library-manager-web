package jukebox

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"sort"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// place lays files one after the other, as in a RomFS.
func place(names []string, data [][]byte) ([]switchfs.RomfsFile, *bytes.Reader) {
	var all []byte
	var files []switchfs.RomfsFile
	for i, name := range names {
		files = append(files, switchfs.RomfsFile{Path: name, Offset: uint64(len(all)), Size: uint64(len(data[i]))})
		all = append(all, data[i]...)
	}
	return files, bytes.NewReader(all)
}

func fsb5Bank(data int) []byte {
	b := make([]byte, 0x3C+8+data)
	copy(b, "FSB5")
	le := binary.LittleEndian
	le.PutUint32(b[4:], 1)
	le.PutUint32(b[8:], 1)
	le.PutUint32(b[12:], 8)
	le.PutUint32(b[20:], uint32(data))
	for i := 0x44; i < len(b); i++ {
		b[i] = byte(i)
	}
	return b
}

func hcaFile() []byte {
	b := make([]byte, 0x60+100*0x200)
	copy(b, "HCA\x00")
	be := binary.BigEndian
	be.PutUint16(b[4:], 0x200)
	be.PutUint16(b[6:], 0x60)
	copy(b[8:], "fmt\x00")
	be.PutUint32(b[0x10:], 100)
	copy(b[0x18:], "comp")
	be.PutUint16(b[0x1C:], 0x200)
	return b
}

// unityBundle makes a UnityFS bundle of one stored block.
func unityBundle(data []byte) []byte {
	be := binary.BigEndian
	h := []byte("UnityFS\x00")
	h = be.AppendUint32(h, 7)
	h = append(h, "5.x.x\x002020.1.17f1\x00"...)
	info := make([]byte, 16)
	info = be.AppendUint32(info, 1)
	info = be.AppendUint32(info, uint32(len(data)))
	info = be.AppendUint32(info, uint32(len(data)))
	info = be.AppendUint16(info, 0)
	info = be.AppendUint32(info, 0)
	p := len(h) + 20
	p = (p + 15) &^ 15
	total := p + len(info) + len(data)
	h = be.AppendUint64(h, uint64(total))
	h = be.AppendUint32(h, uint32(len(info)))
	h = be.AppendUint32(h, uint32(len(info)))
	h = be.AppendUint32(h, 0x40)
	for len(h) < p {
		h = append(h, 0)
	}
	return append(append(h, info...), data...)
}

func TestUnityBundlesInATpPackage(t *testing.T) {
	inner := append(append(append(make([]byte, 100), fsb5Bank(40000)...), make([]byte, 33)...), hcaFile()...)
	ab := unityBundle(inner)
	// a .tp: its index, then the bundle
	name := "Switch/all/bgm/bgm_001.ab"
	index := []byte("TP\x01")
	end := 11 + 1 + len(name) + 24
	index = binary.LittleEndian.AppendUint32(index, uint32(end))
	index = binary.LittleEndian.AppendUint32(index, 1)
	index = append(index, byte(len(name)))
	index = append(index, name...)
	index = binary.LittleEndian.AppendUint32(index, uint32(end))
	index = binary.LittleEndian.AppendUint32(index, uint32(len(ab)))
	index = append(index, make([]byte, 16)...)
	tp := append(index, ab...)
	files, r := place([]string{"/Data/pack.tp", "/Data/loose.ab"}, [][]byte{tp, unityBundle(fsb5Bank(30000))})
	sources := findSources(files, r)
	if len(sources) != 3 {
		t.Fatalf("found %d sources, want 3: %+v", len(sources), sources)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].Kind+sources[i].Path < sources[j].Kind+sources[j].Path })
	want := map[string][]byte{"cri hca in bundle": hcaFile(), "fsb5 in bundle/Data/loose.ab": fsb5Bank(30000), "fsb5 in bundle/Data/pack.tp": fsb5Bank(40000)}
	for _, s := range sources {
		key := s.Kind
		if s.Ext == ".fsb" {
			key += s.Path
		}
		got, err := unpackSource(files, r, s)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if !bytes.Equal(got, want[key]) {
			t.Errorf("%s: unpacked %d bytes, not the sound", key, len(got))
		}
	}
	if sources[0].Name != name {
		t.Errorf("the sound is named %q, want the name of its bundle", sources[0].Name)
	}
}

func TestBhd5Sources(t *testing.T) {
	ogg := append([]byte("OggS"), make([]byte, 20000)...)
	bdt := append(make([]byte, 64), ogg...)
	bdt = append(bdt, make([]byte, 30000)...) // not sound
	le := binary.LittleEndian
	bhd := make([]byte, 0x20)
	copy(bhd, "BHD5")
	le.PutUint32(bhd[0x10:], 1)
	le.PutUint32(bhd[0x18:], 0x20)
	bucket := le.AppendUint32(nil, 2)
	bucket = le.AppendUint32(bucket, 0)
	bucket = le.AppendUint64(bucket, 0x30)
	bhd = append(bhd, bucket...)
	entry := func(hash, size uint32, off uint64) []byte {
		e := le.AppendUint32(nil, hash)
		e = le.AppendUint32(e, size)
		return le.AppendUint64(e, off)
	}
	bhd = append(bhd, entry(0xABCD, uint32(len(ogg)), 64)...)
	bhd = append(bhd, entry(0x1234, 30000, uint64(64+len(ogg)))...)
	files, r := place([]string{"/dvdbnd0.bhd5", "/dvdbnd0.bdt"}, [][]byte{bhd, bdt})
	sources := findSources(files, r)
	if len(sources) != 1 || sources[0].Path != "/dvdbnd0.bdt" || sources[0].Offset != 64 || sources[0].Kind != "ogg in bdt" {
		t.Fatalf("sources = %+v", sources)
	}
}

// nxFrames makes frames of Switch Opus: a big-endian size, a final range and a packet.
func nxFrames(n int) []byte {
	var b []byte
	for i := 0; i < n; i++ {
		b = binary.BigEndian.AppendUint32(b, 40)
		b = append(b, 0, 0, 0, 0)
		packet := make([]byte, 40)
		packet[0] = 0xFC // CELT, stereo
		packet[1] = byte(i)
		b = append(b, packet...)
	}
	return b
}

func TestNxOpusOfUnreal(t *testing.T) {
	// two chunks: frames, zeros to the next chunk, frames
	data := nxFrames(10)
	data = append(data, make([]byte, 0x1000-len(data))...)
	data = append(data, nxFrames(5)...)
	data = append(data, make([]byte, 100)...)
	if !rawNxOpus(data) {
		t.Fatal("frames of Switch Opus not recognised")
	}
	if rawNxOpus(make([]byte, 64)) || rawNxOpus([]byte("RIFF....WAVEfmt ")) {
		t.Error("data that is not Opus recognised as Opus")
	}
	out := nxOpusWithHeader(data)
	le := binary.LittleEndian
	if le.Uint32(out) != 0x80000001 || out[9] != 2 || le.Uint32(out[0x20:]) != 0x80000004 {
		t.Fatalf("bad header % x", out[:0x28])
	}
	if size := le.Uint32(out[0x24:]); int(size) != 15*48 || len(out) != 0x28+15*48 {
		t.Errorf("data size %d, length %d: the zeros between the chunks stay", size, len(out))
	}
}

// pakV8 makes a .pak of version 8 (compression in a byte), with a stored file and a zlib one.
func pakV8(t *testing.T, stored, packed []byte, storedName, packedName string) []byte {
	le := binary.LittleEndian
	header := func(size, usize uint64, method byte, blocks [][2]uint64, offset uint64) []byte {
		b := le.AppendUint64(nil, offset)
		b = le.AppendUint64(b, size)
		b = le.AppendUint64(b, usize)
		b = append(b, method)
		b = append(b, make([]byte, 20)...)
		if method != 0 {
			b = le.AppendUint32(b, uint32(len(blocks)))
			for _, bl := range blocks {
				b = le.AppendUint64(b, bl[0])
				b = le.AppendUint64(b, bl[1])
			}
		}
		b = append(b, 0)
		return le.AppendUint32(b, 0x10000)
	}
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	w.Write(packed)
	w.Close()
	var pak []byte
	off1 := uint64(len(pak))
	pak = append(pak, header(uint64(len(stored)), uint64(len(stored)), 0, nil, 0)...)
	pak = append(pak, stored...)
	off2 := uint64(len(pak))
	hsize := uint64(len(header(0, 0, 1, [][2]uint64{{0, 0}}, 0)))
	blocks := [][2]uint64{{hsize, hsize + uint64(z.Len())}}
	pak = append(pak, header(uint64(z.Len()), uint64(len(packed)), 1, blocks, 0)...)
	pak = append(pak, z.Bytes()...)
	str := func(s string) []byte { return append(le.AppendUint32(nil, uint32(len(s)+1)), append([]byte(s), 0)...) }
	index := str("../../../")
	index = le.AppendUint32(index, 2)
	index = append(index, str(storedName)...)
	index = append(index, header(uint64(len(stored)), uint64(len(stored)), 0, nil, off1)...)
	index = append(index, str(packedName)...)
	index = append(index, header(uint64(z.Len()), uint64(len(packed)), 1, blocks, off2)...)
	at := uint64(len(pak))
	pak = append(pak, index...)
	pak = append(pak, make([]byte, 17)...) // the key and the encrypted flag
	pak = le.AppendUint32(pak, 0x5A6F12E1)
	pak = le.AppendUint32(pak, 8)
	pak = le.AppendUint64(pak, at)
	pak = le.AppendUint64(pak, uint64(len(index)))
	pak = append(pak, make([]byte, 20)...)
	names := make([]byte, 5*32)
	copy(names, "Zlib")
	return append(pak, names...)
}

func TestUnrealPak(t *testing.T) {
	wem := make([]byte, 20000)
	copy(wem, "RIFF")
	copy(wem[8:], "WAVE")
	binary.LittleEndian.PutUint16(wem[20:], 0xFFFF)
	opus := append(nxFrames(400), make([]byte, 3000)...)
	pak := pakV8(t, wem, opus, "Game/Content/WwiseAudio/Switch/123.wem", "Game/Content/Audio/Music/mus_menu.ubulk")
	files, r := place([]string{"/Game/Content/Paks/Game-Switch.pak"}, [][]byte{pak})
	sources := findSources(files, r)
	if len(sources) != 2 {
		t.Fatalf("found %d sources: %+v", len(sources), sources)
	}
	for _, s := range sources {
		got, err := unpackSource(files, r, s)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		switch s.Ext {
		case ".wem":
			if !bytes.Equal(got, wem) {
				t.Error("the stored file is not unpacked whole")
			}
		case ".lopus":
			if s.File() != "Game/Content/Audio/Music/mus_menu.ubulk" || len(got) != 0x28+400*48 {
				t.Errorf("%s: %d bytes", s.File(), len(got))
			}
		default:
			t.Errorf("unexpected source %+v", s)
		}
	}
}

func TestAddTracksKeepsTheIDs(t *testing.T) {
	song := func(name string, score float64) Track {
		return Track{Name: name, Seconds: 120, Score: score, Source: Source{Path: "/" + name}}
	}
	have := addTracks(nil, []Track{song("a", 10), song("b", 30)})
	if have[0].Name != "b" || have[0].ID != 0 || have[1].ID != 1 {
		t.Fatalf("first tracks %+v", have)
	}
	have = addTracks(have, []Track{song("c", 50), song("a", 10)})
	if len(have) != 3 {
		t.Fatalf("a track found twice is kept once: %d tracks", len(have))
	}
	ids := map[string]int{}
	for _, tr := range have {
		ids[tr.Name] = tr.ID
	}
	if ids["a"] != 1 || ids["b"] != 0 || ids["c"] != 2 || have[0].Name != "c" {
		t.Errorf("tracks %+v", have)
	}
}
