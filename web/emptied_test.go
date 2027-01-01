package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// emptiedWeb is an app with two games in its library and one in its inbox, scanned.
func emptiedWeb(t *testing.T) (web *Web, library string, inbox string) {
	t.Helper()
	web = newTestWeb(t)
	manager, err := db.NewLocalSwitchDBManager(web.dataFolder)
	if err != nil {
		t.Fatal(err)
	}
	manager.MayBeEmpty = web.mayBeEmpty
	web.localDbManager = manager
	t.Cleanup(func() {
		waitForScan(web)
		manager.Close()
	})
	library, inbox = t.TempDir(), t.TempDir()
	for path, size := range map[string]int{
		filepath.Join(library, "One [0100000000010000][v0].nsp"): 10,
		filepath.Join(library, "Two [0100000000020000][v0].nsp"): 20,
		filepath.Join(inbox, "Three [0100000000030000][v0].nsp"): 30,
	} {
		if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.Folder, s.ScanFolders, s.InboxFolder = library, nil, inbox
		s.Quarantine.Keep = QUARANTINE_OFF
	})
	web.handleEmptied()
	web.state.set(&db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{}}, nil)
	web.Rescan(tasklog.TRIGGER_MANUAL)
	waitForScan(web)
	if games := libraryGames(web); games != 3 {
		t.Fatalf("%d games at the start", games)
	}
	return web, library, inbox
}

func libraryGames(web *Web) int {
	_, localDB := web.state.get()
	if localDB == nil {
		return -1
	}
	return len(localDB.TitlesMap)
}

// A library whose folder is found empty keeps its games and says so, with a button to say that it
// is empty; the inbox empties every day.
func TestEmptiedLibrary(t *testing.T) {
	web, library, inbox := emptiedWeb(t)
	names := func(folder string) []string {
		paths, _ := filepath.Glob(filepath.Join(folder, "*"))
		return paths
	}
	rescan := func(want int, told int) {
		t.Helper()
		web.Rescan(tasklog.TRIGGER_WATCHER)
		waitForScan(web)
		if games, folders := libraryGames(web), web.emptiedFolders(); games != want || len(folders) != told {
			t.Fatalf("%d games and %+v told, want %d and %d", games, folders, want, told)
		}
	}
	for _, path := range names(inbox) {
		os.Remove(path)
	}
	rescan(2, 0)
	for _, path := range names(library) {
		os.Remove(path)
	}
	rescan(2, 1)
	if folder := web.emptiedFolders()[0]; folder.Folder != filepath.Clean(library) || folder.Files != 2 {
		t.Fatalf("%+v", folder)
	}

	// any other folder is not taken for an answer
	if code := postForm(web, "/library/empty-folder", url.Values{"folder": {inbox}}).Code; code != http.StatusBadRequest {
		t.Fatalf("a folder with nothing wrong: %d", code)
	}
	if code := postForm(web, "/library/empty-folder", url.Values{"folder": {web.emptiedFolders()[0].Folder}}).Code; code != http.StatusAccepted {
		t.Fatalf("the folder is empty: %d", code)
	}
	waitForScan(web)
	if games, folders := libraryGames(web), web.emptiedFolders(); games != 0 || len(folders) != 0 {
		t.Fatalf("an empty library: %d games, %+v", games, folders)
	}

	// the answer was for that time: with games again, the folder is told when it empties, and a
	// folder that is not there at all keeps its games too
	game := filepath.Join(library, "Four [0100000000040000][v0].nsp")
	if err := os.WriteFile(game, make([]byte, 400), 0o644); err != nil {
		t.Fatal(err)
	}
	rescan(1, 0)
	os.Remove(game)
	rescan(1, 1)
	os.Remove(library)
	rescan(1, 1)
}

// The games deleted in the app are gone for good, the last ones too.
func TestLibraryEmptiedByTheApp(t *testing.T) {
	web, library, _ := emptiedWeb(t)
	paths, _ := filepath.Glob(filepath.Join(library, "*"))
	for _, path := range paths {
		if err := web.discard(path, "deleted from the page of the game"); err != nil {
			t.Fatal(err)
		}
	}
	web.Rescan(tasklog.TRIGGER_ORGANIZE)
	waitForScan(web)
	if games, folders := libraryGames(web), web.emptiedFolders(); games != 1 || len(folders) != 0 {
		t.Fatalf("%d games, %+v", games, folders)
	}
}

// The notice is for the administrators, as it tells the path of the folder.
func TestEmptiedNotice(t *testing.T) {
	set, err := parseTemplates(os.DirFS(".."), "resources/layout.html", "resources/partials/*.html", "resources/pages/disclaimer.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, admin := range []bool{true, false} {
		var out strings.Builder
		data := GlobalPageData{Auth: AuthInfo{IsAdmin: admin}, IsKeysFileAvailable: true, Page: "disclaimer", EmptiedFolders: []db.EmptiedFolder{{Folder: "/mnt/games", Files: 1234}}}
		if err := set["en"].ExecuteTemplate(&out, "layout", data); err != nil {
			t.Fatal(err)
		}
		page := out.String()
		for _, want := range []string{"Is the disk of games connected?", "It had 1,234 files in the last scan", `data-empty-folder="/mnt/games"`} {
			if strings.Contains(page, want) != admin {
				t.Errorf("admin %v: %s", admin, want)
			}
		}
	}
}
