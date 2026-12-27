package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// titleFilesWeb is a library with a game in a folder of its own (its base, an update, a DLC and a
// file that is no game), another one next to it, and a duplicate of the first.
func titleFilesWeb(t *testing.T) (*Web, string) {
	t.Helper()
	web := newTestWeb(t)
	library := t.TempDir()
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.Folder = library
		s.OrganizeOptions.CreateFolderPerGame, s.OrganizeOptions.RenameFiles = true, false
		s.OrganizeOptions.FolderNameTemplate = "{TITLE_NAME}"
		s.OrganizeOptions.FileNameTemplate = "{TITLE_NAME} [{TITLE_ID}][v{VERSION}]"
	})
	info := func(id string, version int, parts ...string) db.SwitchFileInfo {
		path := filepath.Join(append([]string{library}, parts...)...)
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(path), 0o644); err != nil {
			t.Fatal(err)
		}
		return db.SwitchFileInfo{ExtendedInfo: db.ExtendedFileInfo{FileName: filepath.Base(path), BaseFolder: filepath.Dir(path), Size: int64(len(path))},
			Metadata: &switchfs.ContentMetaAttributes{TitleId: id, Version: version}}
	}
	first := &db.SwitchGameFiles{BaseExist: true, File: info("0100000000010000", 0, "sky garden", "sgs_base.nsp"),
		Updates: map[int]db.SwitchFileInfo{65536: info("0100000000010800", 65536, "sky garden", "upd", "sgs_u.nsp")}, LatestUpdate: 65536,
		Dlc: map[string]db.SwitchFileInfo{"0100000000011001": info("0100000000011001", 0, "sky garden", "sgs_d.nsp")}}
	second := &db.SwitchGameFiles{BaseExist: true, File: info("0100000000020000", 0, "Second Game", "Second Game [0100000000020000][v0].nsp")}
	info("", 0, "sky garden", "sgs_base.nfo")
	info("", 0, "sky garden", "notes", "read me.txt")
	copyOf := info("0100000000010000", 0, "old", "again.nsp")
	kept := filepath.Join(first.File.ExtendedInfo.BaseFolder, first.File.ExtendedInfo.FileName)
	web.state.set(&db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{
		"0100000000010": {Attributes: db.TitleAttributes{Id: "0100000000010000", Name: "Sky Garden Story"}, Dlc: map[string]db.TitleAttributes{"0100000000011001": {Id: "0100000000011001", Name: "Bees"}}},
		"0100000000020": {Attributes: db.TitleAttributes{Id: "0100000000020000", Name: "Second Game"}},
	}}, &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{"0100000000010": first, "0100000000020": second},
		Skipped: map[db.ExtendedFileInfo]db.SkippedFile{copyOf.ExtendedInfo: {ReasonCode: db.REASON_DUPLICATE, ReasonText: "duplicate base file (" + kept + ")"}}})
	web.handleTitleFiles()
	return web, library
}

// tree lists the files below a folder, by their path in it, without the quarantine.
func tree(t *testing.T, root string) string {
	t.Helper()
	files := []string{}
	filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		rel, _ := filepath.Rel(root, path)
		if entry.IsDir() && entry.Name() == QUARANTINE_FOLDER {
			return filepath.SkipDir
		}
		if !entry.IsDir() {
			files = append(files, filepath.ToSlash(rel))
		} else if entries, _ := os.ReadDir(path); len(entries) == 0 {
			files = append(files, filepath.ToSlash(rel)+"/")
		}
		return nil
	})
	return strings.Join(files, "\n")
}

const renamedTree = `Second Game/Second Game [0100000000020000][v0].nsp
Sky Garden Story/Sky Garden Story [0100000000010000][v0].nfo
Sky Garden Story/Sky Garden Story [0100000000010000][v0].nsp
Sky Garden Story/Sky Garden Story [0100000000011001][v0].nsp
Sky Garden Story/notes/read me.txt
Sky Garden Story/upd/Sky Garden Story [0100000000010800][v65536].nsp
old/again.nsp`

