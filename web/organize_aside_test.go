package web

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// asideLibrary is a library with a game, its update and a DLC loose in its folder, the game
// found damaged, the DLC with an NCA not signed by Nintendo and the update not checked (#248).
func asideLibrary(t *testing.T, failed bool, modified bool, quarantine settings.QuarantineOptions) (*Web, string, map[string]string) {
	t.Helper()
	web := newTestWeb(t)
	library := t.TempDir()
	paths := map[string]string{}
	file := func(key string, name string) db.ExtendedFileInfo {
		path := filepath.Join(library, name)
		writeGame(t, path)
		paths[key] = path
		return db.ExtendedFileInfo{FileName: name, BaseFolder: library, Size: 4}
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.Folder = library
		s.Quarantine = quarantine
		s.OrganizeOptions.CreateFolderPerGame = true
		s.OrganizeOptions.SetAsideFailed, s.OrganizeOptions.SetAsideModified = failed, modified
	})
	localDB := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{
		"0100000000010": {BaseExist: true,
			File:         db.SwitchFileInfo{ExtendedInfo: file("base", "Game [0100000000010000][v0].nsp"), Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000010000"}},
			Updates:      map[int]db.SwitchFileInfo{65536: {ExtendedInfo: file("update", "Game [0100000000010800][v65536].nsp"), Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000010800", Version: 65536}}},
			Dlc:          map[string]db.SwitchFileInfo{"0100000000011001": {ExtendedInfo: file("dlc", "Game DLC [0100000000011001][v0].nsp"), Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000011001"}}},
			LatestUpdate: 65536},
	}, Skipped: map[db.ExtendedFileInfo]db.SkippedFile{}}
	web.state.set(&db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{}}, localDB)

	store := web.verifications()
	info, _ := os.Stat(paths["base"])
	store.set(paths["base"], verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), OK: false, Reason: "hash mismatch", Checked: time.Now(), Checker: verifyChecker})
	info, _ = os.Stat(paths["dlc"])
	store.set(paths["dlc"], verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), OK: true, Checked: time.Now(), Checker: verifyChecker})
	store.setSignatures(paths["dlc"], info, []string{"abc.nca"})
	return web, library, paths
}

func asideOps(operations []process.Operation) map[string]process.Operation {
	result := map[string]process.Operation{}
	for _, op := range operations {
		if op.Kind == process.OP_ASIDE {
			result[op.From] = op
		}
	}
	return result
}

func movedFrom(operations []process.Operation, path string) bool {
	for _, op := range operations {
		if op.Kind == process.OP_MOVE && op.From == path {
			return true
		}
	}
	return false
}

