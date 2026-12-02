package jukebox

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// The packages games keep their files in. A source in one of them names the package (Source.Pack),
// where the packed file starts in the RomFS file (Offset, Size) and, for a package that holds many
// sounds in one packed file, where the sound is once the file is unpacked (Inner, InnerSize).
const (
	packPak      = "pak"      // an Unreal Engine .pak: Offset is the entry, its blocks are zlib
	packUnity    = "unityfs"  // a Unity AssetBundle: Inner is the sound in its unpacked data
	packNxOpusUE = "ue-opus"  // an Unreal .ubulk of Switch Opus frames without their header
	maxUnpacked  = 512 << 20  // a packed file bigger than this unpacked is not read
	maxBundles   = 4000       // at most this many bundles are unpacked to find their sounds
	bundleBudget = 1536 << 20 // at most this many unpacked bytes of bundles are looked at
	otherBudget  = 384 << 20  // of which bundles whose name tells nothing of sound
)

// names that tell a bundle or a packed file holds sound
var soundPattern = regexp.MustCompile(`(?i)(bgm|music|sound|audio|snd|voice|song|stream|jingle|sfx|(^|[/_])se[_/]|wwise|fmod)`)

// soundName tells whether the name of a file says it holds sound (Unity's StreamingAssets folder
// does not).
func soundName(name string) bool {
	return soundPattern.MatchString(strings.ReplaceAll(strings.ToLower(name), "streamingassets", ""))
}

// ---- FromSoftware BHD5 / BDT ----

// bhd5Sources lists the sounds of the .bdt next to a BHD5 index (Dark Souls): its entries are
// buckets of (hash, size, offset) and hold FMOD banks among models and textures.
func bhd5Sources(f switchfs.RomfsFile, byPath map[string]switchfs.RomfsFile, r io.ReaderAt) []Source {
	if f.Size < 0x20 || f.Size > 64<<20 {
		return nil
	}
	data, ok := byPath[strings.TrimSuffix(strings.ToLower(f.Path), strings.ToLower(path.Ext(f.Path)))+".bdt"]
	if !ok {
		return nil
	}
	b := make([]byte, f.Size)
	if n, _ := readFile(r, f, b, 0); uint64(n) < f.Size || string(b[:4]) != "BHD5" {
		return nil
	}
	le := binary.LittleEndian
	buckets := uint64(le.Uint32(b[0x10:]))
	at := uint64(le.Uint32(b[0x18:]))
	if buckets == 0 || at+buckets*16 > uint64(len(b)) {
		return nil
	}
	name := strings.TrimSuffix(path.Base(data.Path), path.Ext(data.Path))
	var out []Source
	head := make([]byte, 16)
	for i := uint64(0); i < buckets; i++ {
		count := uint64(le.Uint32(b[at+i*16:]))
		entries := uint64(le.Uint32(b[at+i*16+8:]))
		if entries+count*16 > uint64(len(b)) {
			return out
		}
		for k := uint64(0); k < count; k++ {
			e := b[entries+k*16:]
			size := uint64(le.Uint32(e[4:]))
			off := le.Uint64(e[8:])
			if size < minSoundFile || size > maxPiece || off+size > data.Size {
				continue
			}
			if n, _ := readFile(r, data, head, off); n < len(head) {
				continue
			}
			kind, ext := sniff(head, "")
			if kind == "" || ext == "" {
				continue
			}
			out = append(out, Source{Path: data.Path, Offset: off, Size: size, Ext: ext, Kind: kind + " in bdt",
				Name: fmt.Sprintf("%s %08x", name, le.Uint32(e))})
		}
	}
	return out
}

// ---- Unreal Engine .pak ----

// pakEntry is what the index of a .pak tells of one of its files.
type pakEntry struct {
	name   string
	offset uint64 // where its header is in the .pak; its data follows the header
	size   uint64 // stored
	usize  uint64 // unpacked
	method uint32 // 0: stored
	blocks [][2]uint64
	crypt  bool
	sound  bool // its name tells it is sound
}

