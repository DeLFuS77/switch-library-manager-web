package cable

import (
	"encoding/binary"
	"hash/crc32"
)

// What goes over the cable is frames, one after another in both directions. Each has a header of
// 16 bytes, little endian, and its data:
//
//	0   "NXCB"
//	4   what it is (kind)
//	5   0
//	6   stream, 0 for the ones of the session
//	8   bytes of data that follow
//	12  CRC-32 (IEEE) of the 12 bytes before and of the data
//
// The CRC is not for the cable, which checks its own packets, but for the serial port behind it:
// that of Linux drops what is not read in time when it comes at the speed of USB 3.
//
// The console opens the session: it sends hello until the computer answers welcome with the same
// 16 random bytes, so what was left in the cable by a session before is passed over. Then it opens
// streams, and each side sends only the bytes the other one has given it credit for, so a stream
// nobody reads never stops the others.
//
// A transfer over USB ends with a packet that is not whole, and neither side sends an empty one
// after whole packets: what is written at once is never a multiple of 64 bytes, with a pad frame
// when it would be.
type kind uint8

const (
	kindHello   kind = 1  // console: nonce [16], version u16, 0 u16, window u32, largest data u32
	kindWelcome kind = 2  // computer: the same nonce, version u16, streams u16, window u32, largest data u32
	kindOpen    kind = 3  // console: a new stream
	kindData    kind = 4  // bytes of a stream
	kindCredit  kind = 5  // u32: bytes of a stream read, that can be sent again
	kindClose   kind = 6  // nothing more is sent to the stream, nor read from it
	kindPing    kind = 7  // 8 bytes, given back
	kindPong    kind = 8  // the 8 bytes of the ping
	kindPad     kind = 9  // nothing
	kindBye     kind = 10 // the session is over: the console says hello again if it goes on
)

const (
	frameMagic   = "NXCB"
	headerSize   = 16
	helloSize    = 28
	protocol     = 1
	smallPacket  = 64
	largestData  = 64 << 10 // of one frame, in both directions
	largestOther = 256      // the data of the frames that are not of a stream
)

type header struct {
	kind   kind
	stream uint16
	size   uint32
	check  uint32
}

// start is the header without its CRC.
func (h header) start(to []byte) []byte {
	to = append(to, frameMagic...)
	to = append(to, byte(h.kind), 0)
	to = binary.LittleEndian.AppendUint16(to, h.stream)
	return binary.LittleEndian.AppendUint32(to, h.size)
}

// right tells whether the data of a frame, and its header, are the ones that were sent.
func (h header) right(data []byte) bool {
	return crc32.Update(crc32.ChecksumIEEE(h.start(make([]byte, 0, headerSize))), crc32.IEEETable, data) == h.check
}

func appendFrame(to []byte, h header, data []byte) []byte {
	h.size = uint32(len(data))
	at := len(to)
	to = h.start(to)
	to = binary.LittleEndian.AppendUint32(to, crc32.Update(crc32.ChecksumIEEE(to[at:]), crc32.IEEETable, data))
	return append(to, data...)
}

// parseHeader reads the 16 bytes of a header; ok is false for bytes that are none. Whether they
// are the ones that were sent is told once its data is there (see right).
func parseHeader(data []byte) (h header, ok bool) {
	if len(data) < headerSize || string(data[:4]) != frameMagic || data[5] != 0 {
		return header{}, false
	}
	h = header{kind: kind(data[4]), stream: binary.LittleEndian.Uint16(data[6:]), size: binary.LittleEndian.Uint32(data[8:]), check: binary.LittleEndian.Uint32(data[12:])}
	limit := uint32(largestOther)
	if h.kind == kindData {
		limit = largestData
	}
	return h, h.size <= limit
}

// greeting is the data of hello and of welcome.
type greeting struct {
	nonce   [16]byte
	version uint16
	streams uint16
	window  uint32
	largest uint32
}

func (g greeting) data() []byte {
	data := append(make([]byte, 0, helloSize), g.nonce[:]...)
	data = binary.LittleEndian.AppendUint16(data, g.version)
	data = binary.LittleEndian.AppendUint16(data, g.streams)
	data = binary.LittleEndian.AppendUint32(data, g.window)
	return binary.LittleEndian.AppendUint32(data, g.largest)
}

func parseGreeting(data []byte) (g greeting, ok bool) {
	if len(data) < helloSize {
		return g, false
	}
	copy(g.nonce[:], data)
	g.version = binary.LittleEndian.Uint16(data[16:])
	g.streams = binary.LittleEndian.Uint16(data[18:])
	g.window = binary.LittleEndian.Uint32(data[20:])
	g.largest = binary.LittleEndian.Uint32(data[24:])
	return g, g.version > 0 && g.window > 0 && g.largest > 0
}

// padded makes what is written at once end in a packet that is not whole.
func padded(batch []byte) []byte {
	if len(batch) > 0 && len(batch)%smallPacket == 0 {
		return appendFrame(batch, header{kind: kindPad}, nil)
	}
	return batch
}