func TestRenameTitle(t *testing.T) {
	web, library := titleFilesWeb(t)
	before := tree(t, library)
	if !web.titleNamesDiffer("0100000000010000") || web.titleNamesDiffer("0100000000020000") {
		t.Fatal("only the first game has names of its own")
	}
	ask := func(path string, folder string) RenameResponse {
		response := postForm(web, path, url.Values{"id": {"0100000000010000"}, "folder": {folder}})
		var rename RenameResponse
		if err := json.Unmarshal(response.Body.Bytes(), &rename); err != nil || response.Code != http.StatusOK {
			t.Fatalf("%d %s", response.Code, response.Body)
		}
		return rename
	}
	preview := ask("/title/rename/preview", "")
	if preview.Folder == nil || preview.Folder.To != "Sky Garden Story" || len(preview.Files) != 4 || preview.Changes != 5 {
		t.Fatalf("what it would do: %+v", preview)
	}
	if now := tree(t, library); now != before {
		t.Fatalf("a preview changes nothing: %s", now)
	}
	if done := ask("/title/rename", "true"); done.Changes != 5 || done.Folder.Problem != "" {
		t.Fatalf("done: %+v", done)
	}
	if now := tree(t, library); now != renamedTree {
		t.Fatalf("each file in its place with its name:\n%s", now)
	}
	// it can be undone, with every file of the folder
	runs := web.organizeRuns().list()
	if len(runs) != 1 || runs[0].Action != ORGANIZE_ACTION_RENAME {
		t.Fatalf("the runs: %+v", runs)
	}
	waitForBackgroundWork(web)
	if undone, err := web.runUndo(runs[0].Id, "en"); err != nil {
		t.Fatalf("undone: %+v %v", undone, err)
	}
	if now := tree(t, library); now != before {
		t.Fatalf("as it was:\n%s\n---\n%s", now, before)
	}
}

// The rename writes the name the user gave the game, else the one in the language chosen in Organize.
func TestRenameTitleWithItsOwnName(t *testing.T) {
	const id = "0100000000010000"
	web, _ := titleFilesWeb(t)
	names := func(want string) {
		t.Helper()
		if !web.titleNamesDiffer(id) {
			t.Fatalf("%s: the page offers no rename", want)
		}
		rename, err := web.renameTitle(id, true, true)
		if err != nil || filepath.Base(rename.NewFolder) != want || filepath.Base(rename.Operations[0].To) != want+" [0100000000010000][v0].nsp" {
			t.Fatalf("%q: %q %+v %v", want, rename.NewFolder, rename.Operations, err)
		}
	}
	switchDB, localDB := web.state.get()
	french := *switchDB
	french.Localized = map[string]map[string]db.LocalizedTitle{"fr": {id: {Name: "Le Jardin de l'Été"}}}
	web.state.set(&french, localDB)
	names("Sky Garden Story")
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.NameLanguage = "fr" })
	names("Le Jardin de l'Eté")
	if _, err := web.titleOverrides().set(id, TitleOverride{Name: "My Garden"}); err != nil {
		t.Fatal(err)
	}
	web.applyTitleOverrides()
	names("My Garden")
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.NameLanguage = "" })
	names("My Garden")
}

// With the setting of the names of the game files, the rename writes the name the page shows, the one
// the game gives itself in the language, and the name of the game once in its DLC; then nothing is
// left to rename or to organize (#266).
func TestRenameTitleWithTheNameOfItsFile(t *testing.T) {
	const id = "0100000000010000"
	web, library := titleFilesWeb(t)
	switchDB, localDB := web.state.get()
	switchDB.Localized = map[string]map[string]db.LocalizedTitle{"fr": {}}
	switchDB.TitlesMap["0100000000010"].Dlc["0100000000011001"] = db.TitleAttributes{Id: "0100000000011001", Name: "SKY GARDEN STORY - Bees"}
	localDB.TitlesMap["0100000000010"].File.Metadata.Ncap = &switchfs.Nacp{TitleName: map[string]switchfs.NacpTitle{
		"AmericanEnglish": {Title: "Sky Garden Story"}, "French": {Title: "Histoire du jardin"}}}
	lookup, previous := web.libraryNacp, fileNacp.Load()
	fileNacp.Store(&lookup)
	t.Cleanup(func() { fileNacp.Store(previous); nacpNamesFirst.Store(false) })
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.OrganizeOptions.NameLanguage, s.OrganizeOptions.RenameFiles = "fr", true
		s.OrganizeOptions.FileNameTemplate = "{TITLE_NAME} ({DLC_NAME}) [{TITLE_ID}][v{VERSION}]"
	})
	for _, setting := range []bool{false, true} {
		settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.NacpNamesFirst = setting })
		nacpNamesFirst.Store(setting)
		shown := titleName(switchDB, "fr", id, "Sky Garden Story")
		if rename, err := web.renameTitle(id, true, true); err != nil || filepath.Base(rename.NewFolder) != shown {
			t.Fatalf("setting %v: the page shows %q: %q %v", setting, shown, rename.NewFolder, err)
		}
	}
	if _, err := web.renameTitle(id, true, false); err != nil {
		t.Fatal(err)
	}
	if now := tree(t, library); !strings.Contains(now, "Histoire du jardin/Histoire du jardin (Bees) [0100000000011001][v0].nsp") {
		t.Fatalf("the name of the game once:\n%s", now)
	}
	waitForBackgroundWork(web)
	_, localDB = web.state.get()
	local := localDB.TitlesMap["0100000000010"]
	folder := filepath.Join(library, "Histoire du jardin")
	place := func(file db.SwitchFileInfo, folder string, name string) db.SwitchFileInfo {
		file.ExtendedInfo.BaseFolder, file.ExtendedInfo.FileName = folder, name
		return file
	}
	local.File = place(local.File, folder, "Histoire du jardin [0100000000010000][v0].nsp")
	local.Updates[65536] = place(local.Updates[65536], filepath.Join(folder, "upd"), "Histoire du jardin [0100000000010800][v65536].nsp")
	local.Dlc["0100000000011001"] = place(local.Dlc["0100000000011001"], folder, "Histoire du jardin (Bees) [0100000000011001][v0].nsp")
	web.invalidateDerived()
	if web.titleNamesDiffer(id) {
		t.Error("the page offers the rename again")
	}
	operations, err := web.organize(ORGANIZE_ACTION_ORGANIZE, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		if op.Kind == process.OP_MOVE && filepath.Base(op.From) != filepath.Base(op.To) {
			t.Errorf("Organize renames it again: %+v", op)
		}
	}
}

