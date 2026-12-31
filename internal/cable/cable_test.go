package cable

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The bytes of the frames, which NXDock writes and reads too: its tests have the same ones.
func TestFrameBytes(t *testing.T) {
	hello := greeting{version: 1, window: 262144, largest: 65536}
	for i := range hello.nonce {
		hello.nonce[i] = byte(i)
	}
	for want, got := range map[string][]byte{
		"4e58434201000000" + "1c000000" + "37fe52cf" + "000102030405060708090a0b0c0d0e0f" + "0100" + "0000" + "00000400" + "00000100": appendFrame(nil, header{kind: kindHello}, hello.data()),
		"4e58434204000700" + "03000000" + "48fd2317" + "616263":                                                                       appendFrame(nil, header{kind: kindData, stream: 7}, []byte("abc")),
		"4e58434209000000" + "00000000" + "e9125cfa":                                                                                  appendFrame(nil, header{kind: kindPad}, nil),
	} {
		if hex.EncodeToString(got) != want {
			t.Errorf("a frame is\n%s, want\n%s", hex.EncodeToString(got), want)
		}
		h, ok := parseHeader(got)
		if !ok || int(h.size) != len(got)-headerSize || !h.right(got[headerSize:]) {
			t.Errorf("a frame is read as %+v, %v", h, ok)
		}
		for i := range got {
			broken := slices.Clone(got)
			broken[i] ^= 0x10
			if h, ok := parseHeader(broken); ok && int(h.size) == len(got)-headerSize && h.right(broken[headerSize:]) {
				t.Errorf("byte %d changed, and it is still a frame", i)
			}
		}
	}
	if g, ok := parseGreeting(hello.data()); !ok || g != hello {
		t.Errorf("a hello is read as %+v, %v", g, ok)
	}
	if _, ok := parseHeader(append(header{kind: kindData, size: largestData + 1}.start(nil), 0, 0, 0, 0)); ok {
		t.Error("a frame larger than any")
	}
	for size := range 200 {
		if got := padded(appendFrame(nil, header{kind: kindData}, make([]byte, size))); len(got)%smallPacket == 0 {
			t.Errorf("%d bytes are written as whole packets", size)
		}
	}
}

// console is the other side: NXDock, as far as the computer can tell.
type console struct {
	*session
	next uint16
}

type leftover struct {
	io.Reader
	io.WriteCloser
}

// plug says hello through a port and goes on once it is answered.
func plug(t *testing.T, port io.ReadWriteCloser) *console {
	t.Helper()
	hello := greeting{version: 1, window: 128 << 10, largest: 16 << 10}
	binary.LittleEndian.PutUint64(hello.nonce[:], rand.Uint64())
	reader := bufio.NewReader(port)
	if _, err := port.Write(padded(appendFrame(nil, header{kind: kindHello}, hello.data()))); err != nil {
		t.Fatal(err)
	}
	for {
		start, err := reader.Peek(headerSize)
		if err != nil {
			t.Fatal(err)
		}
		h, ok := parseHeader(start)
		if !ok {
			reader.Discard(1)
			continue
		}
		data := make([]byte, headerSize+int(h.size))
		if _, err := io.ReadFull(reader, data); err != nil {
			t.Fatal(err)
		}
		if g, ok := parseGreeting(data[headerSize:]); h.kind == kindWelcome && ok && g.nonce == hello.nonce {
			c := &console{session: newSession(leftover{reader, port}, nil, t.Logf)}
			c.greeted, c.own, c.window, c.largest = true, int(hello.window), int(g.window), int(g.largest)
			go c.run()
			return c
		}
	}
}

func (c *console) dial() net.Conn {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	c.next++
	st := c.open(c.next)
	c.send(kindOpen, st.id, nil)
	return st
}

func (c *console) client() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxConnsPerHost: 12, DialContext: func(context.Context, string, string) (net.Conn, error) { return c.dial(), nil }}}
}

// wire is both ends of a cable that keeps what is written until it is read, as USB does.
type wire struct {
	mutex   sync.Mutex
	changed *sync.Cond
	data    [2]bytes.Buffer
	closed  bool
	writes  atomic.Int64
	whole   atomic.Int64 // writes that end in a whole packet
}

type end struct {
	*wire
	side int
}

func newWire() (end, end) {
	w := &wire{}
	w.changed = sync.NewCond(&w.mutex)
	return end{w, 0}, end{w, 1}
}

func (e end) Name() string { return "wire" }