// pakFooter finds the footer of a .pak: its version, its index and the names of its compressions;
// why, when it cannot be read.
func pakFooter(f switchfs.RomfsFile, r io.ReaderAt) (version uint32, index, indexSize uint64, methods []string, why string, ok bool) {
	if f.Size < 300 {
		return
	}
	tail := make([]byte, 300)
	if n, _ := readFile(r, f, tail, f.Size-300); n < 300 {
		return
	}
	i := bytes.LastIndex(tail, []byte{0xE1, 0x12, 0x6F, 0x5A})
	if i < 1 || i+44 > len(tail) {
		return
	}
	le := binary.LittleEndian
	version = le.Uint32(tail[i+4:])
	index, indexSize = le.Uint64(tail[i+8:]), le.Uint64(tail[i+16:])
	encrypted := version >= 4 && tail[i-1] != 0
	frozen := version == 9 && i+45 <= len(tail) && tail[i+44] != 0
	switch {
	case encrypted:
		why = "Unreal Engine, encrypted"
		return
	case version > 9:
		why = fmt.Sprintf("Unreal Engine, pak v%d", version)
		return
	case frozen:
		why = "Unreal Engine, frozen index"
		return
	case version < 3 || indexSize == 0 || indexSize > 256<<20 || index+indexSize > f.Size:
		why = "Unreal Engine, damaged"
		return
	}
	if version >= 8 {
		names := i + 44
		if version == 9 {
			names++
		}
		for k := 0; k < 5 && names+(k+1)*32 <= len(tail); k++ {
			s := tail[names+k*32 : names+(k+1)*32]
			methods = append(methods, strings.ToLower(string(bytes.TrimRight(s, "\x00"))))
		}
	} else {
		methods = []string{"zlib"}
	}
	for _, m := range methods {
		if m != "" && m != "zlib" {
			why = "Unreal Engine, " + m
		}
	}
	return version, index, indexSize, methods, why, true
}

// pakReader reads the entries of a .pak index, or the header of an entry, of one version.
type pakReader struct {
	b       []byte
	p       int
	version uint32
	small   bool // version 8 of 4.22 keeps the compression in a byte
	err     bool
}

func (pr *pakReader) need(n int) bool {
	if pr.err || n < 0 || pr.p+n > len(pr.b) {
		pr.err = true
		return false
	}
	return true
}

func (pr *pakReader) u8() uint8 {
	if !pr.need(1) {
		return 0
	}
	pr.p++
	return pr.b[pr.p-1]
}

func (pr *pakReader) u32() uint32 {
	if !pr.need(4) {
		return 0
	}
	pr.p += 4
	return binary.LittleEndian.Uint32(pr.b[pr.p-4:])
}

func (pr *pakReader) u64() uint64 {
	if !pr.need(8) {
		return 0
	}
	pr.p += 8
	return binary.LittleEndian.Uint64(pr.b[pr.p-8:])
}

func (pr *pakReader) str() string {
	n := int(int32(pr.u32()))
	switch {
	case n == 0:
		return ""
	case n < 0: // UTF-16
		if n < -4096 || !pr.need(-n*2) {
			pr.err = true
			return ""
		}
		var s strings.Builder
		for k := 0; k < -n-1; k++ {
			s.WriteRune(rune(binary.LittleEndian.Uint16(pr.b[pr.p+k*2:])))
		}
		pr.p += -n * 2
		return s.String()
	}
	if n > 4096 || !pr.need(n) {
		pr.err = true
		return ""
	}
	s := string(pr.b[pr.p : pr.p+n-1])
	pr.p += n
	return s
}

// entry reads an FPakEntry.
func (pr *pakReader) entry() pakEntry {
	var e pakEntry
	e.offset, e.size, e.usize = pr.u64(), pr.u64(), pr.u64()
	if pr.version >= 8 && pr.small {
		e.method = uint32(pr.u8())
	} else {
		e.method = pr.u32()
	}
	if pr.version <= 1 {
		pr.u64() // a time
	}
	if pr.need(20) {
		pr.p += 20 // a SHA-1
	}
	if pr.version >= 3 {
		if e.method != 0 {
			n := pr.u32()
			if n > 1<<20 {
				pr.err = true
				return e
			}
			for k := uint32(0); k < n && !pr.err; k++ {
				e.blocks = append(e.blocks, [2]uint64{pr.u64(), pr.u64()})
			}
		}
		e.crypt = pr.u8() != 0
		pr.u32() // the size of a block
	}
	return e
}

