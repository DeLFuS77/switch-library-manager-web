package modzip

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

const game = "0100000000010000"

// the cases of the mods of NXDock (tests/mods_test.cpp)
func TestTargetAsNXDock(t *testing.T) {
	cases := map[string]string{
		"atmosphere/contents/0100000000010000/romfs/a.bin": "romfs/a.bin",
		"contents/0100000000010000/exefs/main.npdm":        "exefs/main.npdm",
		"0100000000010000/romfs/x/y.txt":                   "romfs/x/y.txt",
		"60fps/exefs/patch.ips":                            "exefs/patch.ips",
		"romfs/data.arc":                                   "romfs/data.arc",
		"RomFS/data.arc":                                   "romfs/data.arc",
		"contents/0100000000020000/romfs/a.bin":            "", // another game
		"readme.txt":                                       "",
		"romfs/../../evil":                                 "",
		"romfs/":                                           "",
		// more of the same rules
		"ATMOSPHERE/CONTENTS/0100000000010000/CHEATS/0123456789ABCDEF.txt": "cheats/0123456789ABCDEF.txt",
		"atmosphere/contents/0100000000010000a/romfs/a.bin":                "romfs/a.bin", // a name, not a title ID
		"HD/romfs/tex/a.bin":                     "romfs/tex/a.bin",
		"HD/readme.txt":                          "",
		"a/b/romfs/x.bin":                        "", // one folder of the name only
		"0100000000010000/HD/romfs/x.bin":        "", // no name after the title ID
		"romfs":                                  "",
		"/romfs/x.bin":                           "",
		`romfs\x.bin`:                            "",
		"C:/romfs/x.bin":                         "",
		"romfs/./x.bin":                          "",
		"romfs//x.bin":                           "",
		"romfs/x\x00.bin":                        "",
		"romfſ/x.bin":                            "", // only ASCII letters change case
		"0100000000010000/romfs/x/y.txt/":        "",
		"atmosphere/contents/0100000000010000/r": "",
	}
	for entry, want := range cases {
		if got := Target(entry, game); got != want {
			t.Errorf("Target(%q) = %q, want %q", entry, got, want)
		}
	}
	if got := Target("contents/0100000000010000/romfs/a.bin", "0100000000010000"); got != "romfs/a.bin" {
		t.Errorf("lower case title ID: %q", got)
	}
}

// the names of the files of a ZIP, as zip::SafeName of NXDock (tests/vault_test.cpp)
func TestSafeName(t *testing.T) {
	for _, name := range []string{"data/slot1.bin", "data/"} {
		if !SafeName(name) {
			t.Errorf("%q should be safe", name)
		}
	}
	for _, name := range []string{"/etc/x", "a/../../b", "C:/x", `a\b`, "romfs/..\x00x", "a/./b", "a//b", ".", "bad\x01name", ""} {
		if SafeName(name) {
			t.Errorf("%q should not be safe", name)
		}
	}
}

type entry struct {
	name   string
	method uint16
}