func (e end) Read(data []byte) (int, error) {
	e.mutex.Lock()
	defer e.mutex.Unlock()
	for e.data[e.side].Len() == 0 {
		if e.closed {
			return 0, os.ErrClosed
		}
		e.changed.Wait()
	}
	n, _ := e.data[e.side].Read(data)
	e.changed.Broadcast()
	return n, nil
}

func (e end) Write(data []byte) (int, error) {
	e.mutex.Lock()
	defer e.mutex.Unlock()
	e.writes.Add(1)
	if len(data)%smallPacket == 0 {
		e.whole.Add(1)
	}
	for e.data[1-e.side].Len() > 1<<20 && !e.closed {
		e.changed.Wait()
	}
	if e.closed {
		return 0, os.ErrClosed
	}
	e.changed.Broadcast()
	return e.data[1-e.side].Write(data)
}

func (e end) Close() error {
	e.mutex.Lock()
	defer e.mutex.Unlock()
	e.closed = true
	e.changed.Broadcast()
	return nil
}

type carried struct{}

// shelf is a web server on the cables of a listener whose ports are the ones given.
func shelf(t *testing.T, ports ...Port) *Listener {
	t.Helper()
	before := lookEvery
	lookEvery = 5 * time.Millisecond
	var mutex sync.Mutex
	listener := listen(Device{}, t.Logf, func(Device) ([]string, error) {
		mutex.Lock()
		defer mutex.Unlock()
		paths := []string{}
		for i := range ports {
			paths = append(paths, strconv.Itoa(i))
		}
		return paths, nil
	}, func(path string) (Port, error) {
		mutex.Lock()
		defer mutex.Unlock()
		i, _ := strconv.Atoi(path)
		port := ports[i]
		ports[i] = nil
		if port == nil {
			return nil, errors.New("it was opened before")
		}
		return port, nil
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/bytes/{size}", func(w http.ResponseWriter, r *http.Request) {
		size, _ := strconv.Atoi(r.PathValue("size"))
		w.Header().Set("Content-Length", strconv.Itoa(size))
		w.Write(pattern(size))
	})
	mux.HandleFunc("POST /sum", func(w http.ResponseWriter, r *http.Request) {
		hash := sha256.New()
		io.Copy(hash, r.Body)
		fmt.Fprintf(w, "%x", hash.Sum(nil))
	})
	mux.HandleFunc("/from", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, r.RemoteAddr) })
	mux.HandleFunc("/carried", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Context().Value(carried{})) })
	mux.HandleFunc("/gone", func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: time.Minute,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, carried{}, Carries(conn))
		}}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		server.Close()
		<-done
		listener.Close()
		lookEvery = before
	})
	return listener
}

func pattern(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i*31 + i>>8)
	}
	return data
}

func get(client *http.Client, path string) ([]byte, error) {
	response, err := client.Get("http://localhost" + path)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	return io.ReadAll(response.Body)
}

// The web server answers over the cable as over the network: several things at once, small and
// large, in both directions.
func TestRequestsOverTheCable(t *testing.T) {
	near, far := newWire()
	listener := shelf(t, near)
	client := plug(t, far).client()
	if listener.Consoles() != 1 {
		t.Errorf("%d consoles", listener.Consoles())
	}
	var wait sync.WaitGroup
	for i := range 8 {
		for _, size := range []int{0, 1, 47, 48, 49, 16 << 10, 200<<10 + i, 3<<20 + i} {
			wait.Add(1)
			go func() {
				defer wait.Done()
				if got, err := get(client, fmt.Sprintf("/bytes/%d", size)); err != nil || !bytes.Equal(got, pattern(size)) {
					t.Errorf("%d bytes: %d came, %v", size, len(got), err)
				}
				response, err := client.Post("http://localhost/sum", "", bytes.NewReader(pattern(size)))
				if err != nil {
					t.Errorf("sending %d bytes: %v", size, err)
					return
				}
				defer response.Body.Close()
				if sum, _ := io.ReadAll(response.Body); string(sum) != fmt.Sprintf("%x", sha256.Sum256(pattern(size))) {
					t.Errorf("sending %d bytes: they are others", size)
				}
			}()
		}
	}
	wait.Wait()
	if from, err := get(client, "/from"); err != nil || !strings.HasPrefix(string(from), "169.254.85.84:") {
		t.Errorf("the console asks from %s, %v", from, err)
	}
	if told, err := get(client, "/carried"); err != nil || string(told) != "true" {
		t.Errorf("a connection of the cable is not known as one: %s, %v", told, err)
	}
	if whole := near.whole.Load(); whole != 0 {
		t.Errorf("%d of %d writes end in a whole packet", whole, near.writes.Load())
	}
}

