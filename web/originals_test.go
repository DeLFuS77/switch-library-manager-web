package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/internal/testnsp"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// originalsWeb is a library with a modified copy of a game, by the name given, and an inbox with the
// original, which is larger. The check of a file is made up: the files of altered are not signed.
func originalsWeb(t *testing.T, keep string, name string) (web *Web, modified string, original string, altered map[string]bool) {
	t.Helper()
	web = newTestWeb(t)
	testnsp.WriteKeys(web.dataFolder)
	if _, err := settings.InitSwitchKeys(web.dataFolder); err != nil {
		t.Fatal(err)
	}
	manager, err := db.NewLocalSwitchDBManager(web.dataFolder)
	if err != nil {
		t.Fatal(err)
	}
	manager.CheckedSignatures = web.checkedSignatures
	web.localDbManager = manager
	t.Cleanup(func() {
		waitForScan(web)
		manager.Close()
		settings.InitSwitchKeys(t.TempDir())
	})
	library, inbox := t.TempDir(), t.TempDir()
	modified, original = filepath.Join(library, "First Game", name), filepath.Join(inbox, "Original.nsp")
	os.MkdirAll(filepath.Dir(modified), 0o755)
	for _, path := range []string{modified, original} {
		if _, err := testnsp.WriteMultiTitleNsp(path, []testnsp.Title{{Id: 0x0100000000010000, Type: switchfs.ContentMetaType_Application, Content: "the game "}}); err != nil {
			t.Fatal(err)
		}
	}
	grow(t, original)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.Folder, s.ScanFolders, s.InboxFolder = library, nil, inbox
		s.OrganizeOptions.CreateFolderPerGame, s.OrganizeOptions.RenameFiles, s.OrganizeOptions.DeleteDuplicateFiles = true, true, true
		s.OrganizeOptions.FolderNameTemplate, s.OrganizeOptions.FileNameTemplate = "{TITLE_NAME}", "{TITLE_NAME} [{TITLE_ID}][v{VERSION}]"
		s.OrganizeOptions.KeepDuplicate = keep
	})
	altered = map[string]bool{modified: true}
	signatures, hashes := checkFileSignatures, verifyLibraryFile
	t.Cleanup(func() { checkFileSignatures, verifyLibraryFile = signatures, hashes })
	checkFileSignatures = func(path string) (switchfs.SignatureCheck, error) {
		check := switchfs.SignatureCheck{Checked: 2}
		if altered[path] {
			check.Unsigned = []string{"a.nca"}
		}
		return check, nil
	}
	verifyLibraryFile = func(context.Context, string, func(int64, int64)) (switchfs.FileCheck, error) {
		return switchfs.FileCheck{}, nil
	}
	web.HandleVerify()
	web.handleInbox()
	scanDrive(t, web)
	return web, modified, original, altered
}

