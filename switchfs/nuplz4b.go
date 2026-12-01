package switchfs

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// A file of a NUP of codec 2 (LZ4B, docs/nup-lz4b.md of nx2-flow, in the slot NUP version 1
// keeps for LZ4) is stored in blocks of the same size, each an LZ4 block of its own, or kept
// raw when LZ4 did not make it smaller, so that any piece of it can be read without the rest:
//
//	0x00  "LZ4B"
//	0x04  u32 block_shift: the blocks are of 1 << block_shift bytes, 12 to 16 (4 to 64 KiB)
//	0x08  u32 num_blocks: the size of the file in blocks, the last one shorter
//	0x0C  u32 flags: 0
//	0x10  u64 offsets[num_blocks + 1]: where each block starts, from the start of the data of the
//	      file, the last one its end
//	...   the blocks, in their order
//
// A block of as many bytes as it has decompressed is raw; one of fewer is an LZ4 block. The
// SHA-256 of the table of contents is the one of the file decompressed, as for the other codecs.

const (
	lz4bMagic      = "LZ4B"
	lz4bHeaderSize = 16
	lz4bMinShift   = 12
	lz4bMaxShift   = 16
)

// errLz4b is data of LZ4B that is not as the format has it.
var errLz4b = errors.New("damaged LZ4B data")

// lz4bReader decompresses the data of a file of codec 2 as it is read from the start of its data
// (stored bytes) to the end, checking its header and its table of offsets as the format asks
// before the blocks: a file of size bytes.
type lz4bReader struct {
	source *bufio.Reader
	size   uint64
	shift  uint
	// the bytes each block takes in the data, in their order, and the block read next
	lengths []uint32
	next    int
	// the block read compressed, and decompressed, with what is left of it to give
	block, raw, rest []byte
}

// newLz4bReader reads the header and the table of the data of a file of size bytes stored in
// stored bytes, and checks them.
func newLz4bReader(source io.Reader, stored, size uint64) (*lz4bReader, error) {
	r := &lz4bReader{source: bufio.NewReaderSize(source, 64<<10), size: size}
	header := make([]byte, lz4bHeaderSize)
	if _, err := io.ReadFull(r.source, header); err != nil {
		return nil, fmt.Errorf("%w: its header: %v", errLz4b, err)
	}
	le := binary.LittleEndian
	shift, count, flags := le.Uint32(header[4:]), uint64(le.Uint32(header[8:])), le.Uint32(header[12:])
	switch {
	case string(header[:4]) != lz4bMagic:
		return nil, fmt.Errorf("%w: it does not start with %q", errLz4b, lz4bMagic)
	case shift < lz4bMinShift || shift > lz4bMaxShift:
		return nil, fmt.Errorf("%w: blocks of 2^%d bytes", errLz4b, shift)
	case flags != 0:
		return nil, fmt.Errorf("%w: flags %#x", errLz4b, flags)
	case size == 0:
		return nil, fmt.Errorf("%w: a file of 0 bytes", errLz4b)
	}
	r.shift = uint(shift)
	if want := size>>shift + min(size&(1<<shift-1), 1); count != want {
		return nil, fmt.Errorf("%w: %d blocks instead of %d", errLz4b, count, want)
	}
	tableEnd := lz4bHeaderSize + (count+1)*8
	if tableEnd > stored {
		return nil, fmt.Errorf("%w: its table runs past its data", errLz4b)
	}
	// each block takes at least a byte: the table cannot ask for more than the data holds
	r.lengths = make([]uint32, count)
	entry := make([]byte, 8)
	var at uint64
	for i := uint64(0); i <= count; i++ {
		if _, err := io.ReadFull(r.source, entry); err != nil {
			return nil, fmt.Errorf("%w: its table: %v", errLz4b, err)
		}
		offset := le.Uint64(entry)
		switch {
		case i == 0:
			if offset != tableEnd {
				return nil, fmt.Errorf("%w: its first block is not right after its table", errLz4b)
			}
		case offset <= at || offset > stored:
			return nil, fmt.Errorf("%w: block %d ends at %d", errLz4b, i-1, offset)
		default:
			length := offset - at
			if length > r.rawLength(i-1) {
				return nil, fmt.Errorf("%w: block %d takes %d bytes, more than its %d", errLz4b, i-1, length, r.rawLength(i-1))
			}
			r.lengths[i-1] = uint32(length)
		}
		at = offset
	}
	if at != stored {
		return nil, fmt.Errorf("%w: its blocks end at %d of its %d bytes", errLz4b, at, stored)
	}
	return r, nil
}

// rawLength is the size of block i decompressed: the size of a block, the last one what is left.
func (r *lz4bReader) rawLength(i uint64) uint64 {
	return min(uint64(1)<<r.shift, r.size-i<<r.shift)
}

func (r *lz4bReader) Read(p []byte) (int, error) {
	for len(r.rest) == 0 {
		if r.next == len(r.lengths) {
			return 0, io.EOF
		}
		if err := r.readBlock(); err != nil {
			return 0, err
		}
	}
	n := copy(p, r.rest)
	r.rest = r.rest[n:]
	return n, nil
}

// readBlock reads the next block and decompresses it.
func (r *lz4bReader) readBlock() error {
	i := r.next
	length, raw := int(r.lengths[i]), int(r.rawLength(uint64(i)))
	if cap(r.block) < length {
		r.block = make([]byte, 1<<r.shift)
	}
	block := r.block[:length]
	if _, err := io.ReadFull(r.source, block); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	r.next++
	if length == raw {
		r.rest = block
		return nil
	}
	out, err := lz4DecompressInto(r.raw, block, raw)
	if err != nil {
		return fmt.Errorf("%w: block %d: %v", errLz4b, i, err)
	}
	r.raw, r.rest = out, out
	return nil
}
