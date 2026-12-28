//go:build cgo

package optimize

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"github.com/dtrunk90/switch-library-manager-web/switchfs/internal/testgame"
	"github.com/dtrunk90/switch-library-manager-web/switchfs/internal/testkit"
)

// card makes an XCI, or an XCZ, of an NSP of the tests, in a folder of its own.
func card(t *testing.T, nsp string, compressed bool) string {
	t.Helper()
	xci := filepath.Join(t.TempDir(), strings.TrimSuffix(filepath.Base(nsp), ".nsp")+".xci")
	if err := switchfs.ConvertNspToXci(context.Background(), nsp, xci, nil); err != nil {
		t.Fatal(err)
	}
	if !compressed {
		return xci
	}
	xcz := switchfs.CompressedPath(xci)
	if _, err := switchfs.CompressGame(context.Background(), xci, xcz, switchfs.CompressOptions{}); err != nil {
		t.Fatal(err)
	}
	return xcz
}

// steps keeps the steps a work told, once each.
type steps []string

func (s *steps) tell(step string, _, _ int64) {
	if !slices.Contains(*s, step) {
		*s = append(*s, step)
	}
}

// A game card is read where it is: nothing is written to read an XCI, and of an XCZ only the XCI
// it holds. The files of the game and its update are the ones of their NSP, and nothing is left.
func TestCardReadInPlace(t *testing.T) {
	g := syntheticGame(t)
	for _, c := range []struct {
		name       string
		compressed bool
		written    []string
	}{{"xci", false, nil}, {"xcz", true, []string{".xci", ".xci"}}} {
		t.Run(c.name, func(t *testing.T) {
			work, told := t.TempDir(), steps{}
			game, err := OpenNupGame(context.Background(), []string{card(t, g.Base.Path, c.compressed), card(t, g.Update.Path, c.compressed)}, work, told.tell)
			if err != nil {
				t.Fatal(err)
			}
			defer game.Close()
			written := []string{}
			for _, name := range testkit.List(work) {
				written = append(written, filepath.Ext(name))
			}
			if !slices.Equal(written, c.written) || slices.Contains(told, "Decompressing") != c.compressed {
				t.Fatalf("written to read it: %v, steps %v", testkit.List(work), told)
			}
			if len(game.Packages) != 2 {
				t.Fatalf("%d packages", len(game.Packages))
			}
			for i, title := range []*testgame.Title{g.Base, g.Update} {
				files := map[string][]byte{}
				for _, f := range game.Packages[i].Files {
					r, err := f.Open()
					if err != nil {
						t.Fatal(err)
					}
					if files[f.Path], err = io.ReadAll(r); err != nil {
						t.Fatal(err)
					}
				}
				sameFiles(t, title.Name, files, title)
			}
			game.Close()
			if left := testkit.List(work); len(left) != 0 {
				t.Fatalf("left: %v", left)
			}
		})
	}
}

// A game optimized, or rebuilt, from its game cards is the same NSP as from its NSP, and nothing is
// written to read an XCI but the new file.
func TestOptimizeAndRebuildFromCards(t *testing.T) {
	g := syntheticGame(t)
	folder := t.TempDir()
	for _, c := range []struct {
		name string
		make func(target string, files []string, told *steps) (int64, error)
	}{
		{"optimized", func(target string, files []string, told *steps) (int64, error) {
			res, err := Run(context.Background(), files, target, Options{Progress: told.tell})
			return res.InputSize, err
		}},
		{"rebuilt", func(target string, files []string, told *steps) (int64, error) {
			res, err := Rebuild(context.Background(), files[0], target, Options{Progress: told.tell})
			return res.InputSize, err
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			// the NSP a card gives, so what is read is the same but for where it is
			nsps, cards := []string{}, []string{}
			for i, path := range []string{g.Base.Path, g.Update.Path} {
				cards = append(cards, card(t, path, false))
				nsps = append(nsps, filepath.Join(t.TempDir(), []string{"base.nsp", "update.nsp"}[i]))
				if err := switchfs.ConvertXciToNsp(context.Background(), cards[i], nsps[i], nil); err != nil {
					t.Fatal(err)
				}
			}
			want, got := filepath.Join(folder, c.name+"-nsp.nsp"), filepath.Join(folder, c.name+"-xci.nsp")
			size, err := c.make(want, nsps, &steps{})
			if err != nil {
				t.Fatal(err)
			}
			told := steps{}
			cardSize, err := c.make(got, cards, &told)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(told, "Decompressing") {
				t.Fatalf("a copy was written to read the cards: %v", told)
			}
			if size == 0 || cardSize != size {
				t.Fatalf("the size told is %d, not %d", cardSize, size)
			}
			a, err := os.ReadFile(want)
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(got)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(a, b) {
				t.Fatal("the NSP made from the cards is another one")
			}
		})
	}
	if left := testkit.List(folder); len(left) != 4 {
		t.Fatalf("left: %v", left)
	}
}

// A game card that cannot be read is told by its name, and nothing is left.
func TestCardThatCannotBeRead(t *testing.T) {
	g := syntheticGame(t)
	whole, err := os.ReadFile(card(t, g.Base.Path, false))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		data []byte
		want string
	}{
		{"not a card", make([]byte, 0x400), "not an NSP or XCI file"},
		{"an NSP named XCI", readFile(t, g.Base.Path), "not an XCI"},
		{"cut short", whole[:len(whole)-0x8000], "ends past the end of the file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path, work := filepath.Join(t.TempDir(), "broken.xci"), t.TempDir()
			if err := os.WriteFile(path, c.data, 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenNupGame(context.Background(), []string{path}, work, nil); err == nil || !strings.Contains(err.Error(), "broken.xci") || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("told %v", err)
			}
			if left := testkit.List(work); len(left) != 0 {
				t.Fatalf("left: %v", left)
			}
			// it is not left open either
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
