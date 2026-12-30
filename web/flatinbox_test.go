package web

import (
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// driveWeb is a drive with the library in one of its folders and the inbox at its top, where a new
// game waits among what a drive has: files of the system, and folders with games that are nobody's
// here, or empty (#266).
func driveWeb(t *testing.T) (web *Web, drive string, library string) {
	web = newTestWeb(t)
	web.handleInbox()
	manager, err := db.NewLocalSwitchDBManager(web.dataFolder)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	web.localDbManager = manager
	drive = t.TempDir()
	library = filepath.Join(drive, "Games")
	for _, name := range []string{
		"Second Game [0100000000020000][v0].nsp", "Second Game [0100000000020000][v0].nfo", "pagefile.sys", "notes.txt", "backup.zip",
		"Games/first/First Game [0100000000010000][v0].nsp", "Games/first/readme.txt",
		"Other/Third Game [0100000000030000][v0].nsp", "Other/setup.exe",
	} {
		path := filepath.Join(drive, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, make([]byte, 100+len(name)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(drive, "Empty", "Deep"), 0o755)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.Folder, s.ScanFolders, s.InboxFolder = library, nil, drive
		s.OrganizeOptions.CreateFolderPerGame, s.OrganizeOptions.RenameFiles, s.OrganizeOptions.DeleteEmptyFolders = true, true, true
		s.OrganizeOptions.FolderNameTemplate, s.OrganizeOptions.FileNameTemplate = "{TITLE_NAME}", "{TITLE_NAME} [{TITLE_ID}][v{VERSION}]"
	})
	scanDrive(t, web)
	return web, drive, library
}

func scanDrive(t *testing.T, web *Web) *db.LocalSwitchFilesDB {
	t.Helper()
	switchDB := &db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{
		"0100000000010": {Attributes: db.TitleAttributes{Id: "0100000000010000", Name: "First Game"}},
		"0100000000020": {Attributes: db.TitleAttributes{Id: "0100000000020000", Name: "Second Game"}},
		"0100000000030": {Attributes: db.TitleAttributes{Id: "0100000000030000", Name: "Third Game"}},
	}}
	localDB, err := web.buildLocalDB(switchDB, true)
	if err != nil {
		t.Fatal(err)
	}
	web.state.set(switchDB, localDB)
	web.invalidateDerived()
	return localDB
}

// onDrive are the files and folders of the drive that are not in the library, but the new game and
// its notes: nothing here may ever change them.
func onDrive(t *testing.T, drive string, library string) []string {
	t.Helper()
	found := []string{}
	filepath.WalkDir(drive, func(path string, entry fs.DirEntry, err error) error {
		if path == library {
			return filepath.SkipDir
		}
		if path != drive && !strings.HasPrefix(entry.Name(), "Second Game") {
			found = append(found, path)
		}
		return err
	})
	return found
}

