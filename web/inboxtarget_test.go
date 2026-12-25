package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The new games go to the folder chosen in the library, and the update of a game that has its own
// folder still goes there.
func TestInboxTarget(t *testing.T) {
	web, library, _ := inboxWeb(t)
	target := filepath.Join(library, "New", "2026")
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.InboxTarget = target })
	page := web.inboxPage("en")
	if update, game := page.Files[0], page.Files[1]; update.NewFolder != "My own name" || game.NewFolder != filepath.Join("New", "2026", "Second Game") {
		t.Fatalf("where they go: %q %q", update.NewFolder, game.NewFolder)
	}
	if page.Target != target || page.ShortLibrary != shortPath(target) {
		t.Fatalf("the page tells it: %+v", page)
	}
	// without a folder per game they go to it as they are
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.CreateFolderPerGame = false })
	if game := web.inboxPage("en").Files[1]; game.NewFolder != filepath.Join("New", "2026") {
		t.Fatalf("without a folder per game: %q", game.NewFolder)
	}
	// a folder that is no longer in the library counts for nothing
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.OrganizeOptions.CreateFolderPerGame, s.InboxTarget = true, filepath.Join(t.TempDir(), "gone")
	})
	if game := web.inboxPage("en").Files[1]; game.NewFolder != "Second Game" {
		t.Fatalf("a folder out of the library: %q", game.NewFolder)
	}
}

// Organizing the whole library leaves the games of that folder in it, and the others where they were.
func TestOrganizeKeepsTheInboxTarget(t *testing.T) {
	for _, perGame := range []bool{true, false} {
		web, library, _ := inboxWeb(t)
		target := filepath.Join(library, "New", "2026")
		settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
			s.InboxTarget, s.OrganizeOptions.CreateFolderPerGame, s.OrganizeOptions.UpdatesFolder = target, perGame, "Updates"
		})
		_, localDB := web.state.get()
		file := func(folder string, name string) db.ExtendedFileInfo {
			os.MkdirAll(folder, 0o755)
			if err := os.WriteFile(filepath.Join(folder, name), []byte(name), 0o644); err != nil {
				t.Fatal(err)
			}
			return db.ExtendedFileInfo{FileName: name, BaseFolder: folder}
		}
		place := func(key string, folder string, update string) {
			game := localDB.TitlesMap[key]
			game.File.ExtendedInfo = file(folder, "a.nsp")
			for version, info := range game.Updates {
				info.ExtendedInfo = file(update, "u.nsp")
				game.Updates[version] = info
			}
		}
		// a game loose in the folder with its update, and another loose in the library
		place("0100000000010", target, target)
		place("0100000000020", library, library)
		operations, err := web.organizeFiles(ORGANIZE_ACTION_ORGANIZE, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		moved := 0
		for _, op := range operations {
			if op.Kind != process.OP_MOVE {
				continue
			}
			moved++
			if process.InsideFolder(op.From, target) != process.InsideFolder(op.To, target) {
				t.Errorf("per game %v: %s leaves its folder for %s", perGame, op.From, op.To)
			}
		}
		if moved != 3 {
			t.Errorf("per game %v: the three files are organized: %d %+v", perGame, moved, operations)
		}
		update := filepath.Join(target, "Updates")
		if perGame {
			update = filepath.Join(target, "First Game", "Updates")
		}
		if !exists(filepath.Join(update, "First Game [0100000000010800][v65536].nsp")) {
			t.Errorf("per game %v: the update goes with its game: %+v", perGame, operations)
		}
	}
}

func TestInboxTargetIsSaved(t *testing.T) {
	web, library, inbox := inboxWeb(t)
	save := func(target string) int {
		return postForm(web, "/organize/inbox/folder", url.Values{"folder": {inbox}, "target": {target}}).Code
	}
	saved := func() string { return settings.ReadSettings(web.dataFolder).InboxTarget }
	for _, target := range []string{filepath.Join(library, "New"), "New"} {
		if code := save(target); code != http.StatusOK || saved() != filepath.Join(library, "New") {
			t.Fatalf("%q: %d %q", target, code, saved())
		}
	}
	for _, target := range []string{t.TempDir(), filepath.Join(library, ".."), inbox, filepath.Join(library, QUARANTINE_FOLDER), filepath.Join(library, QUARANTINE_FOLDER, "New")} {
		if code := save(target); code != http.StatusBadRequest || saved() != filepath.Join(library, "New") {
			t.Fatalf("%q is no folder of the library: %d %q", target, code, saved())
		}
	}
	// the library itself is the usual place, as an empty one
	if code := save(library); code != http.StatusOK || saved() != "" {
		t.Fatalf("the library folder: %d %q", code, saved())
	}
}

// An update of another folder of the library stays on its disk, in the folder of the game at the top
// of it: the folder for the games of the inbox is not made again there.
func TestInboxTargetIsOfItsOwnDisk(t *testing.T) {
	web, library, _ := inboxWeb(t)
	other, target := t.TempDir(), filepath.Join(library, "New")
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.ScanFolders, s.InboxTarget = []string{other}, target })
	_, localDB := web.state.get()
	game := localDB.TitlesMap["0100000000010"]
	write := func(folder string) db.ExtendedFileInfo {
		os.MkdirAll(folder, 0o755)
		os.WriteFile(filepath.Join(folder, "x.nsp"), nil, 0o644)
		return db.ExtendedFileInfo{FileName: "x.nsp", BaseFolder: folder}
	}
	game.File.ExtendedInfo = write(target)
	update := game.Updates[65536]
	update.ExtendedInfo = write(other)
	game.Updates[65536] = update
	operations, err := web.organizeFiles(ORGANIZE_ACTION_ORGANIZE, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		if op.Kind == process.OP_MOVE && op.From == filepath.Join(other, "x.nsp") && filepath.Dir(op.To) == filepath.Join(other, "First Game") {
			return
		}
	}
	t.Fatalf("the update stays on its disk: %+v", operations)
}
