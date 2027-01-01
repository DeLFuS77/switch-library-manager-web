// Package cable carries the requests of a console over a USB cable. The console shows itself as a
// USB serial port, whose driver every system already has, and the connections it would open over
// the network go through that port as streams of one session (see session.go). They are served by
// the web server of the app, as the ones of the network: nothing else can be reached by the cable.
package cable

import (
	"errors"
	"io"
)

// Device is what the port of a console is looked for by.
type Device struct {
	Vendor  uint16
	Product uint16
	// the start of its serial number, which is all macOS names a port by
	Serial string
}

// ErrNoPort is a computer with no console plugged in, or whose system NXDock is not looked for on.
var ErrNoPort = errors.New("no console is plugged in")

// Port is the open serial port of a console: reads give what has arrived, as soon as there is
// some, and closing it ends the reads and writes that wait.
type Port interface {
	io.ReadWriteCloser
	Name() string
}

// Find gives the paths of the ports of the consoles plugged in, none of them opened.
func Find(device Device) ([]string, error) { return findPorts(device) }

// Open opens the port of a console for this program only, and tells the console so.
func Open(path string) (Port, error) { return openPort(path) }
