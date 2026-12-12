package switchfs

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// header space reserved for every HFS0 written, like nsz does
	hfs0ReservedHeader = 0x8000
	hfs0EntrySize      = 0x40
)

// packedFile is a file inside an NSP, or inside the secure partition of an XCI, at an
// absolute offset of the package.
type packedFile struct {
	name   string
	offset int64
	size   int64
}

// gamePackage is an NSP or an XCI, with the files that can be compressed.
type gamePackage struct {
	xci   bool
	files []packedFile
	// NSP: length of the PFS0 header
	headerLen int64
	// XCI: offset of the root HFS0 and the names of its partitions, in order
	rootOffset int64
	partitions []string
}

// openGamePackage reads the layout of an NSP (or NSZ) or XCI (or XCZ).
func openGamePackage(input io.ReaderAt) (*gamePackage, error) {
	pkg, err := readGamePackage(input)
	if err != nil {
		return nil, err
	}
	// every file must lie within the input: a damaged size would be read as a file that is
	// not there, a hash of nothing taken for its own
	if size, ok := readerSize(input); ok {
		for _, file := range pkg.files {
			if file.offset < 0 || file.size < 0 || file.offset > size || file.size > size-file.offset {
				return nil, fmt.Errorf("%s ends past the end of the file: %w", file.name, io.ErrUnexpectedEOF)
			}
		}
	}
	return pkg, nil
}

// readGamePackage is openGamePackage without the check of the files against the input.
func readGamePackage(input io.ReaderAt) (*gamePackage, error) {
	magic := make([]byte, 4)
	if err := readAtFull(input, magic, 0); err != nil {
		return nil, err
	}
	if string(magic) == pfs0Magic {
		pfs0, err := readPfs0(input, 0)
		if err != nil {
			return nil, err
		}
		pkg := &gamePackage{headerLen: int64(pfs0.HeaderLen)}
		for _, file := range pfs0.Files {
			pkg.files = append(pkg.files, packedFile{name: file.Name, offset: int64(file.StartOffset), size: int64(file.Size)})
		}
		return pkg, nil
	}

	header := make([]byte, 0x200)
	if err := readAtFull(input, header, 0); err != nil {
		return nil, err
	}
	if string(header[0x100:0x104]) != "HEAD" {
		return nil, errors.New("not an NSP or XCI file")
	}
	rootOffset := binary.LittleEndian.Uint64(header[0x130:0x138])
	if rootOffset < 0x200 || rootOffset > 1<<40 {
		return nil, errors.New("invalid XCI root partition offset")
	}
	root, err := readPfs0(input, int64(rootOffset))
	if err != nil {
		return nil, err
	}
	pkg := &gamePackage{xci: true, rootOffset: int64(rootOffset)}
	for _, partition := range root.Files {
		pkg.partitions = append(pkg.partitions, partition.Name)
	}
	secure, secureOffset, err := readSecurePartition(input, root, rootOffset)
	if err != nil {
		return nil, err
	}
	if secure == nil {
		return nil, errors.New("XCI secure partition not found")
	}
	for _, file := range secure.Files {
		pkg.files = append(pkg.files, packedFile{name: file.Name, offset: secureOffset + int64(file.StartOffset), size: int64(file.Size)})
	}
	return pkg, nil
}

// packageWriter writes the files of a compressed package in order.
type packageWriter interface {
	begin() error
	startFile() error
	endFile() error
	finish() error
}

// newPackageWriter returns a writer for an NSZ or an XCZ with the given file names.
func newPackageWriter(output *os.File, input io.ReaderAt, pkg *gamePackage, names []string) packageWriter {
	if pkg.xci {
		return &xczWriter{file: output, input: input, pkg: pkg, names: names}
	}
	return &pfs0Writer{file: output, names: names, headerLen: pkg.headerLen}
}

