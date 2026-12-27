package web

import (
	"encoding/json"
	"fmt"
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

// leftIn writes a file of a folder, written an hour ago, and gives it as the scan does.
func leftIn(t *testing.T, folder string, name string) db.ExtendedFileInfo {
	t.Helper()
	os.MkdirAll(folder, 0o755)
	path := filepath.Join(folder, name)
	if err := os.WriteFile(path, []byte(name), 0o644); err != nil {
		t.Fatal(err)
	}
	before := time.Now().Add(-time.Hour)
	os.Chtimes(path, before, before)
	return db.ExtendedFileInfo{FileName: name, BaseFolder: folder, Size: int64(len(name))}
}

// checkedAs keeps the result of a check of a file, with the NCA files of it not signed.
func checkedAs(t *testing.T, web *Web, path string, sound bool, unsigned ...string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	record := verifyRecord{OK: sound, Size: info.Size(), ModTime: info.ModTime().UnixNano(), Checked: time.Now(), Checker: verifyChecker}
	if !sound {
		record.Reason = "damaged"
	}
	web.verifications().set(path, record)
	web.verifications().setSignatures(path, info, unsigned)
}

// leftoversWeb is the library of inboxWeb with an update of its game, and an inbox with one file of
// each kind that stays in it.
func leftoversWeb(t *testing.T) (web *Web, library string, inbox string) {
	web, library, inbox = inboxWeb(t)
	kept := filepath.Join(library, "My own name", "one.nsp")
	newer := leftIn(t, filepath.Join(library, "My own name"), "update2.nsp")
	_, localDB := web.state.get()
	game := localDB.TitlesMap["0100000000010"]
	update := func(file db.ExtendedFileInfo, version int) {
		game.Updates[version] = db.SwitchFileInfo{ExtendedInfo: file, Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000010800", Version: version}}
	}
	update(newer, 131072)
	game.LatestUpdate = 131072
	old := game.Updates[65536].ExtendedInfo
	localDB.Skipped[old] = db.SkippedFile{ReasonCode: db.REASON_OLD_UPDATE, ReasonText: "old update file, newer update exist locally (" + newer.Path() + ")"}
	// the name tells the update without reading it
	named := leftIn(t, inbox, "one [0100000000010800][v65536].nsp")
	delete(localDB.Skipped, old)
	os.Remove(old.Path())
	update(named, 65536)
	localDB.Skipped[named] = db.SkippedFile{ReasonCode: db.REASON_OLD_UPDATE, ReasonText: "old update file, newer update exist locally (" + newer.Path() + ")"}
	localDB.Skipped[leftIn(t, inbox, "cut.nsp")] = db.SkippedFile{ReasonCode: db.REASON_MALFORMED_FILE, ReasonText: "failed to read NSP [reason: unexpected EOF]", CutShort: true}
	localDB.Skipped[leftIn(t, inbox, "odd.nsp")] = db.SkippedFile{ReasonCode: db.REASON_MALFORMED_FILE, ReasonText: "failed to read NSP [reason: no content metadata found]"}
	localDB.Skipped[leftIn(t, inbox, "keys.nsp")] = db.SkippedFile{ReasonCode: db.REASON_MALFORMED_FILE, ReasonText: "failed to read NSP [reason: prod.keys has no key_area_key_application_15]"}
	localDB.Skipped[leftIn(t, inbox, "one.nup")] = db.SkippedFile{ReasonCode: db.REASON_OTHER_FORMAT, ReasonText: "in another format (" + kept + ")"}
	localDB.Skipped[leftIn(t, inbox, "rebuilt.nsp")] = db.SkippedFile{ReasonCode: db.REASON_DUPLICATE, OtherVersion: true, ReasonText: "base file of another version (" + kept + ")"}
	localDB.Skipped[leftIn(t, inbox, "name only.nsp")] = db.SkippedFile{ReasonCode: db.REASON_FILENAME_FALLBACK, ReasonText: "identified by file name only, failed to read NSP [reason: not an NSP file]"}
	holds(web, filepath.Join(inbox, "one (1).nsp"), "0100000000010000")
	web.invalidateDerived()
	return web, library, inbox
}

// inboxFile is a file of the page of the inbox, by its name.
func inboxFile(t *testing.T, web *Web, name string) InboxFile {
	t.Helper()
	for _, file := range web.inboxPage("en").Files {
		if file.Name == name {
			return file
		}
	}
	t.Fatalf("%s is not in the inbox", name)
	return InboxFile{}
}

func TestInboxTellsWhatCanBeDeleted(t *testing.T) {
	web, library, inbox := leftoversWeb(t)
	kept := filepath.Join(library, "My own name", "one.nsp")

	// a copy goes only once the one of the library was checked and is sound
	copied := inboxFile(t, web, "one (1).nsp")
	if copied.Delete != "" || copied.Notes[0].Text != "The library has it already, not checked" || !strings.Contains(copied.Notes[0].Help, "one.nsp") {
		t.Fatalf("the library's one is not checked: %+v", copied)
	}
	if page := web.inboxPage("en"); !page.UncheckedCopies {
		t.Fatal("the check of the inbox is offered, for the copy of the library")
	}
	// and for the one of the inbox, which may be the modified one
	for _, path := range []string{kept, filepath.Join(inbox, "one (1).nsp")} {
		if page := web.inboxPage("en"); !page.UncheckedCopies {
			t.Fatalf("the check is offered while %s is not checked", path)
		}
		checkedAs(t, web, path, true)
	}
	if page := web.inboxPage("en"); page.UncheckedCopies {
		t.Fatal("both are checked")
	}
	checkedAs(t, web, kept, true)
	if copied = inboxFile(t, web, "one (1).nsp"); copied.Delete == "" || copied.Caution != "" || copied.Ready {
		t.Fatalf("the library has a sound one: %+v", copied)
	}
	checkedAs(t, web, kept, false)
	if copied = inboxFile(t, web, "one (1).nsp"); copied.Delete != "" {
		t.Fatalf("the library's one is damaged: %+v", copied)
	}

	// the library's one is modified: the one of the inbox may be the only original
	checkedAs(t, web, kept, true, "a.nca")
	if copied = inboxFile(t, web, "one (1).nsp"); copied.Delete == "" || !strings.Contains(copied.Caution, "only original") || copied.Notes[0].Text != "The library has it already, modified" {
		t.Fatalf("the library's one is modified: %+v", copied)
	}
	checkedAs(t, web, kept, true)
	checkedAs(t, web, filepath.Join(inbox, "one (1).nsp"), true, "a.nca")
	if copied = inboxFile(t, web, "one (1).nsp"); copied.Delete == "" || !strings.Contains(copied.Caution, "This one is modified") {
		t.Fatalf("the one of the inbox is modified: %+v", copied)
	}

	// checked, but not whole: only once the user reads it, as in Space
	info, _ := os.Stat(kept)
	web.verifications().set(kept, verifyRecord{OK: true, Partial: true, Size: info.Size(), ModTime: info.ModTime().UnixNano(), Checker: verifyChecker})
	web.verifications().setSignatures(filepath.Join(inbox, "one (1).nsp"), fileInfoOf(filepath.Join(inbox, "one (1).nsp")), nil)
	if copied = inboxFile(t, web, "one (1).nsp"); copied.Delete == "" || !strings.Contains(copied.Caution, "checked whole") {
		t.Fatalf("the library's one was checked in part: %+v", copied)
	}

	for name, can := range map[string]bool{"cut.nsp": true, "odd.nsp": true, "keys.nsp": false, "one.nup": false, "rebuilt.nsp": false, "name only.nsp": false, "two.nsp": false} {
		if file := inboxFile(t, web, name); (file.Delete != "") != can {
			t.Errorf("%s can be deleted: %+v", name, file)
		}
	}
	// what stays tells why
	for _, file := range web.inboxPage("en").Files {
		if !file.Ready && len(file.Notes) == 0 {
			t.Errorf("%s stays without a reason: %+v", file.Name, file)
		}
	}
	if odd := inboxFile(t, web, "odd.nsp"); odd.Caution == "" {
		t.Errorf("a file that may not be broken is not chosen with the others: %+v", odd)
	}
	if nup := inboxFile(t, web, "one.nup"); nup.Notes[0].Text != "The library has it in another format" {
		t.Errorf("the other format: %+v", nup.Notes)
	}
	// a file that is being copied ends before its contents do too
	now := time.Now()
	os.Chtimes(filepath.Join(inbox, "cut.nsp"), now, now)
	if cut := inboxFile(t, web, "cut.nsp"); cut.Delete != "" || !strings.Contains(cut.Notes[0].Help, "copied") {
		t.Errorf("a file changed a moment ago: %+v", cut)
	}
}

func TestInboxOldUpdateStays(t *testing.T) {
	web, library, inbox := leftoversWeb(t)
	name := "one [0100000000010800][v65536].nsp"
	path := filepath.Join(inbox, name)
	old := inboxFile(t, web, name)
	if old.Ready || old.NewName != "" || old.Delete == "" || len(old.Notes) != 1 || old.Notes[0].Text != "The library has a newer one" {
		t.Fatalf("the library has a newer one: %+v", old)
	}
	if chosen := web.chosenInboxFiles([]string{path}); len(chosen) != 0 {
		t.Fatalf("it does not go to the library: %v", chosen)
	}
	// kept on purpose, it goes
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.OrganizeOptions.KeepUpdates = []string{"0100000000010800:65536"}
	})
	if old = inboxFile(t, web, name); !old.Ready || old.Delete != "" || len(old.Notes) != 1 || !strings.Contains(old.Notes[0].Help, NOTE_KEPT_BY_CHOICE) {
		t.Fatalf("a version kept: %+v", old)
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.KeepUpdates = nil })
	// and so does one whose newer version is of no use
	checkedAs(t, web, filepath.Join(library, "My own name", "update2.nsp"), false)
	if old = inboxFile(t, web, name); !old.Ready || old.Delete != "" {
		t.Fatalf("the newer one is damaged: %+v", old)
	}
	// an older NUP next to an NSP is not older than it: both stay, and it goes as before
	_, localDB := web.state.get()
	game := localDB.TitlesMap["0100000000010"]
	nup := leftIn(t, inbox, "one [0100000000010800][v1].nup")
	game.Updates[1] = db.SwitchFileInfo{ExtendedInfo: nup, Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000010800", Version: 1}}
	localDB.Skipped[nup] = db.SkippedFile{ReasonCode: db.REASON_OTHER_FORMAT, ReasonText: "in another format (" + filepath.Join(library, "My own name", "update2.nsp") + ")"}
	if file := inboxFile(t, web, nup.FileName); !file.Ready || file.Delete != "" {
		t.Fatalf("the other format: %+v", file)
	}
}

