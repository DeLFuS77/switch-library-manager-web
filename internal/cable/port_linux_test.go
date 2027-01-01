package cable

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestFindPorts(t *testing.T) {
	root := t.TempDir()
	defer func(before string) { ttyFolder = before }(ttyFolder)
	ttyFolder = filepath.Join(root, "class", "tty")
	for name, ids := range map[string][2]string{"ttyACM0": {"057e", "3e51"}, "ttyACM1": {"2341", "0043"}, "ttyACM2": {"057e", "3e51"}, "ttyS0": {"057e", "3e51"}} {
		usb := filepath.Join(root, "devices", name)
		for _, folder := range []string{filepath.Join(usb, "1-1:1.0"), filepath.Join(ttyFolder, name)} {
			if err := os.MkdirAll(folder, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		os.WriteFile(filepath.Join(usb, "idVendor"), []byte(ids[0]+"\n"), 0o644)
		os.WriteFile(filepath.Join(usb, "idProduct"), []byte(ids[1]+"\n"), 0o644)
		if err := os.Symlink(filepath.Join(usb, "1-1:1.0"), filepath.Join(ttyFolder, name, "device")); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := Find(Device{Vendor: 0x057E, Product: 0x3E51}); err != nil || !slices.Equal(got, []string{"/dev/ttyACM0", "/dev/ttyACM2"}) {
		t.Errorf("found %q, %v", got, err)
	}
}

// A terminal leaves every byte as it is, both ways, and closing it ends the read that waits.
func TestOpenPort(t *testing.T) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip(err)
	}
	defer master.Close()
	unlock := 0
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, unlock); err != nil {
		t.Fatal(err)
	}
	number, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	port, err := Open(fmt.Sprintf("/dev/pts/%d", number))
	if err != nil {
		t.Fatal(err)
	}
	all := make([]byte, 256)
	for i := range all {
		all[i] = byte(i)
	}
	got := make([]byte, 256)
	if _, err := master.Write(all); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(port, got); err != nil || !bytes.Equal(got, all) {
		t.Errorf("from the console: %x, %v", got, err)
	}
	if _, err := port.Write(all); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(master, got); err != nil || !bytes.Equal(got, all) {
		t.Errorf("to the console: %x, %v", got, err)
	}
	ended := make(chan error)
	go func() {
		_, err := port.Read(got)
		ended <- err
	}()
	time.Sleep(20 * time.Millisecond)
	port.Close()
	select {
	case err := <-ended:
		if !errors.Is(err, os.ErrClosed) {
			t.Errorf("the read ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read goes on in a closed port")
	}
	if _, err := Open(filepath.Join(t.TempDir(), "none")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no port there: %v", err)
	}
}
