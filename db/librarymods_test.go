package db

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/internal/modzip"
	"github.com/dtrunk90/switch-library-manager-web/internal/testnup"
)

// writeModZip writes a ZIP with these files.
func writeModZip(t *testing.T, path string, names ...string) {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, name := range names {
		w, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte("data of " + name))
	}
	writer.Close()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buffer.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeNupGame(t *testing.T, path string, titleId uint64) {
	t.Helper()
	game := testnup.Build([]testnup.Package{{TitleId: titleId, Kind: testnup.Base}})
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, game, 0o644); err != nil {
		t.Fatal(err)
	}
}

// The ZIP files of mods next to the games (#220): each one goes to the game of the title ID in
// it, or of its folder; the others stay issues, and a mod whose game cannot be told is left out.
func TestScanFindsModsInTheLibrary(t *testing.T) {
	romDir := t.TempDir()
	writeNupGame(t, filepath.Join(romDir, "Game", "game.nup"), 0x0100000000010000)
	writeNupGame(t, filepath.Join(romDir, "Mixed", "a.nup"), 0x0100000000030000)
	writeNupGame(t, filepath.Join(romDir, "Mixed", "b.nup"), 0x0100000000040000)
	writeModZip(t, filepath.Join(romDir, "Game", "Mods", "HD.zip"), "HD/romfs/a.bin", "HD/readme.txt")
	writeModZip(t, filepath.Join(romDir, "Game", "60fps.zip"), "exefs/patch.ips", "contents/0100000000099000/romfs/z.bin",
		"contents/0100000000010000/romfs/y.bin")
	writeModZip(t, filepath.Join(romDir, "Game", "Other.zip"), "atmosphere/contents/0100000000099000/romfs/z.bin")
	writeModZip(t, filepath.Join(romDir, "Game", "notes.zip"), "readme.txt")
	writeModZip(t, filepath.Join(romDir, "Mixed", "Mixed.zip"), "romfs/a.bin")
	if err := os.WriteFile(filepath.Join(romDir, "Game", "Damaged.zip"), []byte("PK not a zip"), 0o644); err != nil {
		t.Fatal(err)
	}

	manager, err := NewLocalSwitchDBManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	dataFolder := t.TempDir()
	for scan := 0; scan < 3; scan++ {
		// the second scan takes the library of the cache, the third one reads it again
		localDB, err := manager.CreateLocalSwitchFilesDB(nil, dataFolder, []string{romDir}, nil, true, scan != 1)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]LibraryMod{}
		for _, mod := range localDB.Mods {
			got[filepath.Base(mod.Path)] = mod
		}
		if len(got) != 3 {
			t.Fatalf("scan %d: mods %#v", scan, localDB.Mods)
		}
		if mod := got["HD.zip"]; mod.TitleId != "0100000000010000" || mod.Files != 1 || len(mod.Warnings) != 0 || mod.Size == 0 {
			t.Errorf("scan %d: HD %#v", scan, mod)
		}
		// two title IDs: the one of the folder, with a warning for the other game
		if mod := got["60fps.zip"]; mod.TitleId != "0100000000010000" || mod.Files != 2 ||
			!reflect.DeepEqual(mod.Warnings, []string{modzip.WarnOtherGame}) {
			t.Errorf("scan %d: 60fps %#v", scan, mod)
		}
		// the title ID in the ZIP wins over the folder
		if mod := got["Other.zip"]; mod.TitleId != "0100000000099000" {
			t.Errorf("scan %d: Other %#v", scan, mod)
		}
		issues := map[string]int{}
		for file, reason := range localDB.Skipped {
			if isZip(file.FileName) {
				issues[file.FileName] = reason.ReasonCode
			}
		}
		want := map[string]int{"notes.zip": REASON_UNSUPPORTED_TYPE, "Damaged.zip": REASON_UNSUPPORTED_TYPE}
		if !reflect.DeepEqual(issues, want) {
			t.Errorf("scan %d: ZIP files reported %v", scan, issues)
		}
	}
}

func TestFolderGame(t *testing.T) {
	root := filepath.Join("lib")
	titles := map[string]*SwitchGameFiles{
		"0100000000010": {BaseExist: true, File: SwitchFileInfo{ExtendedInfo: ExtendedFileInfo{BaseFolder: filepath.Join(root, "Game")}},
			Updates: map[int]SwitchFileInfo{65536: {ExtendedInfo: ExtendedFileInfo{BaseFolder: filepath.Join(root, "Game", "Updates")}}}},
		"0100000000020": {BaseExist: true, File: SwitchFileInfo{ExtendedInfo: ExtendedFileInfo{BaseFolder: root}}},
		"0100000000030": {BaseExist: true, File: SwitchFileInfo{ExtendedInfo: ExtendedFileInfo{BaseFolder: root}}},
		// a game folder with its files in subfolders, as Organize leaves it with a Base subfolder
		"0100000000040": {BaseExist: true, File: SwitchFileInfo{ExtendedInfo: ExtendedFileInfo{BaseFolder: filepath.Join(root, "Other", "Base")}}},
	}
	folders := gamesByFolder(titles)
	cases := map[string]string{
		filepath.Join(root, "Game"):            "0100000000010000",
		filepath.Join(root, "Game", "Mods"):    "0100000000010000",
		filepath.Join(root, "Game", "Updates"): "0100000000010000",
		root:                                   "", // two games
		filepath.Join(root, "Mods"):            "", // the folder above has two games
		filepath.Join(root, "Game", "A", "B"):  "", // two folders down
		filepath.Join(root, "Other"):           "0100000000040000",
		filepath.Join(root, "Other", "Mods"):   "0100000000040000",
	}
	for folder, want := range cases {
		if got := folderGame(folders, folder); got != want {
			t.Errorf("%s: %q, want %q", folder, got, want)
		}
	}
}

// A ZIP that did not change is not read again: by its path, size and time.
func TestModSummaryIsCached(t *testing.T) {
	manager, err := NewLocalSwitchDBManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	path := filepath.Join(t.TempDir(), "HD.zip")
	writeModZip(t, path, "romfs/a.bin")
	info, _ := os.Stat(path)
	entries := map[string]interface{}{}
	if !manager.modSummary(path, info, entries).LooksLikeMod() || len(entries) != 1 {
		t.Fatal("the mod is not read")
	}
	if err := manager.db.AddEntries(DB_TABLE_FILE_SCAN_METADATA, entries); err != nil {
		t.Fatal(err)
	}
	// the same size and time, other bytes: the cache answers
	data, _ := os.ReadFile(path)
	os.WriteFile(path, bytes.Repeat([]byte{'x'}, len(data)), 0o644)
	os.Chtimes(path, info.ModTime(), info.ModTime())
	again, _ := os.Stat(path)
	entries = map[string]interface{}{}
	if !manager.modSummary(path, again, entries).LooksLikeMod() || len(entries) != 0 {
		t.Fatal("the cache is not used")
	}
	// written again: read again
	os.Chtimes(path, info.ModTime().Add(1e9), info.ModTime().Add(1e9))
	again, _ = os.Stat(path)
	if summary := manager.modSummary(path, again, entries); !summary.Damaged || len(entries) != 1 {
		t.Fatalf("a changed ZIP is not read again: %+v", summary)
	}
}