// deleteInbox asks the inbox to delete files, and gives the answer.
// deleteInbox asks to delete files of the inbox; warned is the one the user was told something of.
func deleteInbox(web *Web, warned string, forever string, paths ...string) (int, map[string]any) {
	response := postForm(web, "/organize/inbox/delete", url.Values{"path": paths, "warned": {warned}, "forever": {forever}})
	result := map[string]any{}
	json.Unmarshal(response.Body.Bytes(), &result)
	return response.Code, result
}

func TestDeleteFromTheInbox(t *testing.T) {
	web, library, inbox := leftoversWeb(t)
	kept := filepath.Join(library, "My own name", "one.nsp")
	checkedAs(t, web, kept, true)
	in := func(name string) string { return filepath.Join(inbox, name) }
	refused := func(why string, warned string, forever string, paths ...string) {
		t.Helper()
		if code, _ := deleteInbox(web, warned, forever, paths...); code == http.StatusOK {
			t.Fatalf("%s: deleted", why)
		}
		for _, path := range append(paths, in("cut.nsp"), kept) {
			if path != "" && !exists(path) {
				t.Fatalf("%s: %s is gone", why, path)
			}
		}
	}
	refused("nothing chosen", "", "true")
	refused("for good, without a tick", "", "", in("cut.nsp"))
	refused("a file of the library", "", "true", kept)
	refused("one written to look like one of the inbox", "", "true", filepath.Join(inbox, "..", filepath.Base(library), "My own name", "one.nsp"))
	refused("one about to be moved", "", "true", filepath.Join(inbox, "Download", "two.nsp"))
	refused("one good and one that may not go", "", "true", in("cut.nsp"), in("one.nup"))
	refused("the game as it was, next to one with its update", "", "true", in("rebuilt.nsp"))
	refused("one that asks for a key", "", "true", in("keys.nsp"))
	refused("one with something to know, not told", "", "true", in("odd.nsp"))
	refused("one with something to know, told of another", in("cut.nsp"), "true", in("cut.nsp"), in("odd.nsp"))

	code, result := deleteInbox(web, in("odd.nsp"), "true", in("cut.nsp"), in("cut.nsp"), in("odd.nsp"), in("one (1).nsp"), in("one [0100000000010800][v65536].nsp"))
	if code != http.StatusOK || result["deleted"] != float64(4) || result["failed"] != float64(0) || result["freed"] == float64(0) {
		t.Fatalf("the four go, each once: %d %v", code, result)
	}
	for _, name := range []string{"cut.nsp", "odd.nsp", "one (1).nsp", "one [0100000000010800][v65536].nsp"} {
		if exists(in(name)) {
			t.Errorf("%s stays", name)
		}
	}
	for _, path := range []string{kept, in("one.nup"), in("rebuilt.nsp"), in("keys.nsp"), filepath.Join(inbox, "Download", "two.nsp"), filepath.Join(inbox, "Download", "two.nfo")} {
		if !exists(path) {
			t.Errorf("%s is gone", path)
		}
	}
}

