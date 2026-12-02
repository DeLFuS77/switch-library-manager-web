// Package jukebox finds the music of a game in its RomFS, turns the track it picks into a small
// Opus file with vgmstream, and keeps those files in a small cache, for the game page and the
// full-screen jukebox of the library.
package jukebox

import (
	"bytes"
	"encoding/binary"
	"io"
	"path"
	"sort"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// Source is a piece of a file of the RomFS that vgmstream can read: a whole file (a BWAV, an Ogg,
// an FMOD bank…) or a part of one (an FSB5 inside a Unity resS, a WEM inside a Wwise package, a
// sound of a GameMaker data.win).
type Source struct {
	Path   string `json:"path"`   // the file in the RomFS
	Offset uint64 `json:"offset"` // where the piece is in the file
	Size   uint64 `json:"size"`
	Ext    string `json:"ext"`  // the extension vgmstream wants for it
	Kind   string `json:"kind"` // what it is ("bwav", "fsb5 in resS"…)
	// Companion: a file vgmstream reads next to it (the .acb of an .awb, for the names)
	Companion string `json:"companion,omitempty"`
	// Pack: the package the piece is packed in (packs.go); Inner and InnerSize: where the sound
	// is in the piece once unpacked, when the piece holds many
	Pack      string `json:"pack,omitempty"`
	Inner     uint64 `json:"inner,omitempty"`
	InnerSize uint64 `json:"innerSize,omitempty"`
	// Name: the name of the packed file, for a piece of a package
	Name string `json:"name,omitempty"`
}

// File is the name of the file the sound comes from: the packed one, or the file of the RomFS.
func (s Source) File() string {
	if s.Name != "" {
		return s.Name
	}
	return s.Path
}

// what the first bytes of a file tell
func sniff(head []byte, ext string) (kind, vext string) {
	has := func(s string) bool { return len(head) >= len(s) && string(head[:len(s)]) == s }
	switch {
	case has("FSTM"):
		return "bfstm", ".bfstm"
	case has("FWAV"):
		return "bfwav", ".bfwav"
	case has("BWAV"):
		return "bwav", ".bwav"
	case len(head) >= 4 && binary.LittleEndian.Uint32(head) == 0x80000001:
		return "opus", ".lopus"
	case has("OggS"):
		return "ogg", ".ogg"
	case has("fLaC"):
		return "flac", ".flac"
	case has("FSB5"):
		return "fsb5", ".fsb"
	case has("RIFF") && len(head) >= 12 && string(head[8:12]) == "FEV ":
		return "fmod bank", ".bank"
	case (has("RIFF") || has("RIFX")) && len(head) >= 12 && string(head[8:12]) == "WAVE":
		switch {
		case ext == ".at9":
			return "atrac9", ".at9"
		case ext == ".wem" || len(head) >= 22 && binary.LittleEndian.Uint16(head[20:]) == 0xFFFF:
			return "wwise", ".wem"
		}
		return "wav", ".wav"
	case has("AFS2"):
		return "cri awb", ".awb"
	case has("HCA\x00") || len(head) >= 4 && bytes.Equal(head[:4], []byte{0xC8, 0xC3, 0xC1, 0x00}):
		return "cri hca", ".hca"
	case len(head) >= 2 && head[0] == 0x80 && head[1] == 0x00 && ext == ".adx":
		return "cri adx", ".adx"
	case has("ID3") && ext == ".mp3":
		return "mp3", ".mp3"
	case has("AKPK"):
		return "wwise pck", ""
	case has("FORM") && (ext == ".win" || ext == ".dat" || ext == ".droid" || ext == ".ios" || ext == ".unx"):
		return "gamemaker", ""
	}
	switch ext {
	case ".ress", ".resource":
		return "unity ress", ""
	}
	return "", ""
}

// extensions that never hold sound: not even looked at
var notSound = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".dds": true, ".bntx": true, ".bfres": true, ".txt": true,
	".json": true, ".xml": true, ".csv": true, ".ttf": true, ".otf": true, ".lua": true, ".bfttf": true,
	".bflyt": true, ".bflan": true, ".szs": true, ".byml": true, ".bymlz": true, ".msbt": true,
	".bfsha": true, ".shader": true, ".dll": true, ".nro": true, ".nso": true, ".mp4": true, ".webm": true,
	".usm": true, ".bk2": true, ".bik": true, ".ini": true, ".cfg": true, ".yaml": true, ".yml": true,
	".html": true, ".css": true, ".js": true, ".fnt": true, ".atlas": true, ".skel": true, ".manifest": true,
	".assets": true, ".ucas": true, ".utoc": true, ".uasset": true, ".uexp": true, ".ubulk": true, ".umap": true,
	".zs": true, ".sarc": true, ".bars": true, ".bfsar": true, ".bfgrp": true, ".bnsh": true, ".nrr": true,
}

