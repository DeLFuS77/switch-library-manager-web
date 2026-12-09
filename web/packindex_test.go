package web

import (
	"path/filepath"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// The games of the library are looked up by path once for each library: a new library, a game
// moved by the app and a game changed in place are all found.
func TestPackGameFollowsTheLibrary(t *testing.T) {
	web := newTestWeb(t)
	folder := t.TempDir()
	game := func(name string, id string) *db.SwitchGameFiles {
		return &db.SwitchGameFiles{BaseExist: true, File: db.SwitchFileInfo{
			ExtendedInfo: db.ExtendedFileInfo{FileName: name, BaseFolder: folder},
			Metadata:     &switchfs.ContentMetaAttributes{TitleId: id}}}
	}
	web.state.set(nil, &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{"0100000000010": game("A.nsp", "0100000000010000")}})
	if local, id := web.packGame(filepath.Join(folder, "A.nsp")); local == nil || id != "0100000000010000" {
		t.Fatalf("the game at its path: %v %s", local, id)
	}
	if local, _ := web.packGame(filepath.Join(folder, "B.nsp")); local != nil {
		t.Fatalf("no game at another path: %v", local)
	}
	// the library replaced
	web.state.set(nil, &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{"0100000000020": game("B.nsp", "0100000000020000")}})
	if local, id := web.packGame(filepath.Join(folder, "B.nsp")); local == nil || id != "0100000000020000" {
		t.Fatalf("the game of the new library: %v %s", local, id)
	}
	// moved by Organize before the scan caught up: the library still has the old path
	web.moves.record([]process.Operation{{Kind: process.OP_MOVE, From: filepath.Join(folder, "B.nsp"), To: filepath.Join(folder, "Sub", "B.nsp")}})
	if local, _ := web.packGame(filepath.Join(folder, "Sub", "B.nsp")); local == nil {
		t.Fatal("the game moved is found at its new path")
	}
	// changed in place, the library not replaced
	_, current := web.state.get()
	current.TitlesMap["0100000000020"].File.ExtendedInfo.FileName = "C.nsz"
	if local, _ := web.packGame(filepath.Join(folder, "C.nsp")); local == nil {
		t.Fatal("the game changed in place is found")
	}
}

// The compressed copies are listed again when the library is replaced.
func TestDuplicateCopiesFollowTheLibrary(t *testing.T) {
	web := newTestWeb(t)
	copyOf := func(name string) map[db.ExtendedFileInfo]db.SkippedFile {
		return map[db.ExtendedFileInfo]db.SkippedFile{{FileName: name, BaseFolder: "games"}: {ReasonCode: db.REASON_DUPLICATE}}
	}
	first := &db.LocalSwitchFilesDB{Skipped: copyOf("A.nsz")}
	if copies := web.duplicateCopies(first); len(copies) != 1 || copies[filepath.Join("games", "A.nsz")].FileName != "A.nsz" {
		t.Fatalf("copies: %v", copies)
	}
	second := &db.LocalSwitchFilesDB{Skipped: copyOf("B.nsz")}
	if copies := web.duplicateCopies(second); copies[filepath.Join("games", "B.nsz")].FileName != "B.nsz" {
		t.Fatalf("copies of the new library: %v", copies)
	}
}