// The folder of a file deleted stays while it holds anything else.
func TestInboxDeleteLeavesAFolderInUse(t *testing.T) {
	web, _, inbox := inboxWeb(t)
	folder := filepath.Join(inbox, "Download")
	path := filepath.Join(folder, "two.nsp")
	checkedAs(t, web, path, false)
	if code, _ := deleteInbox(web, "", "true", path); code != http.StatusOK || exists(path) || !exists(filepath.Join(folder, "two.nfo")) {
		t.Fatalf("only the damaged file goes: %d", code)
	}
}

// A damaged file goes, with the folder it leaves empty and never the inbox; and to the quarantine,
// from where it can be put back, when it is on.
func TestDeleteDamagedFromTheInbox(t *testing.T) {
	for _, keep := range []string{QUARANTINE_OFF, QUARANTINE_WEEK} {
		web, _, inbox := inboxWeb(t)
		settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.Quarantine.Keep = keep })
		folder := filepath.Join(inbox, "Download")
		path := filepath.Join(folder, "two.nsp")
		os.Remove(filepath.Join(folder, "two.nfo"))
		checkedAs(t, web, path, false)
		if file := inboxFile(t, web, "two.nsp"); file.Ready || file.Delete != "Damaged" || file.Check != INBOX_DAMAGED {
			t.Fatalf("a damaged file: %+v", file)
		}
		if page := web.inboxPage("en"); page.Quarantine != (keep != QUARANTINE_OFF) {
			t.Fatalf("where it goes is told: %+v", page)
		}
		if code, result := deleteInbox(web, "", map[bool]string{true: "true"}[keep == QUARANTINE_OFF], path); code != http.StatusOK || result["deleted"] != float64(1) {
			t.Fatalf("%q: %d %v", keep, code, result)
		}
		if exists(path) || !exists(inbox) || exists(folder) {
			t.Fatalf("%q: the file and its folder go, never the inbox", keep)
		}
		items := web.quarantine().list()
		if keep == QUARANTINE_OFF {
			if len(items) != 0 {
				t.Fatalf("deleted for good: %+v", items)
			}
			continue
		}
		if len(items) != 1 || items[0].Path != path || items[0].Reason != QUARANTINE_INBOX || !process.InsideFolder(items[0].Stored, inbox) {
			t.Fatalf("in the quarantine of the inbox: %+v", items)
		}
	}
}

