package web

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

func TestArchiveOf(t *testing.T) {
	for name, want := range map[string]struct {
		whole, kind string
		first       bool
	}{
		"Game.ZIP":        {"game.zip", "ZIP", true},
		"Game.rar":        {"game.rar", "RAR", true},
		"Game.7z":         {"game.7z", "7z", true},
		"Game.part1.rar":  {"game.rar", "RAR", true},
		"Game.part01.rar": {"game.rar", "RAR", true},
		"Game.part12.rar": {"game.rar", "RAR", false},
		"Game.r00":        {"game.rar", "RAR", false},
		"Game.z01":        {"game.zip", "ZIP", false},
		"Game.7z.001":     {"game.7z", "7z", true},
		"Game.zip.002":    {"game.zip", "ZIP", false},
		"Game.nsp":        {},
		"Game.001":        {},
		"zip":             {},
	} {
		if whole, kind, first := archiveOf(name); whole != want.whole || kind != want.kind || first != want.first {
			t.Errorf("%s: %q %q %v", name, whole, kind, first)
		}
	}
}

// writeZip makes a ZIP with files of these names.
func writeZip(t *testing.T, path string, names ...string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	archive := zip.NewWriter(out)
	for _, name := range names {
		if _, err := archive.Create(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
}

// The archives of the inbox are told, each once, with what to do; the ones without a game are not.
func TestInboxTellsTheArchives(t *testing.T) {
	web, _, inbox := inboxWeb(t)
	writeZip(t, filepath.Join(inbox, "Third.zip"), "Third/", "Third/Third.nsp")
	writeZip(t, filepath.Join(inbox, "Nested.zip"), "Nested/game.part1.rar")
	writeZip(t, filepath.Join(inbox, "Mod.zip"), "romfs/data.bin", "readme.txt")
	for name, size := range map[string]int{"Coming.zip": 5, "Fourth.part1.rar": 30, "Fourth.part2.rar": 20, "Download/Fifth.7z": 7, "notes.txt": 3} {
		if err := os.WriteFile(filepath.Join(inbox, name), make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	look := func() map[string]InboxFile {
		page := web.inboxPage("en")
		found := map[string]InboxFile{}
		for i, file := range page.Files {
			if file.Archive != "" {
				if i < page.Ready || file.Ready || file.Delete != "" || len(file.Notes) != 1 {
					t.Errorf("%+v", file)
				}
				found[file.Name] = file
			}
		}
		if page.Ready != 2 {
			t.Errorf("%d files to move", page.Ready)
		}
		return found
	}

	// the whole inbox: what the scan saw
	switchDB, localDB := web.state.get()
	filepath.Walk(inbox, func(path string, info os.FileInfo, err error) error {
		if ext := filepath.Ext(path); !info.IsDir() && ext != ".nsp" && ext != ".nfo" {
			localDB.Skipped[db.ExtendedFileInfo{FileName: info.Name(), BaseFolder: filepath.Dir(path), Size: info.Size()}] = db.SkippedFile{ReasonCode: db.REASON_UNSUPPORTED_TYPE}
		}
		return nil
	})
	web.state.set(switchDB, localDB)
	found := look()
	if len(found) != 5 || found["Third.zip"].Archive != "ZIP" || found["Nested.zip"].Archive != "ZIP" || found["Coming.zip"].Size != 5 ||
		found["Fourth.part1.rar"].Size != 50 || found["Fourth.part1.rar"].Game != "Fourth.part1" || found["Fifth.7z"].Folder != "Download" {
		t.Fatalf("%+v", found)
	}

	// only the files right in it: the scan lists none of the others there
	for file := range localDB.Skipped {
		if localDB.Skipped[file].ReasonCode == db.REASON_UNSUPPORTED_TYPE {
			delete(localDB.Skipped, file)
		}
	}
	web.state.set(switchDB, localDB)
	if found := look(); len(found) != 0 {
		t.Fatalf("not in the last scan: %+v", found)
	}
	// as at the top of a drive: an archive that does not speak of a game is not told
	os.WriteFile(filepath.Join(inbox, "Sixth [0100000000060000][v0].7z"), []byte("7z"), 0o644)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.InboxFlat = true })
	flat := map[string]bool{}
	for _, file := range web.inboxPage("en").Files {
		if file.Archive != "" {
			flat[file.Name] = true
		}
	}
	if len(flat) != 3 || !flat["Third.zip"] || !flat["Nested.zip"] || !flat["Sixth [0100000000060000][v0].7z"] {
		t.Fatalf("right in the inbox: %v", flat)
	}
}
