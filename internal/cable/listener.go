package cable

import (
	"net"
	"sync"
	"time"
)

// lookEvery is how often a console just plugged in is looked for.
var lookEvery = 2 * time.Second

// NXDock is what NXDock tells of itself on a cable.
var NXDock = Device{Vendor: 0x057E, Product: 0x3E50, Serial: "NXDOCKCABLE"}

// Carries tells whether a connection came over a cable: a listener gave it. An address says nothing,
// for any computer of a network can take one.
func Carries(conn net.Conn) bool {
	_, ok := conn.(*stream)
	return ok
}

// Listener gives the connections of the consoles plugged into this computer, now and later, for
// a web server to serve.
type Listener struct {
	device Device
	log    func(format string, args ...any)
	find   func(Device) ([]string, error)
	open   func(string) (Port, error)

	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
	wait   sync.WaitGroup

	mutex sync.Mutex
	ports map[string]Port // the open ones; nil while one is being opened
	told  map[string]bool // the ones whose failure was logged
}

// Listen looks for consoles until the listener is closed. log tells what happens to them.
func Listen(device Device, log func(format string, args ...any)) *Listener {
	return listen(device, log, Find, Open)
}

func listen(device Device, log func(format string, args ...any), find func(Device) ([]string, error), open func(string) (Port, error)) *Listener {
	l := &Listener{device: device, log: log, find: find, open: open, conns: make(chan net.Conn, maxStreams), closed: make(chan struct{}),
		ports: map[string]Port{}, told: map[string]bool{}}
	l.wait.Add(1)
	go l.look()
	return l
}

func (l *Listener) look() {
	defer l.wait.Done()
	ticker := time.NewTicker(lookEvery)
	defer ticker.Stop()
	for {
		paths, err := l.find(l.device)
		if err != nil {
			l.fail("", "Consoles on a USB cable cannot be looked for: %v", err)
		}
		here := map[string]bool{"": err != nil}
		l.mutex.Lock()
		for _, path := range paths {
			here[path] = true
			if _, busy := l.ports[path]; !busy {
				l.ports[path] = nil
				l.wait.Add(1)
				go l.carry(path)
			}
		}
		// plugged in again, one that failed is told of again
		for path := range l.told {
			if !here[path] {
				delete(l.told, path)
			}
		}
		l.mutex.Unlock()
		select {
		case <-l.closed:
			return
		case <-ticker.C:
		}
	}
}

// fail logs a failure once, not every time it is tried again.
func (l *Listener) fail(path string, format string, args ...any) {
	l.mutex.Lock()
	told := l.told[path]
	l.told[path] = true
	l.mutex.Unlock()
	if !told {
		l.log(format, args...)
	}
}

// carry serves one port until it ends.
func (l *Listener) carry(path string) {
	defer l.wait.Done()
	defer func() {
		l.mutex.Lock()
		delete(l.ports, path)
		l.mutex.Unlock()
	}()
	port, err := l.open(path)
	if err != nil {
		l.fail(path, "The console on the USB cable cannot be reached: %v", err)
		return
	}
	l.mutex.Lock()
	select {
	case <-l.closed:
		l.mutex.Unlock()
		port.Close()
		return
	default:
	}
	l.ports[path] = port
	delete(l.told, path)
	l.mutex.Unlock()
	l.log("A console is on the USB cable: %s", path)
	err = newSession(port, l.give, l.log).run()
	l.log("The console on the USB cable is gone: %v", err)
}

func (l *Listener) give(conn net.Conn) bool {
	select {
	case <-l.closed:
		return false
	case l.conns <- conn:
		return true
	}
}

// Consoles is how many are on a cable now.
func (l *Listener) Consoles() int {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	n := 0
	for _, port := range l.ports {
		if port != nil {
			n++
		}
	}
	return n
}

func (l *Listener) Accept() (net.Conn, error) {
	select {
	case <-l.closed:
		return nil, net.ErrClosed
	case conn := <-l.conns:
		return conn, nil
	}
}

// Close closes the ports, so their connections fail, and waits until nothing of them is left.
func (l *Listener) Close() error {
	l.once.Do(func() {
		l.mutex.Lock()
		close(l.closed)
		for _, port := range l.ports {
			if port != nil {
				port.Close()
			}
		}
		l.mutex.Unlock()
	})
	l.wait.Wait()
	return nil
}

func (l *Listener) Addr() net.Addr { return &net.TCPAddr{IP: ownIP} }