// The library's copy found modified after the page was drawn: told before anything is deleted.
func TestInboxDeleteTellsWhatChanged(t *testing.T) {
	web, library, inbox := leftoversWeb(t)
	kept, path := filepath.Join(library, "My own name", "one.nsp"), filepath.Join(inbox, "one (1).nsp")
	checkedAs(t, web, kept, true, "a.nca")
	if code, _ := deleteInbox(web, "", "true", path); code != http.StatusConflict || !exists(path) {
		t.Fatalf("deleted without a word: %d", code)
	}
	if code, _ := deleteInbox(web, path, "true", path); code != http.StatusOK || exists(path) {
		t.Fatalf("told, it goes: %d", code)
	}
}

func TestInboxTellsWhatTakesThePlaceOfAModifiedFile(t *testing.T) {
	web, library, inbox := inboxWeb(t)
	path := filepath.Join(inbox, "u1.nsp")
	_, localDB := web.state.get()
	mine := leftIn(t, filepath.Join(library, "My own name"), "with mods.nsp")
	game := localDB.TitlesMap["0100000000010"]
	game.Updates[1] = db.SwitchFileInfo{ExtendedInfo: mine, Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000010800", Version: 1}}
	localDB.Skipped[mine] = db.SkippedFile{ReasonCode: db.REASON_OLD_UPDATE, ReasonText: "old update file, newer update exist locally (" + path + ")"}
	if update := inboxFile(t, web, "u1.nsp"); len(update.Replaces) != 0 || !update.Ready {
		t.Fatalf("not known to be modified: %+v", update)
	}
	// the check of the inbox looks at it too
	own, others := web.inboxChecks(localDB, inboxOf(settings.ReadSettings(web.dataFolder)))
	if len(own) != 3 || strings.Join(others, "|") != filepath.Join(library, "My own name", "one.nsp")+"|"+mine.Path() {
		t.Fatalf("what is checked: %v %v", own, others)
	}
	checkedAs(t, web, mine.Path(), true, "a.nca")
	update := inboxFile(t, web, "u1.nsp")
	if !update.Ready || len(update.Replaces) != 1 || update.Notes[0].Text != "Takes the place of a modified file" || !strings.Contains(update.Notes[0].Help, "with mods.nsp") {
		t.Fatalf("told on its row: %+v", update)
	}
	move := func(told string) int {
		return postForm(web, "/organize/inbox/move", url.Values{"path": {path}, "warned": {told}}).Code
	}
	if code := move(""); code != http.StatusConflict || !exists(path) {
		t.Fatalf("moved without a word: %d", code)
	}
	// one of the library's own stood for it already: nothing changes for it
	game.Updates[2] = db.SwitchFileInfo{ExtendedInfo: leftIn(t, filepath.Join(library, "My own name"), "u2.nsp"), Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000010800", Version: 2}}
	if update := inboxFile(t, web, "u1.nsp"); len(update.Replaces) != 0 {
		t.Fatalf("it was an older version before: %+v", update)
	}
	delete(game.Updates, 2)
	if code := move(path); code != http.StatusOK || exists(path) || !exists(mine.Path()) {
		t.Fatalf("told, it is moved, and the modified one stays: %d", code)
	}
}

// With the inbox at the top of the drive of the library, only its loose files can go, and the
// folders of the drive stay.
func TestDeleteFromAFlatInbox(t *testing.T) {
	for _, keep := range []string{QUARANTINE_OFF, QUARANTINE_WEEK} {
		web, drive, library := driveWeb(t)
		settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.Quarantine.Keep = keep })
		loose, deep, mine := leftIn(t, drive, "cut.nsp"), leftIn(t, filepath.Join(drive, "Other"), "cut.nsp"), leftIn(t, library, "cut.nsp")
		web.state.set(&db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{}}, &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{}, Skipped: map[db.ExtendedFileInfo]db.SkippedFile{
			loose: {ReasonCode: db.REASON_MALFORMED_FILE, ReasonText: "failed to read NSP [reason: unexpected EOF]", CutShort: true},
			deep:  {ReasonCode: db.REASON_MALFORMED_FILE, ReasonText: "failed to read NSP [reason: unexpected EOF]", CutShort: true},
			mine:  {ReasonCode: db.REASON_MALFORMED_FILE, ReasonText: "failed to read NSP [reason: unexpected EOF]", CutShort: true},
		}})
		for _, path := range []string{deep.Path(), mine.Path()} {
			if code, _ := deleteInbox(web, "", "true", path); code == http.StatusOK || !exists(path) {
				t.Fatalf("%s is not of the inbox", path)
			}
		}
		if code, result := deleteInbox(web, "", "true", loose.Path()); code != http.StatusOK || result["deleted"] != float64(1) || exists(loose.Path()) || !exists(library) {
			t.Fatalf("%q: %d %v", keep, code, result)
		}
		if items := web.quarantine().list(); keep != QUARANTINE_OFF && (len(items) != 1 || items[0].Path != loose.Path()) {
			t.Fatalf("it can be put back: %+v", items)
		}
	}
}

