package cable

import (
	"slices"
	"testing"
)

func TestMatchingPorts(t *testing.T) {
	paths := []string{
		`\\?\USB#VID_057E&PID_3E51&MI_00#7&1a2b3c&0&0000#{86e0d1e0-8089-11d0-9ce4-08003e301f73}`,
		`\\?\usb#vid_057e&pid_3e51#SERIAL#{86e0d1e0-8089-11d0-9ce4-08003e301f73}`,
		`\\?\USB#VID_057E&PID_3E52&MI_00#7&1a2b3c&0&0000#{86e0d1e0-8089-11d0-9ce4-08003e301f73}`,
		`\\?\USB#VID_1A86&PID_7523#5&1#{86e0d1e0-8089-11d0-9ce4-08003e301f73}`,
		`\\?\ACPI#PNP0501#1#{86e0d1e0-8089-11d0-9ce4-08003e301f73}`,
	}
	if got := matchingPorts(paths, Device{Vendor: 0x057E, Product: 0x3E51}); !slices.Equal(got, paths[:2]) {
		t.Errorf("found %q", got)
	}
	if _, err := Find(Device{Vendor: 0x057E, Product: 0x3E51}); err != nil {
		t.Errorf("the ports of this computer: %v", err)
	}
}