// What a console leaves half read does not stop the rest, and is let go when it closes it.
func TestAStreamNobodyReads(t *testing.T) {
	near, far := newWire()
	shelf(t, near)
	c := plug(t, far)
	stuck := c.dial()
	io.WriteString(stuck, "GET /bytes/50000000 HTTP/1.1\r\nHost: localhost\r\n\r\n")
	if got, err := get(c.client(), "/bytes/3000000"); err != nil || len(got) != 3000000 {
		t.Fatalf("beside a stream nobody reads: %d bytes, %v", len(got), err)
	}
	waiting := c.dial()
	io.WriteString(waiting, "GET /gone HTTP/1.1\r\nHost: localhost\r\n\r\n")
	time.Sleep(20 * time.Millisecond)
	stuck.Close()
	waiting.Close()
	for wait := 0; ; wait++ {
		c.mutex.Lock()
		left := len(c.streams)
		c.mutex.Unlock()
		if left <= 1 { // the one the client keeps for what it asks for next
			break
		}
		if wait > 400 {
			t.Fatalf("%d streams left", left)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A read and a write end at their deadline, and go on once it is moved.
func TestDeadlines(t *testing.T) {
	near, far := newWire()
	ours := make(chan net.Conn, 1)
	s := newSession(near, func(conn net.Conn) bool { ours <- conn; return true }, t.Logf)
	go s.run()
	theirs := plug(t, far).dial()
	conn := <-ours
	conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a read past its deadline: %v", err)
	}
	var timeout net.Error
	if _, err := conn.Read(make([]byte, 1)); !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Errorf("another: %v", err)
	}
	conn.SetReadDeadline(time.Time{})
	io.WriteString(theirs, "x")
	if n, err := conn.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Errorf("without a deadline: %d, %v", n, err)
	}
	conn.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
	if n, err := conn.Write(make([]byte, 10<<20)); !errors.Is(err, os.ErrDeadlineExceeded) || n < 256<<10 || n > 512<<10 {
		t.Errorf("a write nobody reads: %d bytes, %v", n, err)
	}
	conn.Close()
	if _, err := conn.Write([]byte("x")); !errors.Is(err, net.ErrClosed) {
		t.Errorf("a write once closed: %v", err)
	}
	near.Close()
	if _, err := theirs.Read(nil); err != nil {
		t.Errorf("nothing read from the console: %v", err)
	}
	if _, err := io.Copy(io.Discard, theirs); err == nil {
		t.Error("the cable was pulled, and the console sees the end of what it asked for")
	}
}

// What a session before left in the cable, a hello repeated and bytes that are no frame end in a
// session that works.
func TestSessionStartsAgain(t *testing.T) {
	near, far := newWire()
	shelf(t, near)
	half := appendFrame(nil, header{kind: kindData, stream: 3}, pattern(5000))
	far.Write(half[:3000])
	far.Write([]byte("NXCBNXNXCB"))
	first := plug(t, far)
	if got, err := get(first.client(), "/bytes/100000"); err != nil || len(got) != 100000 {
		t.Fatalf("after old bytes: %d, %v", len(got), err)
	}
	// out of step: the computer says bye, and the hello of the next session is heard
	first.mutex.Lock()
	first.control = append(first.control, "these bytes are no frame, and there are more than a header of them"...)
	first.work.Signal()
	first.mutex.Unlock()
	for {
		first.mutex.Lock()
		greeted := first.greeted
		first.mutex.Unlock()
		if !greeted {
			break
		}
		time.Sleep(time.Millisecond)
	}
	// the console goes on with the same port: its reader is still the one of the first session
	hello := greeting{version: 9, window: 128 << 10, largest: 1 << 20}
	first.mutex.Lock()
	first.send(kindHello, 0, hello.data())
	first.greeted = true
	first.window, first.largest = ownWindow, largestData
	first.mutex.Unlock()
	if got, err := get((&console{session: first.session, next: 40}).client(), "/bytes/100000"); err != nil || len(got) != 100000 {
		t.Fatalf("in the next session: %d, %v", len(got), err)
	}
}