// grow makes a file larger than its copies, with nothing any title is made of.
func grow(t *testing.T, path string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.Write(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
}

func waitForScan(web *Web) {
	for deadline := time.Now().Add(10 * time.Second); (web.state.IsSynchronizing() || web.backgroundWork.Load() > 0) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
}

// keptGame is the file the library keeps of the game.
func keptGame(web *Web) string {
	_, localDB := web.state.get()
	return localDB.TitlesMap["0100000000010"].File.ExtendedInfo.Path()
}

// checkInbox presses the button of the check of the inbox, and waits for all it does.
func checkInbox(t *testing.T, web *Web) {
	t.Helper()
	if code := postForm(web, "/verify/start", url.Values{"scope": {"inbox"}}).Code; code != http.StatusAccepted {
		t.Fatalf("start: %d", code)
	}
	waitForTask(t, web, tasklog.TASK_VERIFY)
	waitForScan(web)
}

// With the app choosing, the check of the inbox finds the copy of the library modified: the original
// is kept instead, though larger, and it can go to the library (#274).
func TestTheOriginalOfTheInboxTakesThePlaceOfAModifiedCopy(t *testing.T) {
	web, modified, original, _ := originalsWeb(t, settings.KEEP_AUTO, "Modified.nsp")
	if keptGame(web) != modified {
		t.Fatalf("nothing is known of them: the smaller one is kept: %s", keptGame(web))
	}
	checkInbox(t, web)
	if keptGame(web) != original {
		t.Fatalf("the original is kept: %s", keptGame(web))
	}
	file := inboxFile(t, web, "Original.nsp")
	if !file.Ready || file.Delete != "" || len(file.Replaces) != 1 || !strings.Contains(file.Replaces[0], "Modified.nsp") {
		t.Fatalf("it goes to the library: %+v", file)
	}
	// checked again, nothing changes: the library is not scanned for it
	scans := web.scansDone.Load()
	web.startVerificationOf([]string{modified, original}, -1, tasklog.TRIGGER_MANUAL)
	waitForTask(t, web, tasklog.TASK_VERIFY)
	waitForScan(web)
	if keptGame(web) != original || web.scansDone.Load() != scans {
		t.Fatalf("settled: %s, %d scans", keptGame(web), web.scansDone.Load()-scans)
	}
}

// The modified copy has the name the original would take: the inbox tells how to make room for it.
func TestTheInboxTellsHowToKeepAnOriginalWithItsNameTaken(t *testing.T) {
	web, modified, original, _ := originalsWeb(t, settings.KEEP_AUTO, "First Game [0100000000010000][v0].nsp")
	checkInbox(t, web)
	if keptGame(web) != original {
		t.Fatalf("the original is kept: %s", keptGame(web))
	}
	file := inboxFile(t, web, "Original.nsp")
	if file.Ready || len(file.Notes) != 1 || file.Notes[0].Text != "The library has it already, modified" || !strings.Contains(file.Notes[0].Help, "delete the modified one on the Space page") {
		t.Fatalf("what to do: %+v", file)
	}
	if !strings.Contains(file.Caution, "only original") {
		t.Fatalf("told before it is deleted: %+v", file)
	}
	// the Space page has it, ready to go; then the original moves
	if duplicates := spaceGroup(web.spaceGroups(), SPACE_DUPLICATES).Files; len(duplicates) != 1 || duplicates[0].Path != modified || !duplicates[0].Deletable {
		t.Fatalf("the modified one can be deleted: %+v", duplicates)
	}
	os.Remove(modified)
	scanDrive(t, web)
	if file := inboxFile(t, web, "Original.nsp"); !file.Ready {
		t.Fatalf("with its name free, it goes to the library: %+v", file)
	}
}

// A copy chosen in Issues, or a kind of file asked in the settings, stays whatever the check finds;
// the original is then never deleted by itself.
func TestAnOriginalIsNeverDeletedByItselfForAModifiedCopy(t *testing.T) {
	for _, keep := range []string{settings.KEEP_FIRST_FOUND, settings.KEEP_NSP, "chosen"} {
		web, modified, original, altered := originalsWeb(t, map[bool]string{true: settings.KEEP_AUTO, false: keep}[keep == "chosen"], "Modified.nsp")
		if keep == "chosen" {
			settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.KeepFiles = []string{modified} })
		}
		scans := web.scansDone.Load()
		checkInbox(t, web)
		if keptGame(web) != modified || web.scansDone.Load() != scans {
			t.Fatalf("%q: the copy of the library stays, with no scan: %s", keep, keptGame(web))
		}
		if _, err := web.organizeFiles(ORGANIZE_ACTION_CLEANUP, nil, false); err != nil {
			t.Fatal(err)
		}
		if !exists(original) || !exists(modified) {
			t.Fatalf("%q: the original is gone", keep)
		}
		operations, _ := web.organizeFiles(ORGANIZE_ACTION_CLEANUP, nil, true)
		told := false
		for _, op := range operations {
			told = told || op.Kind == process.OP_SKIP && op.From == original && op.Reason == NOTE_SPACE_KEPT_MODIFIED
		}
		if !told {
			t.Fatalf("%q: the preview tells why: %+v", keep, operations)
		}
		// both modified: neither is an original, and the duplicate goes as any other
		altered[original] = true
		web.startVerificationOf([]string{original}, -1, tasklog.TRIGGER_MANUAL)
		waitForTask(t, web, tasklog.TASK_VERIFY)
		waitForScan(web)
		if _, err := web.organizeFiles(ORGANIZE_ACTION_CLEANUP, nil, false); err != nil {
			t.Fatal(err)
		}
		if exists(original) || !exists(modified) {
			t.Fatalf("%q: a copy as modified as the one that stays goes", keep)
		}
	}
}

