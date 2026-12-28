package switchfs

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// The files of the RomFS of a base game, for reading them one by one (the music of a game, for
// the jukebox). It is the RomFS of OpenBaseRomfs: the program NCA of the base game, decrypted.
// An update is not read: what a game plays seldom changes with its updates, and a base in sparse
// storage (its RomFS held by the update) is told as ErrNoRomfsFiles.

// ErrNoRomfsFiles is told when the RomFS of the base game cannot be listed.
var ErrNoRomfsFiles = errors.New("the RomFS of the game holds no files that can be read")

// ErrEmptyRomfs is the ErrNoRomfsFiles of a RomFS that was read whole and has no file, as the DLC
// that only unlock something of their game have it; one that cannot be read is never told as it.
var ErrEmptyRomfs = fmt.Errorf("%w: it is empty", ErrNoRomfsFiles)

// RomfsFile is one file of a RomFS: its path from the root ("/Sound/Stream/a.bwav") and where
// its data is in the RomFS.
type RomfsFile struct {
	Path   string
	Offset uint64
	Size   uint64
}

// GameRomfs is the RomFS of a base game, opened.
type GameRomfs struct {
	r     io.ReaderAt
	start uint64 // where the RomFS is in r
	size  uint64
	close func() error
	files []RomfsFile
}

// ivfcDataLevel is where the last level of the IVFC of a RomFS section (the RomFS) is, in the
// section. The hash info is at 0x8 of the FS header.
func ivfcDataLevel(fsh []byte) (uint64, uint64) {
	if len(fsh) < 0x8+0x10+6*0x18 || string(fsh[0x8:0xC]) != "IVFC" {
		return 0, 0
	}
	data := fsh[0x8:]
	levels := int(binary.LittleEndian.Uint32(data[0xC:0x10])) - 1
	if levels < 1 || levels > 6 {
		return 0, 0
	}
	entry := data[0x10+(levels-1)*0x18:]
	return binary.LittleEndian.Uint64(entry[0:]), binary.LittleEndian.Uint64(entry[8:])
}

// OpenGameRomfs opens the RomFS of the program of titleId in the base game at path (NSP, NSZ,
// XCI or XCZ) and lists its files.
func OpenGameRomfs(ctx context.Context, path string, titleId uint64) (*GameRomfs, error) {
	base, err := OpenBaseRomfs(ctx, path, titleId)
	if err != nil {
		return nil, err
	}
	if base.dataSize == 0 || base.dataOffset > uint64(base.Size()) || base.dataSize > uint64(base.Size())-base.dataOffset {
		base.Close()
		return nil, ErrNoRomfsFiles
	}
	return newGameRomfs(base, base.dataOffset, base.dataSize, base.Close)
}

// NewGameRomfs lists the files of a RomFS read from r (one read by OpenRomfs of the package
// optimize, with its update); close is called by Close.
func NewGameRomfs(r io.ReaderAt, size uint64, close func() error) (*GameRomfs, error) {
	return newGameRomfs(r, 0, size, close)
}

func newGameRomfs(r io.ReaderAt, start, size uint64, close func() error) (*GameRomfs, error) {
	g := &GameRomfs{r: r, start: start, size: size, close: close}
	if err := g.list(); err != nil {
		g.Close()
		return nil, err
	}
	return g, nil
}

// ReadAt reads the RomFS.
func (g *GameRomfs) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || uint64(off) >= g.size {
		return 0, io.EOF
	}
	n := len(p)
	eof := false
	if uint64(off)+uint64(n) > g.size {
		n = int(g.size - uint64(off))
		eof = true
	}
	m, err := g.r.ReadAt(p[:n], int64(g.start)+off)
	if err == nil && eof {
		err = io.EOF
	}
	return m, err
}

// Files are the files of the RomFS, in the order of its tables.
func (g *GameRomfs) Files() []RomfsFile { return g.files }

// Open gives the data of one file of the RomFS.
func (g *GameRomfs) Open(f RomfsFile) *io.SectionReader {
	return io.NewSectionReader(g, int64(f.Offset), int64(f.Size))
}

// Close closes the game.
func (g *GameRomfs) Close() error {
	if g.close == nil {
		return nil
	}
	err := g.close()
	g.close = nil
	return err
}

// the tables of a RomFS are small: more than this is a damaged one
const maxRomfsTable = 64 << 20