// A folder of the inbox may be a link to one out of it: its files are not deleted from there.
func TestInboxLeavesWhatALinkLeadsTo(t *testing.T) {
	web, _, inbox := inboxWeb(t)
	outside := t.TempDir()
	leftIn(t, outside, "cut.nsp")
	if err := os.Symlink(outside, filepath.Join(inbox, "link")); err != nil {
		t.Skipf("no links here: %v", err)
	}
	_, localDB := web.state.get()
	path := filepath.Join(inbox, "link", "cut.nsp")
	localDB.Skipped[db.ExtendedFileInfo{FileName: "cut.nsp", BaseFolder: filepath.Join(inbox, "link"), Size: 7}] = db.SkippedFile{ReasonCode: db.REASON_MALFORMED_FILE, ReasonText: "failed to read NSP [reason: unexpected EOF]", CutShort: true}
	if code, _ := deleteInbox(web, "", "true", path); code == http.StatusOK || !exists(path) {
		t.Fatal("deleted out of the inbox")
	}
}

// takenWeb is the library of inboxWeb with an update that waits in the inbox and that the scan keeps
// instead of the same one of the library, as the smaller one: its name is taken where it would go (#266).
func takenWeb(t *testing.T) (web *Web, mine string, waiting string) {
	web, library, inbox := inboxWeb(t)
	waiting = filepath.Join(inbox, "u1.nsp")
	name := inboxFile(t, web, "u1.nsp").NewName
	held := leftIn(t, filepath.Join(library, "My own name"), name)
	mine = held.Path()
	_, localDB := web.state.get()
	localDB.Skipped[held] = db.SkippedFile{ReasonCode: db.REASON_DUPLICATE, ReasonText: "duplicate update file (" + waiting + ")"}
	update := heldTitle{id: "0100000000010800", version: 65536}
	holdsTitles(web, mine, update)
	holdsTitles(web, waiting, update)
	web.invalidateDerived()
	return web, mine, waiting
}