// xczWriter writes an XCZ like nsz does: the original gamecard header and the area up to
// the root partition, then a root HFS0 whose secure partition holds the files. The other
// partitions (update, normal, logo) are left empty, before the secure one: installers only use
// that one. The header then tells where the secure partition is, where the card ends and the
// hash of the root header, and the HFS0 entries the hashes of their starts (#177).
type xczWriter struct {
	file   *os.File
	input  io.ReaderAt
	pkg    *gamePackage
	names  []string
	secure *hfs0Writer
	root   *hfs0Writer
	start  int64
}

func (w *xczWriter) begin() error {
	prefix := make([]byte, w.pkg.rootOffset)
	if err := readAtFull(w.input, prefix, 0); err != nil {
		return err
	}
	if _, err := w.file.Write(prefix); err != nil {
		return err
	}
	w.root = &hfs0Writer{file: w.file, base: w.pkg.rootOffset}
	if err := w.root.begin(); err != nil {
		return err
	}
	// the other partitions stay empty, all of them before the secure one: the card ends with it
	for _, name := range w.pkg.partitions {
		if name == "secure" {
			continue
		}
		if err := w.emptyPartition(name); err != nil {
			return err
		}
	}
	position, err := w.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	w.start = position
	w.secure = &hfs0Writer{file: w.file, base: position, names: w.names}
	return w.secure.begin()
}

func (w *xczWriter) emptyPartition(name string) error {
	position, err := w.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	partition := &hfs0Writer{file: w.file, base: position, compact: true}
	if err := partition.begin(); err != nil {
		return err
	}
	if err := partition.finish(); err != nil {
		return err
	}
	end, err := w.alignedEnd()
	if err != nil {
		return err
	}
	return w.root.addFile(name, position, end)
}

func (w *xczWriter) startFile() error {
	return w.secure.startFile()
}

func (w *xczWriter) endFile() error {
	return w.secure.endFile()
}

func (w *xczWriter) finish() error {
	if err := w.secure.finish(); err != nil {
		return err
	}
	end, err := w.alignedEnd()
	if err != nil {
		return err
	}
	if err := w.root.addFile("secure", w.start, end); err != nil {
		return err
	}
	// the root lists its partitions in the order of the original card
	w.root.order(w.pkg.partitions)
	if err := w.root.finish(); err != nil {
		return err
	}
	if err := sealCard(w.file, w.pkg.rootOffset, w.start); err != nil {
		return err
	}
	return w.file.Sync()
}

// order puts the files of the HFS0 in the order of the names given; the others go last.
func (w *hfs0Writer) order(names []string) {
	type entry struct {
		name        string
		start, size int64
	}
	entries := make([]entry, len(w.names))
	for i := range w.names {
		entries[i] = entry{w.names[i], w.starts[i], w.sizes[i]}
	}
	sort.SliceStable(entries, func(i, j int) bool { return indexOf(names, entries[i].name) < indexOf(names, entries[j].name) })
	for i, e := range entries {
		w.names[i], w.starts[i], w.sizes[i] = e.name, e.start, e.size
	}
}

