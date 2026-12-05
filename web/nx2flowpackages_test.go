package web

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/internal/testnup"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// nx2-flow opens a NUP of up to 64 titles and refuses one with more as a whole: SLMW says so
// before it sends such a NUP, and sends any other.
func TestNx2flowRefusesANupOfMoreThanSixtyFourTitles(t *testing.T) {
	nupOf := func(titles int) string {
		t.Helper()
		packages := []testnup.Package{{TitleId: 0x0100000000010000, Kind: switchfs.NupKindBase}}
		for i := 1; i < titles; i++ {
			packages = append(packages, testnup.Package{TitleId: 0x0100000000011000 + uint64(i), Kind: switchfs.NupKindAddon})
		}
		path := filepath.Join(t.TempDir(), "game.nup")
		if err := os.WriteFile(path, testnup.Build(packages), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, titles := range []int{1, 64} {
		if err := nx2flowOpens(nupOf(titles)); err != nil {
			t.Errorf("%d titles: %v", titles, err)
		}
	}
	err := nx2flowOpens(nupOf(65))
	if err == nil {
		t.Fatal("a NUP of 65 titles is sent")
	}
	for _, part := range []string{"nx2-flow does not open it", "up to 64 titles", "this one has 65"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the note lacks %q: %v", part, err)
		}
	}
	if err := nx2flowOpens(filepath.Join(t.TempDir(), "missing.nup")); err != nil {
		t.Errorf("a NUP not read here: %v", err)
	}
}
