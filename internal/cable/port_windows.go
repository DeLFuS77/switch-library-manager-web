package cable

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// GUID_DEVINTERFACE_COMPORT: the serial ports, by whatever driver
var comPorts = windows.GUID{Data1: 0x86E0D1E0, Data2: 0x8089, Data3: 0x11D0, Data4: [8]byte{0x9C, 0xE4, 0x08, 0x00, 0x3E, 0x30, 0x1F, 0x73}}

// findPorts asks for the interfaces of the serial ports, whose paths tell the vendor and the
// product: \\?\USB#VID_057E&PID_1234&MI_00#...#{86e0d1e0-...}. The path opens the port, so its COM
// number is never needed.
func findPorts(device Device) ([]string, error) {
	paths, err := windows.CM_Get_Device_Interface_List("", &comPorts, windows.CM_GET_DEVICE_INTERFACE_LIST_PRESENT)
	// no serial port at all is an error too
	if errors.Is(err, windows.ERROR_NO_SUCH_INTERFACE_DEVICE) || errors.Is(err, windows.CR_NO_SUCH_DEVICE_INTERFACE) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the serial ports could not be listed: %w", err)
	}
	return matchingPorts(paths, device), nil
}

func matchingPorts(paths []string, device Device) []string {
	found := []string{}
	for _, path := range paths {
		upper := strings.ToUpper(path)
		at := strings.Index(upper, fmt.Sprintf(`USB#VID_%04X&PID_%04X`, device.Vendor, device.Product))
		if at < 0 {
			continue
		}
		// the number goes on in no other product: "&MI_00" or "#" follows it
		if rest := upper[at+len(`USB#VID_0000&PID_0000`):]; strings.HasPrefix(rest, "#") || strings.HasPrefix(rest, "&") {
			found = append(found, path)
		}
	}
	return found
}

type windowsPort struct {
	path   string
	handle windows.Handle
	// one read and one write at once, each with its own event
	reading, writing sync.Mutex
	read, wrote      windows.Handle
	closing          chan struct{}
	once             sync.Once
	err              error
}

func openPort(path string) (Port, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// no sharing: a port is of one program
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	p := &windowsPort{path: path, handle: handle, closing: make(chan struct{})}
	if err := p.setUp(); err != nil {
		p.Close()
		return nil, &os.PathError{Op: "set up", Path: path, Err: err}
	}
	return p, nil
}

const (
	dcbBinary     = 1 << 0
	dcbDtrControl = 1 << 4  // DTR_CONTROL_ENABLE: DTR is raised, which tells the console the port is open
	dcbRtsControl = 1 << 12 // RTS_CONTROL_ENABLE
)

func (p *windowsPort) setUp() error {
	var err error
	if p.read, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		return err
	}
	if p.wrote, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		return err
	}
	// the size of the buffers is only a wish
	_ = windows.SetupComm(p.handle, 1<<20, 1<<20)
	state := windows.DCB{}
	state.DCBlength = uint32(unsafe.Sizeof(state))
	if err := windows.GetCommState(p.handle, &state); err != nil {
		return err
	}
	state.Flags = dcbBinary | dcbDtrControl | dcbRtsControl
	state.BaudRate, state.ByteSize, state.Parity, state.StopBits = 115200, 8, 0, 0
	if err := windows.SetCommState(p.handle, &state); err != nil {
		return err
	}
	// a read waits for the first bytes, a second at the most, and gives the ones that are there; a
	// write waits as long as the console takes
	return windows.SetCommTimeouts(p.handle, &windows.CommTimeouts{ReadIntervalTimeout: math.MaxUint32, ReadTotalTimeoutMultiplier: math.MaxUint32, ReadTotalTimeoutConstant: 1000})
}

func (p *windowsPort) Name() string { return p.path }

// do starts one read or write and waits for its end, or for the port to be closed.
func (p *windowsPort) do(event windows.Handle, start func(o *windows.Overlapped) error) (int, error) {
	select {
	case <-p.closing:
		return 0, os.ErrClosed
	default:
	}
	overlapped := windows.Overlapped{HEvent: event}
	if err := windows.ResetEvent(event); err != nil {
		return 0, err
	}
	if err := start(&overlapped); err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	// closed between the look above and the start: the close did not see it to cancel it
	select {
	case <-p.closing:
		_ = windows.CancelIoEx(p.handle, &overlapped)
	default:
	}
	var done uint32
	err := windows.GetOverlappedResult(p.handle, &overlapped, &done, true)
	if err != nil {
		select {
		case <-p.closing:
			err = os.ErrClosed
		default:
		}
	}
	return int(done), err
}

func (p *windowsPort) Read(data []byte) (int, error) {
	p.reading.Lock()
	defer p.reading.Unlock()
	if len(data) == 0 {
		return 0, nil
	}
	for {
		n, err := p.do(p.read, func(o *windows.Overlapped) error { return windows.ReadFile(p.handle, data, nil, o) })
		// nothing in a second: the port is still there
		if n > 0 || err != nil {
			return n, err
		}
	}
}

func (p *windowsPort) Write(data []byte) (int, error) {
	p.writing.Lock()
	defer p.writing.Unlock()
	written := 0
	for written < len(data) {
		n, err := p.do(p.wrote, func(o *windows.Overlapped) error { return windows.WriteFile(p.handle, data[written:], nil, o) })
		written += n
		if err != nil {
			return written, err
		}
		if n == 0 {
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

func (p *windowsPort) Close() error {
	p.once.Do(func() {
		close(p.closing)
		_ = windows.CancelIoEx(p.handle, nil)
		// the read and the write that were waiting have ended before their events go
		p.reading.Lock()
		defer p.reading.Unlock()
		p.writing.Lock()
		defer p.writing.Unlock()
		p.err = windows.CloseHandle(p.handle)
		for _, event := range []windows.Handle{p.read, p.wrote} {
			if event != 0 {
				windows.CloseHandle(event)
			}
		}
	})
	return p.err
}