// sealCard finishes a game card written whole: each HFS0 entry gets the hash of its start (the
// header of a partition, the first sector of a file), and a card header ("HEAD") tells where
// the secure partition starts, where the card ends, and the size and hash of the root header,
// as the tools that check a card read them. The RSA signature of the header is not made again.
func sealCard(file *os.File, rootOffset int64, secureStart int64) error {
	end, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	// the file is written only: what it holds is read through another handle
	reader, err := os.Open(file.Name())
	if err != nil {
		return err
	}
	defer reader.Close()
	root, err := readHfs0Header(reader, rootOffset)
	if err != nil {
		return err
	}
	for i := 0; i < root.count; i++ {
		start := root.dataStart + root.entryOffset(i)
		size := root.entrySize(i)
		if root.name(i) == "secure" {
			partition, err := readHfs0Header(reader, start)
			if err != nil {
				return err
			}
			for j := 0; j < partition.count; j++ {
				if err := partition.hashEntry(reader, j, partition.dataStart+partition.entryOffset(j), min(cardPage, partition.entrySize(j))); err != nil {
					return err
				}
			}
			if _, err := file.WriteAt(partition.raw, start); err != nil {
				return err
			}
		}
		partition, err := readHfs0Header(reader, start)
		if err != nil {
			return err
		}
		if err := root.hashEntry(reader, i, start, min(alignedCardPage(int64(len(partition.raw))), size)); err != nil {
			return err
		}
	}
	if _, err := file.WriteAt(root.raw, rootOffset); err != nil {
		return err
	}
	header := make([]byte, cardPage)
	if _, err := reader.ReadAt(header, 0); err != nil || string(header[0x100:0x104]) != "HEAD" {
		return nil // not a card header: a card made from an NSP gets its own (fillCardHeader)
	}
	if err := setCardLayout(reader, header, rootOffset, secureStart, end); err != nil {
		return err
	}
	_, err = file.WriteAt(header[0x100:], 0x100)
	return err
}

// setCardLayout writes into a card header where the secure partition starts, where the card
// ends, and the size (in whole pages) and hash of the root header at rootOffset.
func setCardLayout(reader io.ReaderAt, header []byte, rootOffset int64, secureStart int64, end int64) error {
	root, err := readHfs0Header(reader, rootOffset)
	if err != nil {
		return err
	}
	hashed := alignedCardPage(int64(len(root.raw)))
	region := make([]byte, hashed)
	if err := readAtFull(reader, region, rootOffset); err != nil {
		return err
	}
	binary.LittleEndian.PutUint32(header[0x104:], uint32(secureStart/cardPage))
	binary.LittleEndian.PutUint32(header[0x118:], uint32(end/cardPage-1))
	binary.LittleEndian.PutUint64(header[0x130:], uint64(rootOffset))
	binary.LittleEndian.PutUint64(header[0x138:], uint64(hashed))
	hash := sha256.Sum256(region)
	copy(header[0x140:], hash[:])
	binary.LittleEndian.PutUint32(header[0x18C:], uint32(secureStart/cardPage))
	return nil
}

func alignedCardPage(n int64) int64 {
	return (n + cardPage - 1) &^ (cardPage - 1)
}

// hfs0Header is the header of an HFS0 as read, to be changed and written again.
type hfs0Header struct {
	raw       []byte
	count     int
	dataStart int64
}

func readHfs0Header(reader io.ReaderAt, offset int64) (*hfs0Header, error) {
	head := make([]byte, 0x10)
	if err := readAtFull(reader, head, offset); err != nil {
		return nil, err
	}
	if string(head[:4]) != hfs0Magic {
		return nil, errors.New("not an HFS0 partition")
	}
	count := int64(binary.LittleEndian.Uint32(head[4:8]))
	table := int64(binary.LittleEndian.Uint32(head[8:12]))
	if count > 0x1000 || table > 0x100000 {
		return nil, errors.New("invalid HFS0 header")
	}
	raw := make([]byte, 0x10+hfs0EntrySize*count+table)
	if err := readAtFull(reader, raw, offset); err != nil {
		return nil, err
	}
	return &hfs0Header{raw: raw, count: int(count), dataStart: offset + int64(len(raw))}, nil
}

func (h *hfs0Header) entry(i int) []byte {
	return h.raw[0x10+hfs0EntrySize*i : 0x10+hfs0EntrySize*(i+1)]
}

func (h *hfs0Header) entryOffset(i int) int64 {
	return int64(binary.LittleEndian.Uint64(h.entry(i)[0:8]))
}
func (h *hfs0Header) entrySize(i int) int64 {
	return int64(binary.LittleEndian.Uint64(h.entry(i)[8:16]))
}

