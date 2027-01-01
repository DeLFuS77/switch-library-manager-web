//go:build linux || darwin

package cable

import (
	"os"

	"golang.org/x/sys/unix"
)

// makeRaw leaves the bytes of a terminal as they are: no line, echo, signal or conversion.
func makeRaw(state *unix.Termios) {
	state.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON | unix.IXOFF
	state.Oflag &^= unix.OPOST
	state.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	state.Cflag &^= unix.CSIZE | unix.PARENB
	state.Cflag |= unix.CS8 | unix.CREAD | unix.CLOCAL
	state.Cc[unix.VMIN], state.Cc[unix.VTIME] = 1, 0
}

// openPort opens the port without waiting, so closing it ends a read or a write that waits.
func openPort(path string) (Port, error) {
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	// a port is of one program
	if err = unix.IoctlSetInt(fd, unix.TIOCEXCL, 0); err == nil {
		err = rawTerminal(fd)
	}
	if err != nil {
		unix.Close(fd)
		return nil, &os.PathError{Op: "set up", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}