func (g *GameRomfs) list() error {
	head := make([]byte, 0x50)
	if _, err := g.ReadAt(head, 0); err != nil && err != io.EOF {
		return fmt.Errorf("%w: %v", ErrNoRomfsFiles, err)
	}
	// the header alone: readRomfsHeader wants the whole RomFS in memory
	le := binary.LittleEndian
	header := RomfsHeader{HeaderSize: le.Uint64(head[0:]), DirMetaTableOffset: le.Uint64(head[0x18:]),
		DirMetaTableSize: le.Uint64(head[0x20:]), FileMetaTableOffset: le.Uint64(head[0x38:]),
		FileMetaTableSize: le.Uint64(head[0x40:]), DataOffset: le.Uint64(head[0x48:])}
	// without files, their table and their data have no bytes and can be where the RomFS ends
	end := g.size
	if header.FileMetaTableSize == 0 {
		end++
	}
	if header.HeaderSize != 0x50 || header.DirMetaTableSize > maxRomfsTable || header.FileMetaTableSize > maxRomfsTable ||
		header.DirMetaTableOffset >= g.size || header.FileMetaTableOffset >= end || header.DataOffset >= end {
		return ErrNoRomfsFiles
	}
	dirs := make([]byte, header.DirMetaTableSize)
	if _, err := g.ReadAt(dirs, int64(header.DirMetaTableOffset)); err != nil && err != io.EOF {
		return err
	}
	files := make([]byte, header.FileMetaTableSize)
	if _, err := g.ReadAt(files, int64(header.FileMetaTableOffset)); err != nil && err != io.EOF {
		return err
	}
	list, err := walkRomfs(dirs, files, header.DataOffset)
	if err != nil {
		// a base whose RomFS is in its update (sparse) reads as zeros here
		return fmt.Errorf("%w: %v", ErrNoRomfsFiles, err)
	}
	if len(list) == 0 {
		if header.FileMetaTableSize == 0 {
			return ErrEmptyRomfs
		}
		return ErrNoRomfsFiles
	}
	g.files = list
	return nil
}

// walkRomfs lists the files of the directory and file tables of a RomFS, each with its full
// path; dataOffset is added to the offsets of the files.
func walkRomfs(dirs, files []byte, dataOffset uint64) ([]RomfsFile, error) {
	const none = 0xFFFFFFFF
	var out []RomfsFile
	seen := map[uint32]bool{}
	var walkFiles func(off uint32, dir string) error
	walkFiles = func(off uint32, dir string) error {
		for off != none {
			if int(off)+0x20 > len(files) || seen[off|1<<31] {
				return fmt.Errorf("damaged RomFS file table at %d", off)
			}
			seen[off|1<<31] = true
			e := files[off:]
			sibling := binary.LittleEndian.Uint32(e[4:])
			offset := binary.LittleEndian.Uint64(e[8:])
			size := binary.LittleEndian.Uint64(e[0x10:])
			nameSize := int(binary.LittleEndian.Uint32(e[0x1C:]))
			if 0x20+nameSize > len(e) {
				return fmt.Errorf("damaged RomFS file name at %d", off)
			}
			name, ok := decodeRomfsName(e[0x20 : 0x20+nameSize])
			if !ok {
				return fmt.Errorf("damaged RomFS file name at %d", off)
			}
			out = append(out, RomfsFile{Path: dir + "/" + name, Offset: dataOffset + offset, Size: size})
			off = sibling
		}
		return nil
	}
	var walkDirs func(off uint32, parent string, root bool) error
	walkDirs = func(off uint32, parent string, root bool) error {
		for off != none {
			if int(off)+0x18 > len(dirs) || seen[off] {
				return fmt.Errorf("damaged RomFS directory table at %d", off)
			}
			seen[off] = true
			e := dirs[off:]
			sibling := binary.LittleEndian.Uint32(e[4:])
			child := binary.LittleEndian.Uint32(e[8:])
			file := binary.LittleEndian.Uint32(e[0xC:])
			nameSize := int(binary.LittleEndian.Uint32(e[0x14:]))
			if 0x18+nameSize > len(e) {
				return fmt.Errorf("damaged RomFS directory name at %d", off)
			}
			path := parent
			if !root {
				name, ok := decodeRomfsName(e[0x18 : 0x18+nameSize])
				if !ok {
					return fmt.Errorf("damaged RomFS directory name at %d", off)
				}
				path = parent + "/" + name
			}
			if err := walkFiles(file, path); err != nil {
				return err
			}
			if err := walkDirs(child, path, false); err != nil {
				return err
			}
			if root {
				return nil
			}
			off = sibling
		}
		return nil
	}
	if len(dirs) < 0x18 {
		return nil, ErrNoRomfsFiles
	}
	if err := walkDirs(0, "", true); err != nil {
		return nil, err
	}
	return out, nil
}
