package cable

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"
)

// stream is one connection of a console: a net.Conn for the web server.
type stream struct {
	s       *session
	id      uint16
	changed *sync.Cond // on the mutex of the session, which guards all of it

	incoming bytes.Buffer
	read     int // read since the other side was last given credit
	outgoing bytes.Buffer
	credit   int // what the other side can still take

	closed bool // closed here
	told   bool // and the other side knows
	ended  bool // closed by the other side
	broken bool // the session ended
	queued bool // among the turns of the session

	writing                     sync.Mutex // one write after another
	readDeadline, writeDeadline deadline
}

func (st *stream) sendable() bool {
	return !st.told && (st.outgoing.Len() > 0 && st.credit > 0 || st.closed && st.outgoing.Len() == 0)
}

func (st *stream) Read(data []byte) (int, error) {
	st.s.mutex.Lock()
	defer st.s.mutex.Unlock()
	for {
		switch {
		case st.closed:
			return 0, net.ErrClosed
		case st.readDeadline.passed:
			return 0, os.ErrDeadlineExceeded
		case st.incoming.Len() > 0:
			n, _ := st.incoming.Read(data)
			// credit goes back by halves of the window: not a frame for each little read
			if st.read += n; st.read >= st.s.own/2 && !st.ended {
				st.s.send(kindCredit, st.id, binary.LittleEndian.AppendUint32(nil, uint32(st.read)))
				st.read = 0
			}
			return n, nil
		case st.broken:
			return 0, syscall.ECONNRESET
		case st.ended:
			return 0, io.EOF
		case len(data) == 0:
			return 0, nil
		}
		st.changed.Wait()
	}
}

func (st *stream) Write(data []byte) (int, error) {
	st.writing.Lock()
	defer st.writing.Unlock()
	st.s.mutex.Lock()
	defer st.s.mutex.Unlock()
	written := 0
	for {
		switch {
		case st.closed:
			return written, net.ErrClosed
		case st.writeDeadline.passed:
			return written, os.ErrDeadlineExceeded
		case st.broken, st.ended:
			return written, syscall.EPIPE
		case written == len(data):
			return written, nil
		}
		if room := outgoingLimit - st.outgoing.Len(); room > 0 {
			n := min(room, len(data)-written)
			st.outgoing.Write(data[written : written+n])
			written += n
			st.s.queue(st)
			continue
		}
		st.changed.Wait()
	}
}

// Close closes the connection once what was written has been sent.
func (st *stream) Close() error {
	st.s.mutex.Lock()
	defer st.s.mutex.Unlock()
	if st.closed {
		return net.ErrClosed
	}
	st.close()
	return nil
}

func (st *stream) close() {
	st.closed = true
	st.incoming = bytes.Buffer{}
	st.readDeadline.set(st, time.Time{})
	st.writeDeadline.set(st, time.Time{})
	st.s.queue(st)
	st.changed.Broadcast()
}

// deadline is the time a read or a write waits until. The mutex of the session guards it.
type deadline struct {
	timer  *time.Timer
	round  int
	passed bool
}

func (d *deadline) set(st *stream, at time.Time) {
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.round++
	d.passed = false
	if !at.IsZero() {
		if left := time.Until(at); left <= 0 {
			d.passed = true
		} else {
			round := d.round
			d.timer = time.AfterFunc(left, func() {
				st.s.mutex.Lock()
				defer st.s.mutex.Unlock()
				if d.round == round {
					d.passed = true
					st.changed.Broadcast()
				}
			})
		}
	}
	st.changed.Broadcast()
}

func (st *stream) SetReadDeadline(at time.Time) error {
	st.s.mutex.Lock()
	defer st.s.mutex.Unlock()
	if st.closed {
		return net.ErrClosed
	}
	st.readDeadline.set(st, at)
	return nil
}

func (st *stream) SetWriteDeadline(at time.Time) error {
	st.s.mutex.Lock()
	defer st.s.mutex.Unlock()
	if st.closed {
		return net.ErrClosed
	}
	st.writeDeadline.set(st, at)
	return nil
}

func (st *stream) SetDeadline(at time.Time) error {
	if err := st.SetReadDeadline(at); err != nil {
		return err
	}
	return st.SetWriteDeadline(at)
}

// The addresses the two ends of a cable are told with. They are of no network: link-local ones,
// so who asks from there is somebody at home, and never this computer itself, which may do more
// than a console.
var (
	ownIP     = net.IPv4(169, 254, 85, 83)
	consoleIP = net.IPv4(169, 254, 85, 84)
)

// IsConsole tells the address of a console on a cable.
func IsConsole(ip net.IP) bool { return ip.Equal(consoleIP) }

func (st *stream) LocalAddr() net.Addr  { return &net.TCPAddr{IP: ownIP} }
func (st *stream) RemoteAddr() net.Addr { return &net.TCPAddr{IP: consoleIP, Port: int(st.id)} }