const (
	// a file smaller than this is a sound effect at most
	minSoundFile = 16 << 10
	// at most this many files are looked at by their first bytes
	maxSniffs = 30000
	// at most this many bytes of containers are read to find the pieces in them
	scanBudget = 2 << 30
	// a piece bigger than this is not taken (a whole game in a package)
	maxPiece = 768 << 20
)

// findSources lists the pieces of a RomFS that vgmstream can read.
func findSources(files []switchfs.RomfsFile, r io.ReaderAt) []Source {
	var out []Source
	byPath := map[string]switchfs.RomfsFile{}
	for _, f := range files {
		byPath[strings.ToLower(f.Path)] = f
	}
	sniffs := 0
	var budget uint64 = scanBudget
	var bundles []bundle
	// the biggest first: the music, and the containers worth reading
	sorted := append([]switchfs.RomfsFile(nil), files...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Size > sorted[j].Size })
	for _, f := range sorted {
		ext := strings.ToLower(path.Ext(f.Path))
		switch ext {
		case ".bhd5", ".bhd":
			// the index of a FromSoftware package: the sounds are in the .bdt of the same name
			out = append(out, bhd5Sources(f, byPath, r)...)
			continue
		case ".pak":
			out = append(out, pakSources(f, r)...)
			continue
		}
		if notSound[ext] || f.Size < minSoundFile || sniffs >= maxSniffs {
			continue
		}
		sniffs++
		head := make([]byte, 64)
		n, _ := readFile(r, f, head, 0)
		if string(head[:3]) == "TP\x01" {
			// a package of bundles (Danganronpa)
			for _, e := range tpEntries(f, r) {
				if strings.HasSuffix(strings.ToLower(e.name), ".ab") || strings.HasSuffix(strings.ToLower(e.name), ".bundle") {
					bundles = append(bundles, bundle{file: f, offset: e.offset, size: e.size, name: e.name})
				}
			}
			continue
		}
		if string(head[:8]) == "UnityFS\x00" {
			bundles = append(bundles, bundle{file: f, size: f.Size, name: f.Path})
			continue
		}
		kind, vext := sniff(head[:n], ext)
		if ext == ".ress" || ext == ".resource" {
			// a resS holds many clips, even when it starts with one
			kind = "unity ress"
		}
		switch kind {
		case "":
			continue
		case "wwise pck":
			if f.Size/64 <= budget {
				budget -= f.Size / 64 // only its tables are read
				out = append(out, wwisePack(f, r)...)
			}
		case "gamemaker":
			out = append(out, gameMaker(f, r)...)
		case "unity ress":
			if f.Size <= budget {
				budget -= f.Size
				out = append(out, unityFsb(f, r)...)
			}
		default:
			if f.Size > maxPiece {
				continue
			}
			s := Source{Path: f.Path, Size: f.Size, Ext: vext, Kind: kind}
			if kind == "cri awb" {
				// the names of its tracks are in the .acb of the same name
				acb := strings.TrimSuffix(strings.ToLower(f.Path), ext) + ".acb"
				if _, ok := byPath[acb]; ok {
					s.Companion = byPath[acb].Path
				}
			}
			out = append(out, s)
		}
	}
	return append(out, bundleSources(bundles, r)...)
}

// readFile reads a file of the RomFS from off.
func readFile(r io.ReaderAt, f switchfs.RomfsFile, p []byte, off uint64) (int, error) {
	if off >= f.Size {
		return 0, io.EOF
	}
	if uint64(len(p)) > f.Size-off {
		p = p[:f.Size-off]
	}
	return r.ReadAt(p, int64(f.Offset+off))
}