// holdsTitles keeps the titles a file holds, with their versions, as if it had been read.
func holdsTitles(web *Web, path string, held ...heldTitle) {
	info, _ := os.Stat(path)
	web.titlesHeld.Store(fmt.Sprintf("%s|%d|%d", path, info.Size(), info.ModTime().UnixNano()), held)
}

func TestInboxDeletesWhatHasItsNameTaken(t *testing.T) {
	web, mine, waiting := takenWeb(t)
	// not known to be sound: told, with what to do
	file := inboxFile(t, web, "u1.nsp")
	if file.Ready || file.Delete != "" || len(file.Notes) != 1 || file.Notes[0].Text != "The library has it already, not checked" || !strings.Contains(file.Notes[0].Help, filepath.Base(mine)) {
		t.Fatalf("the library's one is not checked: %+v", file)
	}
	if page := web.inboxPage("en"); !page.UncheckedCopies {
		t.Fatal("the check of the inbox is offered, for the copy of the library")
	}
	if code, _ := deleteInbox(web, "", "true", waiting); code != http.StatusConflict || !exists(waiting) {
		t.Fatalf("deleted before the library's one was checked: %d", code)
	}
	// damaged: the one of the inbox is the good one
	checkedAs(t, web, mine, false)
	if file := inboxFile(t, web, "u1.nsp"); file.Ready || file.Delete != "" || len(file.Notes) != 1 || !strings.Contains(file.Notes[0].Help, "The copy that is kept is damaged") {
		t.Fatalf("the library's one is damaged: %+v", file)
	}
	if code, _ := deleteInbox(web, "", "true", waiting); code != http.StatusConflict || !exists(waiting) {
		t.Fatalf("deleted with the library's one damaged: %d", code)
	}
	// sound, and modified: told before it is chosen
	checkedAs(t, web, mine, true, "a.nca")
	if file := inboxFile(t, web, "u1.nsp"); file.Delete == "" || file.Caution != "The one that stays is modified: this may be the only original" {
		t.Fatalf("the library's one is modified: %+v", file)
	}
	if code, _ := deleteInbox(web, "", "true", waiting); code != http.StatusConflict || !exists(waiting) {
		t.Fatalf("deleted without a word: %d", code)
	}
	// sound
	checkedAs(t, web, mine, true)
	file = inboxFile(t, web, "u1.nsp")
	if file.Ready || file.Delete != "The library has it already, checked and sound" || file.Caution != "" || file.Notes[0].Text != "The library has it already" {
		t.Fatalf("the library's one is sound: %+v", file)
	}
	code, result := deleteInbox(web, "", "true", waiting)
	if code != http.StatusOK || result["deleted"] != float64(1) || exists(waiting) || !exists(mine) {
		t.Fatalf("it goes, and the library's one stays: %d %v", code, result)
	}
}

