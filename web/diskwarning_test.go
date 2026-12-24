package web

import (
	"github.com/dtrunk90/switch-library-manager-web/internal/diskfree"
	"os"
	"strings"
	"testing"
)

func TestMeasureLowDisks(t *testing.T) {
	folder := t.TempDir()
	free, total, err := diskfree.Space(folder)
	if err != nil || total == 0 || free > total {
		t.Fatalf("diskfree.Space = %v, %v, %v", free, total, err)
	}
	// every volume is short of space below 101%, and none below 0%
	if low := measureLowDisks([]string{folder, folder}, 101, ^uint64(0)); len(low) != 1 || low[0].Total != int64(total) {
		t.Errorf("a volume below 101%% free: %+v", low)
	}
	if low := measureLowDisks([]string{folder}, 0, ^uint64(0)); len(low) != 0 {
		t.Errorf("a volume below 0%% free: %+v", low)
	}
	if low := measureLowDisks([]string{folder + string(os.PathSeparator) + "missing"}, 101, ^uint64(0)); len(low) != 0 {
		t.Errorf("a missing folder: %+v", low)
	}
}

// Two folders of a disk are one disk even when something is written between both measures, and two
// disks of the same size are not.
func TestSameDisk(t *testing.T) {
	const gb = uint64(1) << 30
	library := measuredDisk{volume: "x:", free: 20 * gb, total: 1000 * gb}
	for _, c := range []struct {
		other measuredDisk
		same  bool
	}{
		{measuredDisk{"x:", 20*gb - 16384, 1000 * gb}, true},
		{measuredDisk{"pool", 20 * gb, 1000 * gb}, true},
		{measuredDisk{"x:", 300 * gb, 1000 * gb}, false},
		{measuredDisk{"y:", 20*gb - 16384, 1000 * gb}, false},
		{measuredDisk{"x:", 20 * gb, 500 * gb}, false},
	} {
		if library.same(c.other) != c.same || c.other.same(library) != c.same {
			t.Errorf("%+v: same %v", c.other, !c.same)
		}
	}
}

// A big disk with a small share free still has room: 89 GB free on 1 TB was told short of
// space. A small disk is, below 10%; and any disk is with little left.
func TestShortOfSpaceOnBigDisks(t *testing.T) {
	const gb = uint64(1) << 30
	cases := []struct {
		free, total uint64
		short       bool
	}{
		{89 * gb, 1000 * gb, false},
		{1500 * gb, 20000 * gb, false},
		{40 * gb, 1000 * gb, true},
		{20 * gb, 256 * gb, true},
		{30 * gb, 256 * gb, false},
	}
	for _, c := range cases {
		if got := shortOfSpace(c.free, c.total, lowDiskPercent, lowDiskCeiling); got != c.short {
			t.Errorf("%d GB free of %d GB: short %v", c.free/gb, c.total/gb, got)
		}
	}
}

func TestRoomToCompress(t *testing.T) {
	folder := t.TempDir()
	if !roomToCompress(folder+string(os.PathSeparator)+"game.nsp", 1<<20) {
		t.Error("no room for 1 MiB")
	}
	if roomToCompress(folder+string(os.PathSeparator)+"game.nsp", 1<<62) {
		t.Error("room for 4 EiB")
	}
}

// The header warns the administrators of a volume short of space, with its free space; the
// others do not see the paths of the folders.
func TestLowDiskBanner(t *testing.T) {
	set, err := parseTemplates(os.DirFS(".."), "resources/layout.html", "resources/partials/*.html", "resources/pages/maintenance.html")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	data := MaintenancePageData{GlobalPageData: GlobalPageData{IsKeysFileAvailable: true, Auth: AuthInfo{IsAdmin: true}, LowDisks: []LowDisk{{Folder: "/mnt/games", Free: 3 << 30, Total: 100 << 30, Percent: 3}}}}
	if err := set["es"].ExecuteTemplate(&out, "layout", data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Quedan 3,0 GB en games") || !strings.Contains(out.String(), "Carpeta: /mnt/games") {
		t.Errorf("no warning in the header")
	}
	out.Reset()
	data.Auth = AuthInfo{Role: ROLE_VIEWER}
	if err := set["es"].ExecuteTemplate(&out, "layout", data); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "/mnt/games") {
		t.Errorf("a user who only looks sees the path")
	}
}
