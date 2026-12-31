package cable

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const (
	// what each stream can have received and not read yet, on this side. Small: the serial port of
	// Linux keeps 64 KB, and it can drop what does not fit. The console sends
	// little, and the games go the other way
	ownWindow = 32 << 10
	// what a stream keeps written and not sent yet
	outgoingLimit = 256 << 10
	// what is written to the port at once, and what each stream puts in it by turns
	batchSize = 256 << 10
	turnSize  = 32 << 10
	// the console opens one for each thing it asks for at once: never near this
	maxStreams = 32
	// the longest the data of a frame takes: a console that left one halfway says hello again,
	// and its hello would be taken for the rest of the data
	frameTime = 2 * time.Second
)

// session is what one open port carries: the streams the console opens, given to accept as
// connections.
type session struct {
	port   io.ReadWriteCloser
	accept func(net.Conn) bool // false: nobody takes connections any more
	log    func(format string, args ...any)

	mutex   sync.Mutex
	work    *sync.Cond // there is something to write
	streams map[uint16]*stream
	turns   []*stream // the ones with something to send, by turns
	control []byte    // frames of the session, before the ones with data
	greeted bool
	own     int // what each stream can have received and not read, on this side
	window  int // and on the other side
	largest int // the data of a frame the other side takes
	err     error
}

func newSession(port io.ReadWriteCloser, accept func(net.Conn) bool, log func(format string, args ...any)) *session {
	s := &session{port: port, accept: accept, log: log, own: ownWindow, streams: map[uint16]*stream{}}
	s.work = sync.NewCond(&s.mutex)
	return s
}

// run carries the sessions of the port until it ends, and says why it did.
func (s *session) run() error {
	written := make(chan struct{})
	go func() {
		defer close(written)
		err := s.writeAll()
		s.end(err)
		// the read that waits for the console ends too
		s.port.Close()
	}()
	s.end(s.readAll())
	s.port.Close()
	<-written
	return s.err
}

// end is the port gone: every connection fails.
func (s *session) end(err error) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.err == nil {
		s.err = err
	}
	s.reset()
	s.work.Broadcast()
}

// reset drops the streams of the session, whose connections fail. The mutex is held.
func (s *session) reset() {
	for _, st := range s.streams {
		st.broken = true
		st.incoming, st.outgoing = bytes.Buffer{}, bytes.Buffer{}
		st.changed.Broadcast()
	}
	s.streams, s.turns, s.control, s.greeted = map[uint16]*stream{}, nil, nil, false
}

// restart ends the session but not the port: the console is told, and what comes is passed over
// until its next hello.
func (s *session) restart(why error) {
	s.log("The session over the cable starts again: %v", why)
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.reset()
	s.send(kindBye, 0, nil)
}

// send leaves a frame to be written before the data of the streams. The mutex is held.
func (s *session) send(what kind, stream uint16, data []byte) {
	s.control = appendFrame(s.control, header{kind: what, stream: stream}, data)
	s.work.Signal()
}

var errOutOfStep = errors.New("bytes were lost on the way")

// readAll reads the frames of the other side until the port ends.
func (s *session) readAll() error {
	reader := bufio.NewReaderSize(s.port, 256<<10)
	data := make([]byte, largestData)
	for {
		h, err := s.next(reader)
		if err != nil {
			return err
		}
		start := time.Now()
		for at := 0; at < int(h.size) && err == nil; {
			var n int
			n, err = reader.Read(data[at:h.size])
			if at += n; err == nil && at < int(h.size) && time.Since(start) > frameTime {
				err = errOutOfStep
			}
		}
		if err == nil && !h.right(data[:h.size]) {
			err = errOutOfStep
		}
		if err == nil {
			err = s.take(h, data[:h.size])
		} else if !errors.Is(err, errOutOfStep) {
			return err
		}
		if err != nil {
			s.restart(err)
		}
	}
}

// next is the header of the next frame. Before the hello, only a hello is one, and what is not is
// passed over.
func (s *session) next(reader *bufio.Reader) (header, error) {
	for {
		start, err := reader.Peek(headerSize)
		if err != nil {
			return header{}, err
		}
		h, ok := parseHeader(start)
		s.mutex.Lock()
		greeted := s.greeted
		s.mutex.Unlock()
		// a hello is looked at whole: in what is passed over there can be the start of one
		if ok && !greeted {
			if ok = h.kind == kindHello; ok {
				whole, err := reader.Peek(headerSize + int(h.size))
				if err != nil {
					return header{}, err
				}
				start, ok = whole, h.right(whole[headerSize:])
			}
		}
		if ok {
			_, err := reader.Discard(headerSize)
			return h, err
		}
		if greeted {
			s.restart(errOutOfStep)
		}
		// on to where a header can start
		skip := headerSize
		if at := bytes.IndexByte(start[1:], frameMagic[0]); at >= 0 {
			skip = 1 + at
		}
		if _, err := reader.Discard(skip); err != nil {
			return header{}, err
		}
	}
}