// The scan that puts the original in its place comes in the middle of the automations: the steps after
// the check wait for it, and work on the library as it is then.
func TestTheAutomationsGoOnAfterTheOriginalTakesItsPlace(t *testing.T) {
	saved := automationPollOverride.Load()
	automationPollOverride.Store(int64(10 * time.Millisecond))
	defer automationPollOverride.Store(saved)
	web, modified, original, _ := originalsWeb(t, settings.KEEP_AUTO, "Modified.nsp")
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.Quarantine.Keep = QUARANTINE_OFF
		s.Automation = settings.AutomationOptions{Enabled: true, Verify: true, CleanupUpdates: true, Organize: true}
	})
	queue := web.automation()
	queue.Paths, queue.Names, queue.Updates = []string{modified, original}, []string{"First Game"}, 1
	if !web.runAutomationOnce() || queue.Running != nil || len(queue.Paths) != 0 {
		t.Fatalf("every step is done: %+v", queue)
	}
	waitForScan(web)
	if task, ok := web.latestTask(tasklog.TASK_ORGANIZE); !ok || task.Trigger != tasklog.TRIGGER_AUTOMATION || keptGame(web) != original || !exists(original) {
		t.Fatalf("the last step ran, and the original stays: %+v %s", task, keptGame(web))
	}
	// the modified copy is the duplicate that goes: now, when the work after the scan still had it
	// open as the automations came to it (Windows does not delete a file in use)
	if _, err := web.organizeFiles(ORGANIZE_ACTION_CLEANUP, nil, false); err != nil {
		t.Fatal(err)
	}
	if exists(modified) || !exists(original) {
		t.Fatalf("modified %v, original %v", exists(modified), exists(original))
	}
}

// The original replaced by the modified copy goes from the Space page only when it is chosen on its
// own, after being told.
func TestSpaceAsksBeforeDeletingAnOriginal(t *testing.T) {
	web, dir := spaceWeb(t)
	duplicate := filepath.Join(dir, "Other [0100000000020000][v0] (copy).nsp")
	kept := filepath.Join(dir, "Other [0100000000020000][v0].nsp")
	game, compressed := filepath.Join(dir, "Game [0100000000010000][v0].nsp"), filepath.Join(dir, "Game [0100000000010000][v0].nsz")
	os.WriteFile(game, testPfs0("game.nca"), 0o644)
	os.WriteFile(compressed, testPfs0("game.ncz"), 0o644)
	checkedAs(t, web, kept, true, "a.nca")
	checkedAs(t, web, compressed, true, "game.nca")
	web.invalidateDerived()
	for id, path := range map[string]string{SPACE_DUPLICATES: duplicate, SPACE_COMPRESSED: game} {
		file := spaceGroup(web.spaceGroups(), id).Files[0]
		if file.Path != path || file.Deletable || !file.OnRequest || file.Note != NOTE_SPACE_KEPT_MODIFIED {
			t.Fatalf("%s: on request only: %+v", id, file)
		}
	}
	web.spacePreparing.Store(false)
	for deadline := time.Now().Add(10 * time.Second); !web.spaceReady() && time.Now().Before(deadline); {
		web.router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/space.html", nil))
		time.Sleep(20 * time.Millisecond)
	}
	page := httptest.NewRecorder()
	web.router.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/space.html", nil))
	if body := page.Body.String(); strings.Count(body, "may be the only original. Delete it anyway?") != 2 || strings.Contains(body, "not whole") {
		t.Fatal("its box asks, telling why")
	}
	if response := postForm(web, "/space/clean", url.Values{"rest": {SPACE_DUPLICATES}}); response.Code != http.StatusBadRequest {
		t.Fatalf("not taken with the rest of the group: %d", response.Code)
	}

	// modified as well: neither is an original
	checkedAs(t, web, duplicate, true, "a.nca")
	checkedAs(t, web, game, true, "game.nca")
	web.invalidateDerived()
	for _, id := range []string{SPACE_DUPLICATES, SPACE_COMPRESSED} {
		if file := spaceGroup(web.spaceGroups(), id).Files[0]; !file.Deletable || file.Note != "" {
			t.Fatalf("%s: both modified: %+v", id, file)
		}
	}
	// and an original stays for a modified copy
	checkedAs(t, web, kept, true)
	web.invalidateDerived()
	if file := spaceGroup(web.spaceGroups(), SPACE_DUPLICATES).Files[0]; !file.Deletable {
		t.Fatalf("the original stays: %+v", file)
	}
}