// pakEntries lists the files of a .pak whose index is not encrypted.
func pakEntries(f switchfs.RomfsFile, r io.ReaderAt) (entries []pakEntry, version uint32, small bool, methods []string) {
	version, index, size, methods, _, ok := pakFooter(f, r)
	if !ok {
		return nil, 0, false, nil
	}
	b := make([]byte, size)
	if n, _ := readFile(r, f, b, index); uint64(n) < size {
		return nil, 0, false, nil
	}
	read := func(small bool) ([]pakEntry, bool) {
		pr := &pakReader{b: b, version: version, small: small}
		mount := pr.str()
		count := pr.u32()
		if pr.err || count > 2_000_000 {
			return nil, false
		}
		mount = strings.TrimLeft(strings.ReplaceAll(mount, "../", ""), "/")
		list := make([]pakEntry, 0, count)
		for k := uint32(0); k < count; k++ {
			name := pr.str()
			e := pr.entry()
			if pr.err || e.offset+e.size > f.Size {
				return nil, false
			}
			e.name = mount + name
			list = append(list, e)
		}
		return list, true
	}
	if version == 8 {
		// version 8 was written two ways: try the byte first, the way most Switch games have it
		if list, ok := read(true); ok {
			return list, version, true, methods
		}
	}
	list, ok := read(false)
	if !ok {
		return nil, 0, false, nil
	}
	return list, version, false, methods
}

// pakMethod tells whether the compression of an entry can be read: stored, or zlib.
func pakMethod(e pakEntry, version uint32, methods []string) bool {
	if e.crypt {
		return false
	}
	if e.method == 0 {
		return true
	}
	if version < 8 {
		return e.method == 1 // zlib
	}
	i := int(e.method) - 1
	return i >= 0 && i < len(methods) && methods[i] == "zlib"
}

// pakSources lists the sounds of an Unreal Engine .pak: loose Wwise, Ogg or FMOD files, and the
// Switch Opus of the sound waves (.ubulk).
func pakSources(f switchfs.RomfsFile, r io.ReaderAt) []Source {
	entries, version, small, methods := pakEntries(f, r)
	if len(entries) == 0 {
		return nil
	}
	pack := fmt.Sprintf("%s%d", packPak, version)
	if small {
		pack += "b"
	}
	for i := range entries {
		entries[i].sound = soundName(entries[i].name)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].sound != entries[j].sound {
			return entries[i].sound
		}
		return entries[i].usize > entries[j].usize
	})
	var out []Source
	looked := 0
	for _, e := range entries {
		ext := strings.ToLower(path.Ext(e.name))
		if e.usize < minSoundFile || e.usize > maxUnpacked || looked >= maxSniffs/2 || !pakMethod(e, version, methods) {
			continue
		}
		// the bulk data of a sound wave: only in the folders of sound, textures have it too
		if ext == ".ubulk" && !e.sound || ext != ".ubulk" && notSound[ext] {
			continue
		}
		looked++
		head, err := pakRead(f, r, e.offset, version, small, 64<<10)
		if err != nil {
			continue
		}
		s := Source{Path: f.Path, Offset: e.offset, Size: e.usize, Pack: pack, Name: e.name}
		if kind, vext := sniff(head, ext); kind != "" && vext != "" {
			s.Ext, s.Kind = vext, kind+" in pak"
		} else if ext == ".ubulk" && rawNxOpus(head) {
			s.Ext, s.Kind, s.Pack = ".lopus", "switch opus in pak", pack+"+"+packNxOpusUE
		} else {
			continue
		}
		out = append(out, s)
	}
	return out
}