// makeZip writes a ZIP with these files, each with a few bytes.
func makeZip(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, e := range entries {
		if e.method == zip.Store || e.method == zip.Deflate {
			w, err := writer.CreateHeader(&zip.FileHeader{Name: e.name, Method: e.method})
			if err != nil {
				t.Fatal(err)
			}
			w.Write([]byte("data of " + e.name))
			continue
		}
		// a method the writer does not have: the bytes are written as they are
		w, err := writer.CreateRaw(&zip.FileHeader{Name: e.name, Method: e.method, CompressedSize64: 4, UncompressedSize64: 4})
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte("abcd"))
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func check(t *testing.T, data []byte, titleId string) Result {
	t.Helper()
	return Read(bytes.NewReader(data), int64(len(data))).Check(titleId)
}

func TestCheckAMod(t *testing.T) {
	// the HD package of the test of NXDock: two files of the mod and a note
	data := makeZip(t, entry{"HD/romfs/tex/a.bin", zip.Deflate}, entry{"HD/romfs/tex/b.bin", zip.Deflate}, entry{"HD/readme.txt", zip.Deflate})
	result := check(t, data, game)
	if !result.Valid() || result.Files != 2 || len(result.Warnings()) != 0 {
		t.Fatalf("HD: %+v %v", result, result.Warnings())
	}
	// the Clash package: one file with the title ID of the game
	data = makeZip(t, entry{"atmosphere/contents/0100000000010000/romfs/tex/a.bin", zip.Store})
	if result := check(t, data, game); !result.Valid() || result.Files != 1 {
		t.Fatalf("Clash: %+v", result)
	}
	// the Other package: for another game only
	data = makeZip(t, entry{"contents/0100000000099000/romfs/z.bin", zip.Store})
	result = check(t, data, game)
	if result.Valid() || result.OtherGame != 1 || !reflect.DeepEqual(result.Warnings(), []string{WarnNoFiles, WarnOtherGame}) ||
		!reflect.DeepEqual(result.OtherTitles, []string{"0100000000099000"}) {
		t.Fatalf("Other: %+v %v", result, result.Warnings())
	}
	if result := check(t, data, "0100000000099000"); !result.Valid() {
		t.Fatalf("Other for its own game: %+v", result)
	}
}

func TestCheckWarnings(t *testing.T) {
	// part for another game, part compressed with a method NXDock cannot read: taken, with warnings
	data := makeZip(t, entry{"romfs/a.bin", zip.Deflate}, entry{"contents/0100000000099000/romfs/z.bin", zip.Deflate},
		entry{"romfs/b.bin", 12})
	result := check(t, data, game)
	if !result.Valid() || result.Files != 1 || result.OtherGame != 1 || result.Method != 1 ||
		!reflect.DeepEqual(result.Warnings(), []string{WarnOtherGame, WarnMethod}) {
		t.Fatalf("partial: %+v %v", result, result.Warnings())
	}
	// every file with a method NXDock cannot read: no mod
	data = makeZip(t, entry{"romfs/b.bin", 14})
	result = check(t, data, game)
	if result.Valid() || !reflect.DeepEqual(result.Warnings(), []string{WarnNoFiles, WarnMethod}) {
		t.Fatalf("method: %+v %v", result, result.Warnings())
	}
	// no file of a mod
	data = makeZip(t, entry{"readme.txt", zip.Deflate}, entry{"game.nsp", zip.Store})
	result = check(t, data, game)
	if result.Valid() || !reflect.DeepEqual(result.Warnings(), []string{WarnNoFiles}) {
		t.Fatalf("no mod: %+v %v", result, result.Warnings())
	}
	if Read(bytes.NewReader(data), int64(len(data))).LooksLikeMod() {
		t.Fatal("a ZIP without a mod looks like one")
	}
	// an empty ZIP
	data = makeZip(t)
	if result := check(t, data, game); result.Valid() {
		t.Fatalf("empty: %+v", result)
	}
	// names that could lead out are left out, the rest is read
	data = makeZip(t, entry{"../romfs/evil.bin", zip.Store}, entry{"romfs/good.bin", zip.Store})
	if result := check(t, data, game); !result.Valid() || result.Files != 1 {
		t.Fatalf("unsafe: %+v", result)
	}
}

func TestDamaged(t *testing.T) {
	data := makeZip(t, entry{"romfs/a.bin", zip.Deflate})
	cut := data[:len(data)-10]
	result := check(t, cut, game)
	if result.Valid() || !reflect.DeepEqual(result.Warnings(), []string{WarnDamaged}) {
		t.Fatalf("cut: %+v %v", result, result.Warnings())
	}
	if summary := Read(bytes.NewReader([]byte("not a zip")), 9); !summary.Damaged || summary.LooksLikeMod() {
		t.Fatalf("not a zip: %+v", summary)
	}
}

func TestTitleIdsAndReadFile(t *testing.T) {
	data := makeZip(t, entry{"0100000000020000/romfs/a.bin", zip.Store}, entry{"atmosphere/contents/0100000000010000/exefs/b", zip.Store},
		entry{"romfs/c.bin", zip.Store})
	path := filepath.Join(t.TempDir(), "mod.zip")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	summary := ReadFile(path)
	if !reflect.DeepEqual(summary.TitleIds(), []string{"0100000000010000", "0100000000020000"}) || !summary.LooksLikeMod() {
		t.Fatalf("%+v %v", summary, summary.TitleIds())
	}
	if result := summary.Check(game); result.Files != 2 || result.OtherGame != 1 {
		t.Fatalf("%+v", result)
	}
	if summary := ReadFile(filepath.Join(t.TempDir(), "missing.zip")); !summary.Damaged {
		t.Fatal("a missing file is read")
	}
}