// A duplicate with several titles is offered on request only when none of the copies kept of its
// titles is damaged or still to be checked.
func TestSpaceLooksAtEveryCopyKeptOfAnOriginal(t *testing.T) {
	web, dir := spaceWeb(t)
	_, localDB := web.state.get()
	kept := filepath.Join(dir, "Other [0100000000020000][v0].nsp")
	duplicate := filepath.Join(dir, "Other [0100000000020000][v0] (copy).nsp")
	game := localDB.TitlesMap["0100000000010"].File.ExtendedInfo.Path()
	holdsTitles(web, duplicate, heldTitle{id: "0100000000020000"}, heldTitle{id: "0100000000010000"})
	checkedAs(t, web, kept, true, "a.nca")
	for _, c := range []struct {
		check func()
		note  string
	}{
		{func() {}, NOTE_SPACE_VERIFY_KEPT},
		{func() { checkedAs(t, web, game, false) }, NOTE_SPACE_KEPT_DAMAGED},
		{func() { checkedAs(t, web, game, true) }, NOTE_SPACE_KEPT_MODIFIED},
		// the one its reason names is sound, and another is modified
		{func() { checkedAs(t, web, game, true, "b.nca"); checkedAs(t, web, kept, true) }, NOTE_SPACE_KEPT_MODIFIED},
	} {
		c.check()
		web.invalidateDerived()
		file := spaceGroup(web.spaceGroups(), SPACE_DUPLICATES).Files[0]
		if file.Deletable || file.Note != c.note || file.OnRequest != (c.note == NOTE_SPACE_KEPT_MODIFIED) {
			t.Fatalf("%q: %+v", c.note, file)
		}
	}
}

// The check of the whole library also looks at the other copy of a game found modified: it may be the
// original, and nothing else checks it.
func TestTheCheckOfTheLibraryLooksForTheOriginal(t *testing.T) {
	web, dir := spaceWeb(t)
	duplicate := filepath.Join(dir, "Other [0100000000020000][v0] (copy).nsp")
	kept := filepath.Join(dir, "Other [0100000000020000][v0].nsp")
	due := func() bool {
		files, _, _ := web.filesToVerify(web.verifications(), nil, true, true, verifyRecheckChanged)
		for _, file := range files {
			if file.path == duplicate {
				return true
			}
		}
		return false
	}
	checkedAs(t, web, filepath.Join(dir, "Game [0100000000010000][v0].nsp"), true)
	checkedAs(t, web, kept, true)
	if due() || !web.nothingToVerify(nil, tasklog.VERIFY_LEVEL_BOTH) {
		t.Fatal("the copy that stays is an original: its duplicate is not checked")
	}
	checkedAs(t, web, kept, true, "a.nca")
	if !due() || web.nothingToVerify(nil, tasklog.VERIFY_LEVEL_BOTH) {
		t.Fatal("the copy that stays is modified: its duplicate is checked")
	}
	checkedAs(t, web, duplicate, true)
	if due() || !web.nothingToVerify(nil, tasklog.VERIFY_LEVEL_BOTH) {
		t.Fatal("once")
	}
}

// The count told when the choice changes follows what the check knows of the copies.
func TestDuplicatesChangingWithAModifiedCopy(t *testing.T) {
	web, dir := spaceWeb(t)
	duplicate := filepath.Join(dir, "Other [0100000000020000][v0] (copy).nsp")
	kept := filepath.Join(dir, "Other [0100000000020000][v0].nsp")
	if got := web.duplicatesChanging(settings.KEEP_AUTO); got != 0 {
		t.Fatalf("two copies of the same size: %d", got)
	}
	checkedAs(t, web, kept, true, "a.nca")
	checkedAs(t, web, duplicate, true)
	if got := web.duplicatesChanging(settings.KEEP_AUTO); got != 1 {
		t.Fatalf("the original takes the place of the modified one: %d", got)
	}
	if got := web.duplicatesChanging(settings.KEEP_NSP); got != 0 {
		t.Fatalf("a kind of file was asked: %d", got)
	}
}