// pakRead unpacks the file of a .pak entry, up to limit bytes (0: all of it).
func pakRead(f switchfs.RomfsFile, r io.ReaderAt, offset uint64, version uint32, small bool, limit int) ([]byte, error) {
	var e pakEntry
	var pr *pakReader
	// the header of an entry with many blocks is long: read more when the first read is short
	for _, n := range []int{64 << 10, 4 << 20} {
		head := make([]byte, n)
		got, _ := readFile(r, f, head, offset)
		pr = &pakReader{b: head[:got], version: version, small: small}
		if e = pr.entry(); !pr.err {
			break
		}
	}
	if pr.err {
		return nil, errors.New("bad pak entry")
	}
	if e.usize > maxUnpacked {
		return nil, errors.New("pak entry too big")
	}
	want := e.usize
	if limit > 0 && uint64(limit) < want {
		want = uint64(limit)
	}
	if e.method == 0 {
		b := make([]byte, want)
		_, err := readFile(r, f, b, offset+uint64(pr.p))
		return b, err
	}
	out := make([]byte, 0, want)
	for _, bl := range e.blocks {
		start, end := bl[0], bl[1]
		if version < 5 { // the blocks were where they are in the .pak, not from the entry
			start -= offset
			end -= offset
		}
		if end < start || end-start > 64<<20 || offset+end > f.Size {
			return nil, errors.New("bad pak block")
		}
		raw := make([]byte, end-start)
		if _, err := readFile(r, f, raw, offset+start); err != nil {
			return nil, err
		}
		zr, err := zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		d, err := io.ReadAll(io.LimitReader(zr, int64(want)-int64(len(out))))
		zr.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, d...)
		if uint64(len(out)) >= want {
			break
		}
	}
	return out, nil
}

// ---- Switch Opus without its header (Unreal Engine sound waves) ----

// rawNxOpus tells whether data starts with frames of Switch Opus: each a big-endian size, a final
// range and an Opus packet.
func rawNxOpus(b []byte) bool {
	p, frames := 0, 0
	toc := byte(0)
	for p+9 <= len(b) && frames < 4 {
		size := int(binary.BigEndian.Uint32(b[p:]))
		if size < 2 || size > 0x2000 {
			return false
		}
		// every packet of a stream has the same configuration and channels
		if frames == 0 {
			toc = b[p+8] & 0xFC
		} else if b[p+8]&0xFC != toc {
			return false
		}
		p += 8 + size
		frames++
	}
	return frames >= 2
}

