package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// inboxWeb is a library with a game, and an inbox with an update of it, a new game in a folder of
// its own with its notes, and a copy of the game the library has.
func inboxWeb(t *testing.T) (web *Web, library string, inbox string) {
	web = newTestWeb(t)
	web.handleInbox()
	library, inbox = t.TempDir(), t.TempDir()
	file := func(folder string, name string) db.ExtendedFileInfo {
		os.MkdirAll(folder, 0o755)
		if err := os.WriteFile(filepath.Join(folder, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		return db.ExtendedFileInfo{FileName: name, BaseFolder: folder, Size: int64(len(name))}
	}
	info := func(file db.ExtendedFileInfo, id string, version int) db.SwitchFileInfo {
		return db.SwitchFileInfo{ExtendedInfo: file, Metadata: &switchfs.ContentMetaAttributes{TitleId: id, Version: version}}
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.Folder, s.ScanFolders, s.InboxFolder = library, nil, inbox
		s.OrganizeOptions.CreateFolderPerGame, s.OrganizeOptions.RenameFiles, s.OrganizeOptions.DeleteEmptyFolders = true, true, true
		s.OrganizeOptions.FolderNameTemplate, s.OrganizeOptions.FileNameTemplate = "{TITLE_NAME}", "{TITLE_NAME} [{TITLE_ID}][v{VERSION}]"
	})
	old := file(filepath.Join(library, "My own name"), "one.nsp")
	file(filepath.Join(inbox, "Download"), "two.nfo")
	extra := file(inbox, "one (1).nsp")
	web.state.set(&db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{
		"0100000000010": {Attributes: db.TitleAttributes{Id: "0100000000010000", Name: "First Game"}},
		"0100000000020": {Attributes: db.TitleAttributes{Id: "0100000000020000", Name: "Second Game"}},
	}}, &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{
		"0100000000010": {BaseExist: true, File: info(old, "0100000000010000", 0), Dlc: map[string]db.SwitchFileInfo{},
			Updates: map[int]db.SwitchFileInfo{65536: info(file(inbox, "u1.nsp"), "0100000000010800", 65536)}, LatestUpdate: 65536},
		"0100000000020": {BaseExist: true, File: info(file(filepath.Join(inbox, "Download"), "two.nsp"), "0100000000020000", 0),
			Dlc: map[string]db.SwitchFileInfo{}, Updates: map[int]db.SwitchFileInfo{}},
	}, Skipped: map[db.ExtendedFileInfo]db.SkippedFile{
		extra: {ReasonCode: db.REASON_DUPLICATE, ReasonText: "duplicate file (" + filepath.Join(old.BaseFolder, old.FileName) + ")"},
	}})
	return web, library, inbox
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Nothing but the inbox itself takes its files out.
func TestOrganizeLeavesTheInboxAlone(t *testing.T) {
	web, _, inbox := inboxWeb(t)
	for _, action := range []string{ORGANIZE_ACTION_ORGANIZE, ORGANIZE_ACTION_NEW} {
		for _, paths := range [][]string{nil, {filepath.Join(inbox, "u1.nsp")}} {
			operations, err := web.organizeFiles(action, paths, true)
			if err != nil {
				t.Fatal(err)
			}
			for _, op := range operations {
				if process.InsideFolder(op.From, inbox) {
					t.Fatalf("%s touches the inbox: %+v", action, op)
				}
			}
		}
	}
}

func TestInboxPageTellsWhereEachFileGoes(t *testing.T) {
	web, library, inbox := inboxWeb(t)
	page := web.inboxPage("en")
	if len(page.Files) != 3 || page.Ready != 2 || page.Unchecked != 2 || page.Problem != "" {
		t.Fatalf("the files of the inbox: %+v", page)
	}
	update, game, copied := page.Files[0], page.Files[1], page.Files[2]
	// the update goes to the folder its game has, with the name the user gave it
	if update.NewFolder != "My own name" || update.NewName != "First Game [0100000000010800][v65536].nsp" || !update.Ready {
		t.Fatalf("the update: %+v", update)
	}
	if game.NewFolder != "Second Game" || game.Folder != "Download" || game.Game != "Second Game" || game.Check != INBOX_UNCHECKED {
		t.Fatalf("the new game: %+v", game)
	}
	if copied.Ready || len(copied.Notes) != 1 || !strings.Contains(copied.Notes[0].Help, filepath.Join("My own name", "one.nsp")) {
		t.Fatalf("the copy: %+v", copied)
	}
	// a file a check found damaged is shown, and stays
	path := filepath.Join(inbox, "u1.nsp")
	info, _ := os.Stat(path)
	web.verifications().set(path, verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), Reason: "damaged", Checked: time.Now(), Checker: verifyChecker})
	if chosen := web.chosenInboxFiles([]string{path, filepath.Join(library, "My own name", "one.nsp")}); len(chosen) != 0 {
		t.Fatalf("a damaged file and one of the library are no choice: %v", chosen)
	}
	if page := web.inboxPage("en"); page.Ready != 1 {
		t.Fatalf("the damaged file is not ready: %+v", page)
	}
	// downloaded again, what was found before says nothing of it
	later := info.ModTime().Add(time.Minute)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if page := web.inboxPage("en"); page.Ready != 2 || page.Files[0].Check != INBOX_UNCHECKED {
		t.Fatalf("a changed file is not checked yet: %+v", page)
	}
}