func TestRenameTitleWithoutItsFolder(t *testing.T) {
	web, library := titleFilesWeb(t)
	if _, err := web.renameTitle("0100000000010000", false, false); err != nil {
		t.Fatal(err)
	}
	if now := tree(t, library); strings.Contains(now, "Sky Garden Story/") || !strings.Contains(now, "sky garden/upd/Sky Garden Story [0100000000010800][v65536].nsp") {
		t.Fatalf("the folder keeps its name:\n%s", now)
	}
	// Organize leaves the folders of the games, or makes none: this one stays too
	for _, change := range []func(o *settings.OrganizeOptions){
		func(o *settings.OrganizeOptions) { o.KeepGameFolders = true },
		func(o *settings.OrganizeOptions) { o.CreateFolderPerGame = false },
	} {
		web, _ := titleFilesWeb(t)
		settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { change(&s.OrganizeOptions) })
		if rename, err := web.renameTitle("0100000000010000", true, true); err != nil || rename.Folder != "" || len(rename.Operations) == 0 {
			t.Errorf("its folder stays: %+v %v", rename, err)
		}
	}
}

// A folder with something else of the library in it is no game's own, and nothing is written over.
func TestRenameTitleKeepsOthers(t *testing.T) {
	web, library := titleFilesWeb(t)
	_, localDB := web.state.get()
	os.MkdirAll(filepath.Join(library, "Sky Garden Story"), 0o755)
	os.WriteFile(filepath.Join(library, "Sky Garden Story", "mine.txt"), []byte("mine"), 0o644)
	taken := filepath.Join(library, "sky garden", "Sky Garden Story [0100000000011001][v0].nsp")
	os.WriteFile(taken, []byte("another"), 0o644)
	rename, err := web.renameTitle("0100000000010000", true, false)
	response := newRenameResponse(rename, "en")
	if err != nil || response.Folder.Problem == "" {
		t.Fatalf("the name of the folder is taken: %+v %v", response, err)
	}
	kept := 0
	for _, file := range response.Files {
		if file.Problem != "" {
			kept++
		}
	}
	if data, _ := os.ReadFile(taken); string(data) != "another" || kept != 1 || !exists(filepath.Join(library, "sky garden", "sgs_d.nsp")) {
		t.Fatalf("no file is written over: %+v", response)
	}
	inside := localDB.TitlesMap["0100000000020"]
	inside.File.ExtendedInfo.BaseFolder = filepath.Join(library, "sky garden", "deep")
	web.invalidateDerived()
	if rename, _ := web.renameTitle("0100000000010000", true, true); rename.Folder != "" {
		t.Fatalf("another game is in the folder: %+v", rename)
	}
	inside.File.ExtendedInfo.BaseFolder = library
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.ScanFolders = []string{filepath.Join(library, "sky garden", "more")} })
	os.MkdirAll(filepath.Join(library, "sky garden", "more"), 0o755)
	if rename, _ := web.renameTitle("0100000000010000", true, true); rename.Folder != "" {
		t.Fatalf("a folder of the library is in it: %+v", rename)
	}
}