// nxOpusFrames are the frames of Switch Opus in data, without the zeros Unreal pads its chunks
// (of 256 KiB) with.
func nxOpusFrames(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for p := 0; p+8 <= len(b); {
		size := int(binary.BigEndian.Uint32(b[p:]))
		if size >= 2 && size <= 0x2000 && p+8+size <= len(b) {
			out = append(out, b[p:p+8+size]...)
			p += 8 + size
			continue
		}
		// zeros up to the next chunk, then frames again
		next := -1
		for _, align := range []int{0x40000, 0x20000, 0x10000, 0x8000, 0x1000} {
			q := (p + align - 1) / align * align
			if q+8 <= len(b) && q > p && allZero(b[p:q]) {
				if s := int(binary.BigEndian.Uint32(b[q:])); s >= 2 && s <= 0x2000 {
					next = q
					break
				}
			}
		}
		if next < 0 {
			break
		}
		p = next
	}
	return out
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// nxOpusWithHeader puts the header vgmstream reads (.lopus) before the frames of Switch Opus.
func nxOpusWithHeader(b []byte) []byte {
	frames := nxOpusFrames(b)
	channels := byte(1)
	if len(frames) > 8 && frames[8]&0x04 != 0 { // the TOC of the first packet: stereo
		channels = 2
	}
	h := make([]byte, 0x28)
	le := binary.LittleEndian
	le.PutUint32(h[0:], 0x80000001)
	le.PutUint32(h[4:], 0x18)
	h[9] = channels
	le.PutUint32(h[0xC:], 48000)
	le.PutUint32(h[0x10:], 0x20)
	le.PutUint32(h[0x20:], 0x80000004)
	le.PutUint32(h[0x24:], uint32(len(frames)))
	return append(h, frames...)
}

// ---- Spike Chunsoft .tp ----

type tpEntry struct {
	name         string
	offset, size uint64
}

// tpEntries lists the files of a .tp package (Danganronpa): "TP", a version, the end of the
// index and a count, then a name (its length in a byte), an offset, a size and an MD5 for each.
func tpEntries(f switchfs.RomfsFile, r io.ReaderAt) []tpEntry {
	head := make([]byte, 11)
	if n, _ := readFile(r, f, head, 0); n < 11 || string(head[:3]) != "TP\x01" {
		return nil
	}
	end := uint64(binary.LittleEndian.Uint32(head[3:]))
	count := binary.LittleEndian.Uint32(head[7:])
	if end > f.Size || end > 64<<20 || count == 0 {
		return nil
	}
	b := make([]byte, end+32)
	n, _ := readFile(r, f, b, 0)
	b = b[:n]
	var out []tpEntry
	for p, k := 11, uint32(0); k < count; k++ {
		if p >= len(b) {
			break
		}
		l := int(b[p])
		if p+1+l+24 > len(b) {
			break
		}
		e := tpEntry{name: string(b[p+1 : p+1+l])}
		p += 1 + l
		e.offset = uint64(binary.LittleEndian.Uint32(b[p:]))
		e.size = uint64(binary.LittleEndian.Uint32(b[p+4:]))
		p += 24
		if e.offset+e.size > f.Size {
			continue
		}
		out = append(out, e)
	}
	return out
}

// ---- Unity AssetBundles (UnityFS) ----

// a bundle to look into: a file of the RomFS, or a piece of one (a .tp)
type bundle struct {
	file         switchfs.RomfsFile
	offset, size uint64
	name         string
	sound        bool
}

// unityUnpack unpacks the data of a UnityFS bundle: the files it keeps, one after the other.
func unityUnpack(r io.ReaderAt, base, size uint64) ([]byte, error) {
	head := make([]byte, 128)
	if size < 64 {
		return nil, errors.New("not a bundle")
	}
	if n, _ := r.ReadAt(head, int64(base)); n < 64 || string(head[:8]) != "UnityFS\x00" {
		return nil, errors.New("not a bundle")
	}
	be := binary.BigEndian
	version := be.Uint32(head[8:])
	p := 12
	for k := 0; k < 2; k++ { // two strings: the version of the format and of Unity
		i := bytes.IndexByte(head[p:], 0)
		if i < 0 {
			return nil, errors.New("bad bundle")
		}
		p += i + 1
	}
	if p+20 > len(head) {
		return nil, errors.New("bad bundle")
	}
	total := be.Uint64(head[p:])
	infoPacked := uint64(be.Uint32(head[p+8:]))
	infoSize := uint64(be.Uint32(head[p+12:]))
	flags := be.Uint32(head[p+16:])
	p += 20
	if version >= 7 {
		p = (p + 15) &^ 15
	}
	if total > size || infoPacked > 16<<20 || infoSize > 64<<20 {
		return nil, errors.New("bad bundle")
	}
	infoAt := uint64(p)
	if flags&0x80 != 0 {
		infoAt = total - infoPacked
	}
	packed := make([]byte, infoPacked)
	if _, err := r.ReadAt(packed, int64(base+infoAt)); err != nil {
		return nil, err
	}
	info, err := unityBlock(packed, int(infoSize), flags&0x3F)
	if err != nil {
		return nil, err
	}
	if len(info) < 20 {
		return nil, errors.New("bad bundle")
	}
	count := int(be.Uint32(info[16:]))
	if count < 0 || 20+count*10 > len(info) {
		return nil, errors.New("bad bundle")
	}
	dataAt := uint64(p)
	if flags&0x80 == 0 {
		dataAt += infoPacked
	}
	if flags&0x200 != 0 {
		dataAt = (dataAt + 15) &^ 15
	}
	var unpacked uint64
	for k := 0; k < count; k++ {
		unpacked += uint64(be.Uint32(info[20+k*10:]))
	}
	if unpacked > maxUnpacked {
		return nil, errors.New("bundle too big")
	}
	out := make([]byte, 0, unpacked)
	for k := 0; k < count; k++ {
		e := info[20+k*10:]
		usize, csize, bflags := be.Uint32(e), be.Uint32(e[4:]), be.Uint16(e[8:])
		if dataAt+uint64(csize) > size {
			return nil, errors.New("bad bundle block")
		}
		raw := make([]byte, csize)
		if _, err := r.ReadAt(raw, int64(base+dataAt)); err != nil {
			return nil, err
		}
		dataAt += uint64(csize)
		d, err := unityBlock(raw, int(usize), uint32(bflags&0x3F))
		if err != nil {
			return nil, err
		}
		out = append(out, d...)
	}
	return out, nil
}

// unityBlock unpacks a block of a bundle: stored or LZ4 (LZMA is not read).
func unityBlock(b []byte, size int, method uint32) ([]byte, error) {
	switch method {
	case 0:
		return b, nil
	case 2, 3:
		return switchfs.LZ4Block(b, size)
	}
	return nil, errors.New("bundle compression not supported")
}

// soundsIn finds the sounds kept whole in unpacked data: FSB5 banks (Unity's AudioClips) and CRI
// HCA files.
func soundsIn(b []byte) (out []Source) {
	for i := 0; ; {
		j := bytes.Index(b[i:], []byte("FSB5"))
		if j < 0 {
			break
		}
		p := i + j
		i = p + 4
		if size, ok := fsb5Size(b[p:], uint64(len(b)-p)); ok {
			out = append(out, Source{Inner: uint64(p), InnerSize: size, Ext: ".fsb", Kind: "fsb5"})
			i = p + int(size)
		}
	}
	for _, magic := range [][]byte{[]byte("HCA\x00"), {0xC8, 0xC3, 0xC1, 0x00}} {
		for i := 0; ; {
			j := bytes.Index(b[i:], magic)
			if j < 0 {
				break
			}
			p := i + j
			i = p + 4
			if size, ok := hcaSize(b[p:]); ok {
				out = append(out, Source{Inner: uint64(p), InnerSize: size, Ext: ".hca", Kind: "cri hca"})
				i = p + int(size)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Inner < out[j].Inner })
	return out
}

// fsb5Size is the size of the FSB5 bank at the start of b, when its header makes sense.
func fsb5Size(b []byte, limit uint64) (uint64, bool) {
	if len(b) < 0x3C || string(b[:4]) != "FSB5" {
		return 0, false
	}
	le := binary.LittleEndian
	version := le.Uint32(b[4:])
	samples := le.Uint32(b[8:])
	size := uint64(0x40)
	if version == 1 {
		size = 0x3C
	}
	data := uint64(le.Uint32(b[20:]))
	size += uint64(le.Uint32(b[12:])) + uint64(le.Uint32(b[16:])) + data
	if version > 1 || samples == 0 || samples > 10000 || data == 0 || size > limit {
		return 0, false
	}
	return size, true
}

// hcaSize is the size of the HCA file at the start of b: its header and its blocks.
func hcaSize(b []byte) (uint64, bool) {
	if len(b) < 0x40 {
		return 0, false
	}
	be := binary.BigEndian
	chunk := func(p int) string {
		if p+4 > len(b) {
			return ""
		}
		return string([]byte{b[p] & 0x7F, b[p+1] & 0x7F, b[p+2] & 0x7F, b[p+3] & 0x7F})
	}
	version := be.Uint16(b[4:])
	header := uint64(be.Uint16(b[6:]))
	if version < 0x100 || version > 0x400 || header < 0x20 || header > 0x1000 || chunk(8) != "fmt\x00" {
		return 0, false
	}
	blocks := uint64(be.Uint32(b[0x10:]))
	var blockSize uint64
	switch chunk(0x18) {
	case "comp", "dec\x00":
		blockSize = uint64(be.Uint16(b[0x1C:]))
	}
	size := header + blocks*blockSize
	if blocks == 0 || blockSize == 0 || size > uint64(len(b)) || size < minSoundFile {
		return 0, false
	}
	return size, true
}

// bundleSources unpacks the bundles found in the RomFS, the ones named for sound first, and lists
// the sounds in them.
func bundleSources(bundles []bundle, r io.ReaderAt) []Source {
	for i := range bundles {
		bundles[i].sound = soundName(bundles[i].name)
	}
	sort.SliceStable(bundles, func(i, j int) bool {
		if bundles[i].sound != bundles[j].sound {
			return bundles[i].sound
		}
		return bundles[i].size > bundles[j].size
	})
	var out []Source
	var spent, other uint64
	for k, b := range bundles {
		if k >= maxBundles || spent >= bundleBudget {
			break
		}
		named := b.sound
		if !named && other >= otherBudget {
			break
		}
		data, err := unityUnpack(io.NewSectionReader(r, int64(b.file.Offset+b.offset), int64(b.size)), 0, b.size)
		if err != nil {
			continue
		}
		spent += uint64(len(data))
		if !named {
			other += uint64(len(data))
		}
		for _, s := range soundsIn(data) {
			s.Path, s.Offset, s.Size, s.Pack, s.Name = b.file.Path, b.offset, b.size, packUnity, b.name
			s.Kind += " in bundle"
			out = append(out, s)
		}
	}
	return out
}

// Unread is a kind of file of a game whose music was not found: what the biggest files are, to
// tell which packages the jukebox does not read yet.
type Unread struct {
	Ext  string `json:"ext"`
	Size uint64 `json:"size"`
	Note string `json:"note,omitempty"`
}

// unreadFiles are the four kinds of files that take the most room in a game.
func unreadFiles(files []switchfs.RomfsFile, r io.ReaderAt) []Unread {
	byExt := map[string]*Unread{}
	biggest := map[string]switchfs.RomfsFile{}
	for _, f := range files {
		ext := strings.ToLower(path.Ext(f.Path))
		u := byExt[ext]
		if u == nil {
			u = &Unread{Ext: ext}
			byExt[ext] = u
		}
		u.Size += f.Size
		if f.Size > biggest[ext].Size {
			biggest[ext] = f
		}
	}
	var out []Unread
	for _, u := range byExt {
		if u.Size >= 1<<20 {
			out = append(out, *u)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Size > out[j].Size })
	if len(out) > 4 {
		out = out[:4]
	}
	for i := range out {
		f := biggest[out[i].Ext]
		head := make([]byte, 16)
		readFile(r, f, head, 0)
		switch {
		case out[i].Ext == ".pak":
			if _, _, _, _, why, ok := pakFooter(f, r); why != "" || ok {
				out[i].Note = why
				if why == "" {
					out[i].Note = "Unreal Engine"
				}
			}
		case out[i].Ext == ".ucas" || out[i].Ext == ".utoc":
			out[i].Note = "Unreal Engine IoStore"
		case out[i].Ext == ".bdt" || out[i].Ext == ".bhd5":
			out[i].Note = "FromSoftware"
		case string(head[:8]) == "UnityFS\x00":
			out[i].Note = "Unity"
		case out[i].Ext == ".mp4" || out[i].Ext == ".webm" || out[i].Ext == ".usm" || out[i].Ext == ".bk2" || out[i].Ext == ".mov":
			out[i].Note = "video"
		case out[i].Ext == ".assets" || out[i].Ext == ".ress" || out[i].Ext == ".resource":
			out[i].Note = "Unity"
		}
		if out[i].Ext == "" {
			out[i].Ext = path.Base(f.Path)
		}
	}
	return out
}

// unpackSource is the file vgmstream reads for a source in a package.
func unpackSource(files []switchfs.RomfsFile, g io.ReaderAt, s Source) ([]byte, error) {
	var file *switchfs.RomfsFile
	for i, f := range files {
		if f.Path == s.Path {
			file = &files[i]
			break
		}
	}
	if file == nil || s.Offset > file.Size {
		return nil, fmt.Errorf("%s is not in the game", s.Path)
	}
	pack, wrap, _ := strings.Cut(s.Pack, "+")
	var data []byte
	switch {
	case strings.HasPrefix(pack, packPak):
		v := strings.TrimSuffix(strings.TrimPrefix(pack, packPak), "b")
		var version uint32
		fmt.Sscan(v, &version)
		d, err := pakRead(*file, g, s.Offset, version, strings.HasSuffix(pack, "b"), 0)
		if err != nil {
			return nil, err
		}
		data = d
	case pack == packUnity:
		if s.Offset+s.Size > file.Size {
			return nil, errors.New("bad bundle")
		}
		d, err := unityUnpack(io.NewSectionReader(g, int64(file.Offset+s.Offset), int64(s.Size)), 0, s.Size)
		if err != nil {
			return nil, err
		}
		data = d
	default:
		return nil, fmt.Errorf("unknown package %q", s.Pack)
	}
	if s.InnerSize > 0 {
		if s.Inner+s.InnerSize > uint64(len(data)) {
			return nil, errors.New("the sound is not in its package")
		}
		data = data[s.Inner : s.Inner+s.InnerSize]
	}
	if wrap == packNxOpusUE {
		data = nxOpusWithHeader(data)
	}
	return data, nil
}