// take does what a frame says; an error is a side that does not keep to the protocol.
func (s *session) take(h header, data []byte) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	st := s.streams[h.stream]
	switch h.kind {
	case kindHello:
		g, ok := parseGreeting(data)
		if !ok {
			return errors.New("a hello that says nothing")
		}
		s.reset()
		s.greeted, s.window, s.largest = true, int(min(g.window, 16<<20)), int(min(g.largest, largestData))
		s.send(kindWelcome, 0, greeting{nonce: g.nonce, version: min(g.version, protocol), streams: maxStreams, window: uint32(s.own), largest: largestData}.data())
	case kindOpen:
		if st != nil || h.stream == 0 {
			return fmt.Errorf("stream %d was opened twice", h.stream)
		}
		st = s.open(h.stream)
		if len(s.streams) > maxStreams || s.accept == nil {
			st.close()
			return nil
		}
		// the ones that take the connections can be waiting for the mutex
		s.mutex.Unlock()
		taken := s.accept(st)
		s.mutex.Lock()
		if !taken {
			st.close()
		}
	case kindData:
		if st == nil || st.ended {
			return fmt.Errorf("data of stream %d, which is not open", h.stream)
		}
		if st.closed {
			return nil // on its way when it was closed here
		}
		if st.incoming.Len()+st.read+len(data) > s.own {
			return fmt.Errorf("stream %d got more than it was let send", h.stream)
		}
		st.incoming.Write(data)
		st.changed.Broadcast()
	case kindCredit:
		if st == nil || len(data) < 4 {
			return fmt.Errorf("credit of stream %d, which is not open", h.stream)
		}
		st.credit += int(binary.LittleEndian.Uint32(data))
		if st.credit < 0 || st.credit > s.window {
			return fmt.Errorf("stream %d was given more credit than its window", h.stream)
		}
		s.queue(st)
	case kindClose:
		if st == nil || st.ended {
			return fmt.Errorf("stream %d was closed twice", h.stream)
		}
		st.ended = true
		st.outgoing = bytes.Buffer{} // nobody reads it
		st.changed.Broadcast()
		if st.told {
			delete(s.streams, h.stream)
		} else {
			s.queue(st)
		}
	case kindPing:
		s.send(kindPong, 0, data)
	case kindBye:
		s.reset()
	}
	// a pong and a pad say nothing, and a kind of a version to come is passed over
	return nil
}

func (s *session) open(id uint16) *stream {
	st := &stream{s: s, id: id, credit: s.window}
	st.changed = sync.NewCond(&s.mutex)
	s.streams[id] = st
	return st
}

// queue gives a stream its turn once it has something that can be sent. The mutex is held.
func (s *session) queue(st *stream) {
	if !st.queued && !st.broken && st.sendable() {
		st.queued = true
		s.turns = append(s.turns, st)
		s.work.Signal()
	}
}

// writeAll writes what there is to send until the port ends.
func (s *session) writeAll() error {
	batch := make([]byte, 0, batchSize+turnSize+4096)
	for {
		s.mutex.Lock()
		for s.err == nil && len(s.control) == 0 && len(s.turns) == 0 {
			s.work.Wait()
		}
		if s.err != nil {
			s.mutex.Unlock()
			return s.err
		}
		batch = s.fill(batch[:0])
		s.mutex.Unlock()
		if len(batch) == 0 {
			continue // what was to be sent, the console no longer wants
		}
		if _, err := s.port.Write(padded(batch)); err != nil {
			return err
		}
	}
}

// fill gathers what is written at once: the frames of the session, then a piece of each stream by
// turns, so one that sends a whole game does not hold the small ones back.
func (s *session) fill(batch []byte) []byte {
	batch = append(batch, s.control...)
	s.control = s.control[:0]
	for len(s.turns) > 0 && len(batch) < batchSize {
		st := s.turns[0]
		s.turns = s.turns[1:]
		st.queued = false
		if n := min(st.outgoing.Len(), st.credit, turnSize, s.largest); n > 0 {
			batch = appendFrame(batch, header{kind: kindData, stream: st.id}, st.outgoing.Next(n))
			st.credit -= n
			st.changed.Broadcast()
		}
		if st.closed && st.outgoing.Len() == 0 {
			batch = appendFrame(batch, header{kind: kindClose, stream: st.id}, nil)
			st.told = true
			if st.ended {
				delete(s.streams, st.id)
			}
		}
		s.queue(st)
	}
	return batch
}