func TestInboxAtTheTopOfTheDrive(t *testing.T) {
	web, drive, library := driveWeb(t)
	_, localDB := web.state.get()
	if len(localDB.TitlesMap) != 2 || localDB.TitlesMap["0100000000030"] != nil || localDB.NumFiles != 3 {
		t.Fatalf("the library and the loose game, and nothing of the other folders: %d files, %v", localDB.NumFiles, localDB.TitlesMap)
	}
	for file := range localDB.Skipped {
		// (with keys loaded by other tests, the games made of zeros are told as read by their names)
		if !process.InsideFolder(file.BaseFolder, library) && file.FileName != "Second Game [0100000000020000][v0].nsp" {
			t.Errorf("%s%s is no issue of the library", file.BaseFolder, file.FileName)
		}
	}
	for _, folder := range localDB.EmptyFolders {
		t.Errorf("%s is no empty folder of the library", folder)
	}
	appSettings := settings.ReadSettings(web.dataFolder)
	if folders := scanFolders(appSettings); len(folders) != 1 || folders[0] != library {
		t.Fatalf("what is walked: %v", folders)
	}
	if folders := foldersWithInbox(appSettings); len(folders) != 2 {
		t.Fatalf("where a game can be: %v", folders)
	}
	before := onDrive(t, drive, library)

	// nothing but the library is organized, as without an inbox
	for _, action := range []string{ORGANIZE_ACTION_ORGANIZE, ORGANIZE_ACTION_NEW, ORGANIZE_ACTION_CLEANUP} {
		operations, err := web.organizeFiles(action, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range operations {
			for _, path := range []string{op.From, op.To} {
				if path != "" && !process.InsideFolder(path, library) {
					t.Errorf("%s touches the drive: %+v", action, op)
				}
			}
		}
	}
	operations, err := web.organizeFiles(ORGANIZE_ACTION_ORGANIZE, nil, false)
	if err != nil || !exists(filepath.Join(library, "First Game", "First Game [0100000000010000][v0].nsp")) || !exists(filepath.Join(library, "First Game", "readme.txt")) {
		t.Fatalf("the library is organized: %v %+v", err, operations)
	}
	if exists(filepath.Join(library, "first")) {
		t.Fatal("the folder it left empty goes")
	}
	scanDrive(t, web)

	// the new game goes to its folder of the library, and to the one chosen in it
	target := filepath.Join(library, "New")
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.InboxTarget = target })
	page := web.inboxPage("en")
	if !page.Flat || len(page.Files) != 1 || page.Ready != 1 || page.Files[0].Folder != "" || page.Files[0].NewFolder != filepath.Join("New", "Second Game") {
		t.Fatalf("the inbox: %+v", page)
	}
	path := filepath.Join(drive, "Second Game [0100000000020000][v0].nsp")
	if response := postForm(web, "/organize/inbox/move", url.Values{"path": {path, filepath.Join(library, "First Game", "First Game [0100000000010000][v0].nsp")}}); response.Code != http.StatusOK {
		t.Fatalf("the move: %d %s", response.Code, response.Body.String())
	}
	if exists(path) || !exists(filepath.Join(target, "Second Game", filepath.Base(path))) || !exists(filepath.Join(target, "Second Game", "Second Game [0100000000020000][v0].nfo")) {
		t.Fatal("the game goes to the library with its notes")
	}
	if exists(filepath.Join(target, "Second Game", "notes.txt")) {
		t.Fatal("what else is at the top of the drive is not of the game")
	}
	if after := onDrive(t, drive, library); !slices.Equal(before, after) {
		t.Fatalf("the rest of the drive changed: %v, before %v", after, before)
	}
}

// The game alone in the drive is not in a folder of its own, and deleting it takes nothing more.
func TestGameAtTheTopOfTheDrive(t *testing.T) {
	web, drive, library := driveWeb(t)
	before := onDrive(t, drive, library)
	if rename, err := web.renameTitle("0100000000020000", true, true); err != nil || rename.Folder != "" || rename.Changes() {
		t.Fatalf("a rename does not touch the drive: %+v %v", rename, err)
	}
	if web.titleNamesDiffer("0100000000020000") {
		t.Fatal("a game of the inbox gets its name as it leaves it")
	}
	if !web.titleNamesDiffer("0100000000010000") {
		t.Fatal("the folder of the game of the library has another name")
	}
	process.DeleteEmptied([]string{filepath.Join(drive, "Other", "x.nsp"), filepath.Join(drive, "Empty", "Deep", "x.nsp")}, scanFolders(settings.ReadSettings(web.dataFolder)))
	if after := onDrive(t, drive, library); !slices.Equal(before, after) {
		t.Fatalf("the rest of the drive changed: %v, before %v", after, before)
	}
}

// What the system writes at the top of the drive, or anybody in its other folders, is no reason to
// scan; a new game is.
func TestWatchTheTopOfTheDrive(t *testing.T) {
	web, drive, _ := driveWeb(t)
	w := &folderWatcher{web: web, tree: newDirTree(), watched: map[string]struct{}{}}
	first := w.fingerprint()
	if !slices.Contains(w.dirs, drive) || slices.Contains(w.dirs, filepath.Join(drive, "Other")) {
		t.Fatalf("the folders watched: %v", w.dirs)
	}
	write := func(name string) {
		path := filepath.Join(drive, name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(time.Now().String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"pagefile.sys", "new.log", filepath.Join("Other", "Fourth.nsp"), filepath.Join("Downloads", "x.nsp")} {
		write(name)
		if w.fingerprint() != first {
			t.Fatalf("%s is no reason to scan", name)
		}
	}
	for path, foreign := range map[string]bool{"pagefile.sys": true, "Downloads": true, "Games": true, "Fifth.nsp": false, filepath.Join("Games", "Sixth.nsp"): false, filepath.Join("Games", "New"): false} {
		if w.foreign(filepath.Join(drive, path)) != foreign {
			t.Errorf("%s: foreign should be %v", path, foreign)
		}
	}
	write("Fifth.nsp")
	if w.fingerprint() == first {
		t.Fatal("a new game is a reason to scan")
	}
	os.Remove(filepath.Join(drive, "Fifth.nsp"))
	if w.fingerprint() != first {
		t.Fatal("without it all is as before")
	}
	// without a flat inbox nothing is added to what the last version kept
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.InboxFolder = "" })
	if appSettings := settings.ReadSettings(web.dataFolder); w.fingerprint() != folderFingerprint(scanFolders(appSettings)) || w.foreign(filepath.Join(drive, "new.log")) {
		t.Fatal("no inbox")
	}
}