// Off, nothing is set aside: the damaged game is organized as before.
func TestOrganizeSetsNothingAsideWhenOff(t *testing.T) {
	web, _, paths := asideLibrary(t, false, true, settings.QuarantineOptions{})
	operations, err := web.organize(ORGANIZE_ACTION_ORGANIZE, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(asideOps(operations)) != 0 || !movedFrom(operations, paths["base"]) {
		t.Fatalf("off, the damaged game moves with the others: %+v", operations)
	}
}

// The preview tells the damaged game set aside and does not move it; the update, not checked,
// and the DLC, only modified, are organized.
func TestOrganizePreviewTellsTheDamagedSetAside(t *testing.T) {
	web, _, paths := asideLibrary(t, true, false, settings.QuarantineOptions{})
	operations, err := web.organize(ORGANIZE_ACTION_ORGANIZE, true)
	if err != nil {
		t.Fatal(err)
	}
	aside := asideOps(operations)
	if len(aside) != 1 || aside[paths["base"]].Reason != NOTE_ASIDE_FAILED {
		t.Fatalf("the damaged game only: %+v", operations)
	}
	if movedFrom(operations, paths["base"]) {
		t.Fatal("a file set aside must not move")
	}
	if !movedFrom(operations, paths["update"]) || !movedFrom(operations, paths["dlc"]) {
		t.Fatalf("a file not checked and a modified one stay in the run: %+v", operations)
	}
	if _, err := os.Stat(paths["base"]); err != nil {
		t.Fatal("a preview changes nothing")
	}
}

// Organizing moves the damaged game to the quarantine, also with the quarantine off, where it
// never expires, counts for no limit and makes no room; and it can be put back.
func TestOrganizeSetsTheDamagedAsideForGood(t *testing.T) {
	web, library, paths := asideLibrary(t, true, true, settings.QuarantineOptions{LimitGB: 50, MakeRoom: true})
	operations, err := web.organize(ORGANIZE_ACTION_ORGANIZE, false)
	if err != nil {
		t.Fatal(err)
	}
	aside := asideOps(operations)
	if len(aside) != 2 || aside[paths["base"]].Reason != NOTE_ASIDE_FAILED || aside[paths["dlc"]].Reason != NOTE_ASIDE_MODIFIED {
		t.Fatalf("the damaged game and the modified DLC: %+v", operations)
	}
	if _, err := os.Stat(paths["base"]); !os.IsNotExist(err) {
		t.Fatal("the damaged game must leave its folder")
	}
	items := web.quarantine().list()
	if len(items) != 2 {
		t.Fatalf("both wait in the quarantine: %+v", items)
	}
	reasons := map[string]string{}
	for _, item := range items {
		reasons[item.Path] = item.Reason
		if filepath.Dir(filepath.Dir(item.Stored)) != filepath.Join(library, QUARANTINE_FOLDER) {
			t.Fatalf("in the hidden folder of the library: %s", item.Stored)
		}
	}
	if reasons[paths["base"]] != QUARANTINE_FAILED || reasons[paths["dlc"]] != QUARANTINE_MODIFIED {
		t.Fatalf("each with why: %+v", reasons)
	}

	// they never expire, a limit does not take them and no task makes room with them
	if gone := web.quarantine().expire(settings.QuarantineOptions{Keep: QUARANTINE_48H}, time.Now().Add(365*24*time.Hour)); gone != 0 {
		t.Fatal("a file set aside must not expire")
	}
	web.quarantine().mutex.Lock()
	web.quarantine().trim(1)
	web.quarantine().mutex.Unlock()
	if len(web.quarantine().list()) != 2 {
		t.Fatal("a file set aside counts for no limit")
	}
	web.makeRoom(library, 1<<62)
	if len(web.quarantine().list()) != 2 {
		t.Fatal("a file set aside makes no room")
	}
	if summary := web.quarantineSummary(); summary.Items[0].Expires.IsZero() == false || summary.Items[1].Expires.IsZero() == false {
		t.Fatal("a file set aside tells no date it goes")
	}

	// put back where it was
	for _, item := range web.quarantine().list() {
		if item.Path == paths["base"] {
			if _, err := web.quarantine().restore(item.Id); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := os.Stat(paths["base"]); err != nil {
		t.Fatal("the game must be back in its folder")
	}
}

// With the new files only, a damaged file that is not among them stays where it is.
func TestOrganizeNewSetsAsideOnlyTheNewFiles(t *testing.T) {
	web, _, paths := asideLibrary(t, true, false, settings.QuarantineOptions{})
	operations, err := web.organizeFiles(ORGANIZE_ACTION_NEW, []string{paths["update"]}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(asideOps(operations)) != 0 {
		t.Fatalf("the damaged game is not a new file: %+v", operations)
	}
	if _, err := os.Stat(paths["base"]); err != nil {
		t.Fatal("it must stay where it is")
	}
}

// A file changed since its check is not set aside: the result no longer stands for it.
func TestOrganizeDoesNotSetAsideAFileChangedSinceItsCheck(t *testing.T) {
	web, _, paths := asideLibrary(t, true, false, settings.QuarantineOptions{})
	if err := os.WriteFile(paths["base"], []byte("changed game"), 0o644); err != nil {
		t.Fatal(err)
	}
	operations, err := web.organize(ORGANIZE_ACTION_ORGANIZE, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(asideOps(operations)) != 0 {
		t.Fatalf("a changed file is not set aside: %+v", operations)
	}
}

// A split file goes whole, its folder with its parts, and none of its parts is organized.
func TestOrganizeSetsASplitFileAsideWhole(t *testing.T) {
	web := newTestWeb(t)
	library := t.TempDir()
	folder := filepath.Join(library, "Game [0100000000020000][v0].nsp")
	for _, part := range []string{"00", "01"} {
		writeGame(t, filepath.Join(folder, part))
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.Folder = library
		s.OrganizeOptions.CreateFolderPerGame = true
		s.OrganizeOptions.SetAsideFailed = true
	})
	localDB := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{
		"0100000000020": {BaseExist: true,
			File:    db.SwitchFileInfo{ExtendedInfo: db.ExtendedFileInfo{FileName: "00", BaseFolder: folder, Size: 8}, Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000020000"}},
			Updates: map[int]db.SwitchFileInfo{}, Dlc: map[string]db.SwitchFileInfo{}},
	}, Skipped: map[db.ExtendedFileInfo]db.SkippedFile{}}
	web.state.set(&db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{}}, localDB)
	info, _ := os.Stat(folder)
	web.verifications().set(folder, verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), OK: false, Checked: time.Now(), Checker: verifyChecker})

	operations, err := web.organize(ORGANIZE_ACTION_ORGANIZE, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(asideOps(operations)) != 1 {
		t.Fatalf("the split file, once: %+v", operations)
	}
	for _, op := range operations {
		if op.Kind == process.OP_SKIP || op.Kind == process.OP_MOVE {
			t.Fatalf("no part of it is organized: %+v", op)
		}
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatal("the folder of the parts must leave the library")
	}
	items := web.quarantine().list()
	if len(items) != 1 || items[0].Size != 8 {
		t.Fatalf("one item with the size of its parts: %+v", items)
	}
}