func TestMoveFromTheInbox(t *testing.T) {
	web, library, inbox := inboxWeb(t)
	response := postForm(web, "/organize/inbox/move", url.Values{"path": {filepath.Join(inbox, "Download", "two.nsp"), filepath.Join(library, "My own name", "one.nsp")}})
	var result struct {
		Moved  int
		Failed []string
	}
	if json.Unmarshal(response.Body.Bytes(), &result); response.Code != http.StatusOK || result.Moved != 1 || len(result.Failed) != 0 {
		t.Fatalf("the move: %d %s", response.Code, response.Body.String())
	}
	folder := filepath.Join(library, "Second Game")
	if !exists(filepath.Join(folder, "Second Game [0100000000020000][v0].nsp")) || !exists(filepath.Join(folder, "Second Game [0100000000020000][v0].nfo")) {
		t.Fatal("the game and its notes go to the library")
	}
	// only the file chosen moved, and the folder it left empty went; never the inbox
	if exists(filepath.Join(inbox, "Download")) || !exists(filepath.Join(inbox, "u1.nsp")) || !exists(filepath.Join(inbox, "one (1).nsp")) || !exists(filepath.Join(library, "My own name", "one.nsp")) {
		t.Fatal("the other files stay")
	}
	runs := web.organizeRuns().list()
	if len(runs) != 1 || runs[0].Action != ORGANIZE_ACTION_INBOX {
		t.Fatalf("it can be undone: %+v", runs)
	}
}

// With its name taken in the library, a file stays as it is: not renamed inside the inbox, and
// said why.
func TestInboxFileWithItsNameTaken(t *testing.T) {
	web, library, inbox := inboxWeb(t)
	taken := filepath.Join(library, "Second Game", "Second Game [0100000000020000][v0].nsp")
	os.MkdirAll(filepath.Dir(taken), 0o755)
	if err := os.WriteFile(taken, []byte("another file with this name"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(inbox, "Download", "two.nsp")
	for _, file := range web.inboxPage("en").Files {
		if file.Path == path && (file.Ready || file.NewName != "" || len(file.Notes) == 0) {
			t.Fatalf("it cannot be moved: %+v", file)
		}
	}
	var result struct {
		Moved  int
		Failed []string
	}
	response := postForm(web, "/organize/inbox/move", url.Values{"path": {path}})
	json.Unmarshal(response.Body.Bytes(), &result)
	if result.Moved != 0 || len(result.Failed) != 1 || !exists(path) {
		t.Fatalf("it stays: %d %s", response.Code, response.Body.String())
	}
}

func TestInboxFolder(t *testing.T) {
	web, library, inbox := inboxWeb(t)
	inside := filepath.Join(library, "New")
	os.MkdirAll(inside, 0o755)
	for folder, ok := range map[string]bool{library: false, filepath.Dir(library): false, filepath.Join(inbox, "none"): false, "relative": false, inside: true, inbox: true, "": true} {
		if code := postForm(web, "/organize/inbox/folder", url.Values{"folder": {folder}}).Code; (code == http.StatusOK) != ok {
			t.Errorf("%q as the inbox: %d", folder, code)
		}
	}
	appSettings := &settings.AppSettings{Folder: library, InboxFolder: inbox}
	if folders := scanFolders(appSettings); len(folders) != 2 || folders[1] != inbox {
		t.Fatalf("the inbox is scanned the last: %v", folders)
	}
	// a disk unplugged does not stop the scan of the library
	appSettings.InboxFolder = filepath.Join(inbox, "gone")
	if folders := scanFolders(appSettings); len(folders) != 1 {
		t.Fatalf("an inbox that is not there: %v", folders)
	}
}

// The wizard saves the inbox and the language of the names; the Settings page leaves them.
func TestWizardSavesTheInbox(t *testing.T) {
	_, library, inbox := inboxWeb(t)
	saved := &settings.AppSettings{InboxFolder: "before"}
	form := &SettingsForm{ScanFolders: library, InboxFolder: inbox, NameLanguage: "es", SetAsideFailed: true}
	form.apply(saved)
	if saved.InboxFolder != "before" || saved.OrganizeOptions.NameLanguage != "" {
		t.Fatalf("Settings does not show them: %+v", saved)
	}
	form.OrganizeLayout = WIZARD_LAYOUT_FOLDER
	form.apply(saved)
	if saved.InboxFolder != inbox || saved.OrganizeOptions.NameLanguage != "es" || !saved.OrganizeOptions.SetAsideFailed {
		t.Fatalf("the wizard does: %+v", saved)
	}
}

func TestOrganizeWithTheNameOfALanguage(t *testing.T) {
	web, _, _ := inboxWeb(t)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.NameLanguage = "es" })
	if _, err := web.organize(ORGANIZE_ACTION_ORGANIZE, true); err != errNamesNotLoaded {
		t.Fatalf("without the names nothing is renamed back: %v", err)
	}
	switchDB, _ := web.state.get()
	switchDB.Localized = map[string]map[string]db.LocalizedTitle{"es": {"0100000000010000": {Name: "Primer juego"}}}
	operations, err := web.organize(ORGANIZE_ACTION_ORGANIZE, true)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, op := range operations {
		found = found || op.Kind == process.OP_MOVE && filepath.Base(op.To) == "Primer juego [0100000000010000][v0].nsp"
	}
	if !found {
		t.Fatalf("the Spanish name: %+v", operations)
	}
}

func TestSortByPlayers(t *testing.T) {
	items := []TitleItem{{Name: "C"}, {Name: "A", Players: 4}, {Name: "B", Players: 2}}
	for order, want := range map[string]string{"asc": "BAC", "desc": "ABC"} {
		filter := &TitleItemFilter{SortBy: "players", SortOrder: order}
		filter.Normalize()
		sorted := append([]TitleItem(nil), items...)
		if err := sortItems(filter, sorted); err != nil {
			t.Fatal(err)
		}
		names := ""
		for _, item := range sorted {
			names += item.Name
		}
		if names != want {
			t.Errorf("%s: %s, want %s", order, names, want)
		}
	}
}
