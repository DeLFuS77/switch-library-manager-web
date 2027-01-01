package cable

import (
	"fmt"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// findPorts looks for the port macOS names after the serial number of the console, with a number
// after it. The "cu" one opens without waiting for a carrier.
func findPorts(device Device) ([]string, error) {
	return filepath.Glob("/dev/cu.usbmodem" + device.Serial + "*")
}

func rawTerminal(fd int) error {
	state, err := unix.IoctlGetTermios(fd, unix.TIOCGETA)
	if err != nil {
		return fmt.Errorf("it is not a serial port: %w", err)
	}
	makeRaw(state)
	return unix.IoctlSetTermios(fd, unix.TIOCSETA, state)
}