func (h *hfs0Header) name(i int) string {
	table := h.raw[0x10+hfs0EntrySize*h.count:]
	at := int(binary.LittleEndian.Uint32(h.entry(i)[16:20]))
	if at >= len(table) {
		return ""
	}
	name := table[at:]
	if end := strings.IndexByte(string(name), 0); end >= 0 {
		name = name[:end]
	}
	return string(name)
}

// hashEntry writes into entry i the hash of size bytes from start, its hashed region.
func (h *hfs0Header) hashEntry(reader io.ReaderAt, i int, start int64, size int64) error {
	data := make([]byte, size)
	if err := readAtFull(reader, data, start); err != nil {
		return err
	}
	entry := h.entry(i)
	binary.LittleEndian.PutUint32(entry[20:24], uint32(size))
	binary.LittleEndian.PutUint64(entry[24:32], 0)
	hash := sha256.Sum256(data)
	copy(entry[32:64], hash[:])
	return nil
}

// alignedEnd pads the file to a multiple of 0x200 and returns the end.
func (w *xczWriter) alignedEnd() (int64, error) {
	position, err := w.file.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	if padding := (0x200 - position%0x200) % 0x200; padding > 0 {
		if _, err := w.file.Write(make([]byte, padding)); err != nil {
			return 0, err
		}
		position += padding
	}
	return position, nil
}

func indexOf(values []string, value string) int {
	for i, v := range values {
		if v == value {
			return i
		}
	}
	return len(values) - 1
}

// hfs0Writer writes an HFS0 at base: the header space is reserved first and the
// header written when the files are known. Hashes are left empty, like nsz does.
type hfs0Writer struct {
	file    *os.File
	base    int64
	names   []string
	starts  []int64
	sizes   []int64
	current int64
	// an empty partition: only the header, without reserved space
	compact bool
}

func (w *hfs0Writer) begin() error {
	// the names of the files are known before they are written: too many for the header are
	// told before gigabytes are written for nothing
	if err := w.checkHeader(); err != nil {
		return err
	}
	if w.compact {
		_, err := w.file.Write(make([]byte, 0x200))
		return err
	}
	_, err := w.file.Write(make([]byte, hfs0ReservedHeader))
	return err
}

func (w *hfs0Writer) startFile() error {
	position, err := w.file.Seek(0, io.SeekCurrent)
	w.current = position
	return err
}

func (w *hfs0Writer) endFile() error {
	position, err := w.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	w.starts = append(w.starts, w.current)
	w.sizes = append(w.sizes, position-w.current)
	return nil
}

// addFile records a file written elsewhere, from start to end.
func (w *hfs0Writer) addFile(name string, start int64, end int64) error {
	w.names = append(w.names, name)
	w.starts = append(w.starts, start)
	w.sizes = append(w.sizes, end-start)
	_, err := w.file.Seek(0, io.SeekEnd)
	return err
}

// checkHeader tells whether the header of the files named fits in the space reserved for it.
func (w *hfs0Writer) checkHeader() error {
	headerLen := int64(0x10 + hfs0EntrySize*len(w.names))
	for _, name := range w.names {
		headerLen += int64(len(name)) + 1
	}
	if headerLen > hfs0ReservedHeader || (w.compact && headerLen > 0x200) {
		return errors.New("too many files for the HFS0 header")
	}
	return nil
}

func (w *hfs0Writer) finish() error {
	if err := w.checkHeader(); err != nil {
		return err
	}
	var table []byte
	nameOffsets := make([]uint32, len(w.names))
	for i, name := range w.names {
		nameOffsets[i] = uint32(len(table))
		table = append(append(table, name...), 0)
	}
	headerLen := int64(0x10 + hfs0EntrySize*len(w.names) + len(table))
	header := make([]byte, headerLen)
	copy(header, hfs0Magic)
	binary.LittleEndian.PutUint32(header[4:8], uint32(len(w.names)))
	binary.LittleEndian.PutUint32(header[8:12], uint32(len(table)))
	for i := range w.names {
		entry := header[0x10+hfs0EntrySize*i:]
		binary.LittleEndian.PutUint64(entry[0:8], uint64(w.starts[i]-w.base-headerLen))
		binary.LittleEndian.PutUint64(entry[8:16], uint64(w.sizes[i]))
		binary.LittleEndian.PutUint32(entry[16:20], nameOffsets[i])
	}
	copy(header[0x10+hfs0EntrySize*len(w.names):], table)
	if _, err := w.file.WriteAt(header, w.base); err != nil {
		return err
	}
	_, err := w.file.Seek(0, io.SeekEnd)
	return err
}