func TestDeleteTitle(t *testing.T) {
	const id = "0100000000010000"
	remove := func(web *Web, kinds string, files int, forever bool) int {
		return postForm(web, "/title/delete", url.Values{"id": {id}, "kinds": {kinds}, "files": {strconv.Itoa(files)}, "forever": {strconv.FormatBool(forever)}}).Code
	}
	web, library := titleFilesWeb(t)
	before := tree(t, library)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.Quarantine.Keep = QUARANTINE_OFF })
	removal := web.titleRemoval(id)
	if len(removal.Groups) != 4 || removal.Files != 4 || removal.Quarantine {
		t.Fatalf("what can go: %+v", removal)
	}
	// nothing chosen, other files than the ones shown, or for good without saying so
	if none, other, unsaid := remove(web, "", 0, true), remove(web, "game", 2, true), remove(web, "game", 1, false); none != http.StatusBadRequest || other != http.StatusConflict || unsaid != http.StatusBadRequest {
		t.Fatalf("refused: %d %d %d", none, other, unsaid)
	}
	if now := tree(t, library); now != before {
		t.Fatalf("nothing is touched: %s", now)
	}
	if code := remove(web, "updates", 1, true); code != http.StatusOK {
		t.Fatalf("the update: %d", code)
	}
	if exists(filepath.Join(library, "sky garden", "upd")) || !exists(filepath.Join(library, "sky garden", "sgs_base.nsp")) {
		t.Fatalf("its folder goes as it is empty: %s", tree(t, library))
	}

	// all of it, to the quarantine: the folder stays while something is in it
	web, library = titleFilesWeb(t)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.Quarantine.Keep = "30" })
	if code := remove(web, "game,updates,dlc,copies", 4, false); code != http.StatusOK {
		t.Fatalf("all of it: %d", code)
	}
	want := "Second Game/Second Game [0100000000020000][v0].nsp\nsky garden/notes/read me.txt\nsky garden/sgs_base.nfo"
	if now := tree(t, library); now != want {
		t.Fatalf("only its files go:\n%s", now)
	}
	if !exists(library) || len(web.quarantine().list()) != 4 {
		t.Fatalf("they wait in the quarantine: %d", len(web.quarantine().list()))
	}
}

// A file that holds another game too is not offered, nor one in parts.
func TestDeleteTitleLeavesWhatIsShared(t *testing.T) {
	web, _ := titleFilesWeb(t)
	_, localDB := web.state.get()
	localDB.TitlesMap["0100000000020"].File.ExtendedInfo = localDB.TitlesMap["0100000000010"].File.ExtendedInfo
	web.invalidateDerived()
	removal := web.titleRemoval("0100000000010000")
	if removal.Shared != 1 || removal.Files != 2 {
		t.Fatalf("a file of two games: %+v", removal)
	}
	localDB.TitlesMap["0100000000010"].IsSplit = true
	if removal := web.titleRemoval("0100000000010000"); removal.Split != 2 || removal.Files != 0 {
		t.Fatalf("a file in parts: %+v", removal)
	}
}

// The page asks whether the names differ each time: it must not be felt in a big library.
func TestTitleNamesAreQuick(t *testing.T) {
	web := newTestWeb(t)
	library := t.TempDir()
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.Folder, s.OrganizeOptions.CreateFolderPerGame = library, true })
	localDB := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{}}
	for i := 0; i < 5000; i++ {
		key := fmt.Sprintf("0100%09X", i)
		file := func(name string) db.SwitchFileInfo {
			return db.SwitchFileInfo{ExtendedInfo: db.ExtendedFileInfo{FileName: name, BaseFolder: filepath.Join(library, key)}, Metadata: &switchfs.ContentMetaAttributes{TitleId: key + "000"}}
		}
		localDB.TitlesMap[key] = &db.SwitchGameFiles{BaseExist: true, File: file("a.nsp"), Updates: map[int]db.SwitchFileInfo{1: file("u.nsp")}, Dlc: map[string]db.SwitchFileInfo{key + "001": file("d.nsp")}}
	}
	web.state.set(&db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{}}, localDB)
	id := "0100000000010000"
	if !web.titleNamesDiffer(id) {
		t.Fatal("the names differ")
	}
	start := time.Now()
	const rounds = 20
	for range rounds {
		web.titleNamesDiffer(id)
		web.titleRemoval(id)
	}
	if each := time.Since(start) / rounds; each > 20*time.Millisecond {
		t.Errorf("%v each", each)
	} else {
		t.Logf("%v each", each)
	}
}