// The folders chosen are watched as they are saved, and not after the next check of all of them.
func TestNewFoldersAreWatchedAtOnce(t *testing.T) {
	web, drive, library := driveWeb(t)
	web.foldersChosen = make(chan struct{}, 1)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.InboxFolder, s.WatchFolders = "", true })
	notify, err := newFolderNotifier()
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { notify.Close() })
	w := &folderWatcher{web: web, tree: newDirTree(), notify: notify, watched: map[string]struct{}{}, stop: make(chan struct{})}
	w.fingerprint()
	w.updateWatches()
	if !watches(notify, library) || !watches(notify, filepath.Join(library, "first")) || watches(notify, drive) {
		t.Fatalf("the library alone: %v", notify.WatchList())
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.run()
	}()
	t.Cleanup(func() {
		close(w.stop)
		<-ended
	})
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.InboxFolder = drive })
	web.watchFoldersAgain()
	for deadline := time.Now().Add(10 * time.Second); !watches(notify, drive); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the inbox is not watched: %v", notify.WatchList())
		}
	}
	if watches(notify, filepath.Join(drive, "Other")) {
		t.Fatal("the other folders of the drive are not watched")
	}
	if !watches(notify, filepath.Join(library, "first")) {
		t.Fatal("the library is still watched")
	}
}

func TestChooseTheTopOfTheDrive(t *testing.T) {
	web, drive, library := driveWeb(t)
	if !web.holdScan() {
		t.Fatal("the scan is free")
	}
	defer web.releaseScan("")
	save := func(values url.Values) int { return postForm(web, "/organize/inbox/folder", values).Code }
	saved := func() (string, bool) {
		s := settings.ReadSettings(web.dataFolder)
		return s.InboxFolder, s.InboxFlat
	}
	// the library is inside: flat, chosen or not
	if code := save(url.Values{"folder": {drive}, "target": {"New"}}); code != http.StatusOK {
		t.Fatalf("a folder around the library can be the inbox: %d", code)
	}
	if _, stored := saved(); !stored || !inboxOf(settings.ReadSettings(web.dataFolder)).Flat || inboxTarget(settings.ReadSettings(web.dataFolder)) != filepath.Join(library, "New") {
		t.Fatal("flat by where the library is, with its games going to a folder of it")
	}
	// and it stays so with the library moved to another drive: the rest of this one is never its
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.Folder = t.TempDir() })
	if !inboxOf(settings.ReadSettings(web.dataFolder)).Flat {
		t.Fatal("the whole drive counts once the library left it")
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.Folder = library })
	// another folder is flat only when it is chosen
	other := t.TempDir()
	for _, flat := range []bool{true, false} {
		if code := save(url.Values{"folder": {other}, "flat": {map[bool]string{true: "true", false: "false"}[flat]}}); code != http.StatusOK {
			t.Fatal(code)
		}
		if folder, chosen := saved(); folder != other || chosen != flat || inboxOf(settings.ReadSettings(web.dataFolder)).Flat != flat {
			t.Fatalf("flat %v: %v %v", flat, folder, chosen)
		}
	}
	// in the library every folder is the library's
	inside := filepath.Join(library, "Inbox")
	os.MkdirAll(inside, 0o755)
	if code := save(url.Values{"folder": {inside}, "flat": {"true"}}); code != http.StatusBadRequest {
		t.Fatalf("flat inside the library: %d", code)
	}
	if code := save(url.Values{"folder": {inside}}); code != http.StatusOK {
		t.Fatalf("inside the library: %d", code)
	}
	if code := save(url.Values{"folder": {library}}); code != http.StatusBadRequest {
		t.Fatalf("the library itself: %d", code)
	}
}