// unityFsb finds the FSB5 banks in a Unity resS: Unity keeps each AudioClip as an FSB5 there.
func unityFsb(f switchfs.RomfsFile, r io.ReaderAt) []Source {
	var out []Source
	const chunk = 16 << 20
	seen := map[uint64]bool{}
	buf := make([]byte, chunk)
	for at := uint64(0); at < f.Size; at += chunk - 32 {
		n, _ := readFile(r, f, buf, at)
		b := buf[:n]
		for i := 0; ; {
			j := bytes.Index(b[i:], []byte("FSB5"))
			if j < 0 {
				break
			}
			p := i + j
			i = p + 4
			off := at + uint64(p)
			size, ok := fsb5Size(b[p:], f.Size-off)
			if !ok || seen[off] {
				continue
			}
			seen[off] = true
			out = append(out, Source{Path: f.Path, Offset: off, Size: size, Ext: ".fsb", Kind: "fsb5 in resS"})
		}
		if uint64(n) < chunk {
			break
		}
	}
	return out
}

// wwisePack lists the streamed sounds (WEM) of a Wwise package (AKPK).
func wwisePack(f switchfs.RomfsFile, r io.ReaderAt) []Source {
	head := make([]byte, 0x1C)
	if n, _ := readFile(r, f, head, 0); n < len(head) {
		return nil
	}
	headerSize := uint64(binary.LittleEndian.Uint32(head[4:]))
	langs := uint64(binary.LittleEndian.Uint32(head[0xC:]))
	banks := uint64(binary.LittleEndian.Uint32(head[0x10:]))
	streams := uint64(binary.LittleEndian.Uint32(head[0x14:]))
	if headerSize > 64<<20 || headerSize > f.Size || streams < 4 {
		return nil
	}
	table := make([]byte, streams)
	if n, _ := readFile(r, f, table, 0x1C+langs+banks); uint64(n) < streams {
		return nil
	}
	count := uint64(binary.LittleEndian.Uint32(table))
	if count == 0 || 4+count*20 > streams {
		return nil
	}
	var out []Source
	for i := uint64(0); i < count; i++ {
		e := table[4+i*20:]
		block := uint64(binary.LittleEndian.Uint32(e[4:]))
		size := uint64(binary.LittleEndian.Uint32(e[8:]))
		start := uint64(binary.LittleEndian.Uint32(e[12:]))
		off := start * block
		if block == 0 || size < minSoundFile || off+size > f.Size {
			continue
		}
		out = append(out, Source{Path: f.Path, Offset: off, Size: size, Ext: ".wem", Kind: "wem in pck"})
	}
	return out
}

// gameMaker lists the sounds of the AUDO chunk of a GameMaker data file (data.win, game.win,
// audiogroup1.dat…): WAV or Ogg files, each after its size.
func gameMaker(f switchfs.RomfsFile, r io.ReaderAt) []Source {
	head := make([]byte, 8)
	var out []Source
	for at := uint64(8); at+8 <= f.Size; {
		if n, _ := readFile(r, f, head, at); n < 8 {
			break
		}
		size := uint64(binary.LittleEndian.Uint32(head[4:]))
		if string(head[:4]) != "AUDO" {
			at += 8 + size
			continue
		}
		if size > maxPiece*8 || size < 4 {
			break
		}
		countB := make([]byte, 4)
		readFile(r, f, countB, at+8)
		count := uint64(binary.LittleEndian.Uint32(countB))
		if count == 0 || count > 100000 || 4+count*4 > size {
			break
		}
		offs := make([]byte, count*4)
		readFile(r, f, offs, at+12)
		peek := make([]byte, 16)
		for i := uint64(0); i < count; i++ {
			o := uint64(binary.LittleEndian.Uint32(offs[i*4:]))
			if n, _ := readFile(r, f, peek, o); n < 16 {
				continue
			}
			length := uint64(binary.LittleEndian.Uint32(peek))
			if length < minSoundFile || o+4+length > f.Size {
				continue
			}
			kind, ext := sniff(peek[4:], "")
			if kind != "wav" && kind != "ogg" {
				continue
			}
			out = append(out, Source{Path: f.Path, Offset: o + 4, Size: length, Ext: ext, Kind: kind + " in " + path.Base(f.Path)})
		}
		break
	}
	return out
}
