package cable

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// ttyFolder is where Linux lists its serial ports.
var ttyFolder = "/sys/class/tty"

// findPorts looks for the ports of the cdc_acm driver whose USB device is the console.
func findPorts(device Device) ([]string, error) {
	entries, err := filepath.Glob(filepath.Join(ttyFolder, "ttyACM*"))
	if err != nil {
		return nil, err
	}
	found := []string{}
	for _, entry := range entries {
		// its interface, and the device above it
		usb, err := filepath.EvalSymlinks(filepath.Join(entry, "device"))
		if err != nil {
			continue
		}
		if hexFile(filepath.Join(filepath.Dir(usb), "idVendor")) == int(device.Vendor) && hexFile(filepath.Join(filepath.Dir(usb), "idProduct")) == int(device.Product) {
			found = append(found, "/dev/"+filepath.Base(entry))
		}
	}
	return found, nil
}

func hexFile(path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	number, err := strconv.ParseUint(strings.TrimSpace(string(data)), 16, 16)
	if err != nil {
		return -1
	}
	return int(number)
}

func rawTerminal(fd int) error {
	state, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return fmt.Errorf("it is not a serial port: %w", err)
	}
	makeRaw(state)
	return unix.IoctlSetTermios(fd, unix.TCSETS, state)
}