// A frame left halfway, and the hello of the next session taken for the rest of it.
func TestHelloInsideAFrame(t *testing.T) {
	if testing.Short() {
		t.Skip("it waits for more than two seconds")
	}
	near, far := newWire()
	shelf(t, near)
	hello := appendFrame(nil, header{kind: kindHello}, greeting{version: 1, window: 1 << 20, largest: 1 << 16}.data())
	far.Write(hello)
	far.Write(appendFrame(nil, header{kind: kindOpen, stream: 1}, nil))
	far.Write(appendFrame(nil, header{kind: kindData, stream: 1}, pattern(60000))[:100])
	stop := time.After(10 * time.Second)
	heard := make(chan bool)
	go func() {
		// the first welcome, and the one of a hello that was heard later
		data, welcomes := []byte{}, 0
		buffer := make([]byte, 4096)
		for welcomes < 2 {
			n, err := far.Read(buffer)
			if err != nil {
				return
			}
			data = append(data, buffer[:n]...)
			welcomes = bytes.Count(data, []byte("NXCB\x02"))
		}
		close(heard)
	}()
	for {
		select {
		case <-heard:
			return
		case <-stop:
			t.Fatal("the hello was never heard")
		case <-time.After(200 * time.Millisecond):
			far.Write(hello)
		}
	}
}

// A console that does not keep to the protocol loses its session; it cannot make the app keep
// more than its windows.
func TestAConsoleThatCheats(t *testing.T) {
	hello := appendFrame(nil, header{kind: kindHello}, greeting{version: 1, window: 1 << 20, largest: 1 << 16}.data())
	open := appendFrame(nil, header{kind: kindOpen, stream: 1}, nil)
	data := appendFrame(nil, header{kind: kindData, stream: 1}, pattern(largestData))
	for name, frames := range map[string][][]byte{
		"more than the window":   {hello, open, data, data, data, data, data},
		"a stream not open":      {hello, data},
		"a stream opened twice":  {hello, open, open},
		"a stream closed twice":  {hello, open, appendFrame(nil, header{kind: kindClose, stream: 1}, nil), appendFrame(nil, header{kind: kindClose, stream: 1}, nil)},
		"credit out of nowhere":  {hello, open, appendFrame(nil, header{kind: kindCredit, stream: 1}, []byte{0, 0, 0, 1})},
		"credit without a size":  {hello, open, appendFrame(nil, header{kind: kindCredit, stream: 1}, nil)},
		"a hello that says less": {hello, appendFrame(nil, header{kind: kindHello}, []byte("short"))},
	} {
		t.Run(name, func(t *testing.T) {
			near, far := newWire()
			var kept atomic.Pointer[stream]
			s := newSession(near, func(conn net.Conn) bool { kept.Store(conn.(*stream)); return true }, func(string, ...any) {})
			go s.run()
			defer near.Close()
			for _, frame := range frames {
				far.Write(frame)
			}
			got := []byte{}
			buffer := make([]byte, 4096)
			for !bytes.Contains(got, []byte("NXCB\x0a")) {
				n, err := far.Read(buffer)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, buffer[:n]...)
			}
			if conn := kept.Load(); conn != nil {
				if _, err := io.Copy(io.Discard, conn); err == nil {
					t.Error("its connection goes on")
				}
			}
		})
	}
}

// Closing the listener leaves nothing behind.
func TestListenerCloses(t *testing.T) {
	before := runtime.NumGoroutine()
	near, far := newWire()
	listener := listen(Device{}, t.Logf, func(Device) ([]string, error) { return []string{"one", "another"}, nil }, func(path string) (Port, error) {
		if path == "another" {
			return nil, errors.New("it is of another program")
		}
		return near, nil
	})
	c := plug(t, far)
	conn := c.dial()
	accepted, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	listener.Close()
	if _, err := accepted.Read(make([]byte, 1)); err == nil {
		t.Error("a connection outlives its listener")
	}
	if _, err := listener.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("closed: %v", err)
	}
	conn.Close()
	for wait := 0; runtime.NumGoroutine() > before; wait++ {
		if wait > 200 {
			t.Fatalf("%d goroutines, %d before", runtime.NumGoroutine(), before)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func BenchmarkCable(b *testing.B) {
	near, far := newWire()
	ours := make(chan net.Conn, 1)
	s := newSession(near, func(conn net.Conn) bool { ours <- conn; return true }, b.Logf)
	go s.run()
	defer near.Close()
	hello := greeting{version: 1, window: 256 << 10, largest: largestData}
	far.Write(appendFrame(nil, header{kind: kindHello}, hello.data()))
	c := &console{session: newSession(far, nil, b.Logf)}
	c.greeted, c.own, c.window, c.largest = true, 256<<10, ownWindow, largestData
	go c.run()
	theirs := c.dial()
	conn := <-ours
	piece := make([]byte, 1<<20)
	b.SetBytes(int64(len(piece)))
	go func() {
		for {
			if _, err := conn.Write(piece); err != nil {
				return
			}
		}
	}()
	for b.Loop() {
		io.ReadFull(theirs, piece)
	}
}