// What has its name taken by something else is not a copy of it.
func TestInboxKeepsWhatIsNotACopy(t *testing.T) {
	kept := func(why string, change func(web *Web, localDB *db.LocalSwitchFilesDB, mine string, waiting string)) {
		t.Helper()
		web, mine, waiting := takenWeb(t)
		checkedAs(t, web, mine, true)
		_, localDB := web.state.get()
		change(web, localDB, mine, waiting)
		web.invalidateDerived()
		if file := inboxFile(t, web, filepath.Base(waiting)); file.Delete != "" {
			t.Errorf("%s: %+v", why, file)
		}
		if code, _ := deleteInbox(web, waiting, "true", waiting); code == http.StatusOK || !exists(waiting) {
			t.Errorf("%s: deleted", why)
		}
	}
	entry := func(localDB *db.LocalSwitchFilesDB, mine string) db.ExtendedFileInfo {
		for file := range localDB.Skipped {
			if file.Path() == mine {
				return file
			}
		}
		t.Fatal("the library's one is not in the list")
		return db.ExtendedFileInfo{}
	}
	kept("a file the scan does not know as a copy", func(_ *Web, localDB *db.LocalSwitchFilesDB, mine string, _ string) {
		delete(localDB.Skipped, entry(localDB, mine))
	})
	kept("an older version with the same name", func(_ *Web, localDB *db.LocalSwitchFilesDB, mine string, waiting string) {
		localDB.Skipped[entry(localDB, mine)] = db.SkippedFile{ReasonCode: db.REASON_OLD_UPDATE, ReasonText: "old update file, newer update exist locally (" + waiting + ")"}
	})
	kept("the game as it was, or with its update", func(_ *Web, localDB *db.LocalSwitchFilesDB, mine string, waiting string) {
		localDB.Skipped[entry(localDB, mine)] = db.SkippedFile{ReasonCode: db.REASON_DUPLICATE, OtherVersion: true, ReasonText: "base file of another version (" + waiting + ")"}
	})
	kept("it holds something else too", func(web *Web, _ *db.LocalSwitchFilesDB, _ string, waiting string) {
		holdsTitles(web, waiting, heldTitle{id: "0100000000010800", version: 65536}, heldTitle{id: "0100000000011001"})
	})
	kept("the library's one is older than its name tells", func(web *Web, _ *db.LocalSwitchFilesDB, mine string, _ string) {
		holdsTitles(web, mine, heldTitle{id: "0100000000010800", version: 1})
	})
	kept("the same file by another way", func(web *Web, _ *db.LocalSwitchFilesDB, mine string, waiting string) {
		os.Remove(mine)
		if err := os.Link(waiting, mine); err != nil {
			t.Skip("no links here: ", err)
		}
		checkedAs(t, web, mine, true)
		holdsTitles(web, mine, heldTitle{id: "0100000000010800", version: 65536})
	})
}

// A smaller copy with a name of its own goes to the library, as before: nothing is taken there.
func TestInboxMovesASmallerCopyWithItsOwnName(t *testing.T) {
	web, mine, waiting := takenWeb(t)
	checkedAs(t, web, mine, true)
	_, localDB := web.state.get()
	other := filepath.Join(filepath.Dir(mine), "another name.nsp")
	if err := os.Rename(mine, other); err != nil {
		t.Fatal(err)
	}
	for file, skipped := range localDB.Skipped {
		if file.Path() == mine {
			delete(localDB.Skipped, file)
			file.FileName = filepath.Base(other)
			localDB.Skipped[file] = skipped
			break
		}
	}
	holdsTitles(web, other, heldTitle{id: "0100000000010800", version: 65536})
	web.invalidateDerived()
	if file := inboxFile(t, web, "u1.nsp"); !file.Ready || file.Delete != "" {
		t.Fatalf("it can be moved: %+v", file)
	}
	if code, _ := deleteInbox(web, waiting, "true", waiting); code != http.StatusConflict || !exists(waiting) {
		t.Fatalf("deleted while it can be moved: %d", code)
	}
}