// CompressedPath is the name of the compressed file of an NSP (.nsz) or XCI (.xcz).
func CompressedPath(path string) string {
	extension := ".nsz"
	if strings.EqualFold(filepath.Ext(path), ".xci") {
		extension = ".xcz"
	}
	return strings.TrimSuffix(path, filepath.Ext(path)) + extension
}

// DecompressedSize returns the size of the NSP an NSZ (or the XCI an XCZ) decompresses to,
// from the section tables of its NCZ files, so free space can be checked first. For an XCI
// the headers of its partitions are counted at their most.
func DecompressedSize(path string) (int64, error) {
	input, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer input.Close()
	pkg, err := openGamePackage(input)
	if err != nil {
		return 0, err
	}
	size := pkg.headerLen
	if pkg.xci {
		size = pkg.rootOffset + 2*hfs0ReservedHeader + int64(len(pkg.partitions))*0x400
	}
	for _, file := range pkg.files {
		if !strings.HasSuffix(strings.ToLower(file.name), ".ncz") {
			size += file.size
			continue
		}
		table := make([]byte, 0x10)
		if err := readAtFull(input, table, file.offset+nczHeaderSize); err != nil {
			return 0, err
		}
		count := binary.LittleEndian.Uint64(table[8:16])
		// the same bounds as the decompression: updates split their sections by the
		// subsection table, hundreds of them, but never more than the NCZ can hold
		if string(table[:8]) != nczSectionMagic && string(table[:8]) != nczSectionMagicV2 && string(table[:8]) != nczSectionMagicV3 || count == 0 || count > nczMaxSections || count > uint64(file.size)/0x40 {
			return 0, errors.New("invalid NCZ section table")
		}
		last := make([]byte, 0x10)
		if err := readAtFull(input, last, file.offset+nczHeaderSize+0x10+int64(count-1)*0x40); err != nil {
			return 0, err
		}
		size += int64(binary.LittleEndian.Uint64(last[0:8]) + binary.LittleEndian.Uint64(last[8:16]))
	}
	return size, nil
}

// HoldsSameContents tells whether the compressed copy of a game file holds, by name, every
// NCA (as NCA or NCZ), ticket and certificate of the original: with the copy checked, the
// original can be deleted.
func HoldsSameContents(original string, compressed string) (bool, error) {
	names := func(path string) (map[string]bool, error) {
		reader, err := OpenFile(path)
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		pkg, err := openGamePackage(reader)
		if err != nil {
			return nil, err
		}
		result := map[string]bool{}
		for _, file := range pkg.files {
			lower := strings.ToLower(file.name)
			if strings.HasSuffix(lower, ".ncz") {
				lower = strings.TrimSuffix(lower, ".ncz") + ".nca"
			}
			// the tickets and certificates too: a game with title rights does not start without them
			if strings.HasSuffix(lower, ".nca") || strings.HasSuffix(lower, ".tik") || strings.HasSuffix(lower, ".cert") {
				result[lower] = true
			}
		}
		return result, nil
	}
	want, err := names(original)
	if err != nil {
		return false, err
	}
	have, err := names(compressed)
	if err != nil {
		return false, err
	}
	for name := range want {
		if !have[name] {
			return false, nil
		}
	}
	return len(want) > 0, nil
}
