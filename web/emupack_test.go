package web

import (
	"errors"
	"fmt"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"github.com/dtrunk90/switch-library-manager-web/switchfs/nup"
	"github.com/dtrunk90/switch-library-manager-web/switchfs/optimize"
)

// A game of one file has a NUP for emulators, which a pack never makes of it; the NUP holds the
// newest update and the DLC, and is named as NXPress names it.
func TestEmuPackOfAGame(t *testing.T) {
	local := ownedGame("0100000000010000")
	local.File.ExtendedInfo = db.ExtendedFileInfo{FileName: "Moon Runner [0100000000010000].nsp", BaseFolder: "/games"}
	if files := gameFiles(local); len(files) != 1 {
		t.Fatalf("a game of one file: %+v", files)
	}
	if packFiles(local) != nil {
		t.Error("a game of one file has a pack")
	}
	if name := emuPackName("Moon Runner", "0100000000010000", local, false); name != "Moon Runner [0100000000010000][v0].nup" {
		t.Errorf("name: %s", name)
	}

	update := db.SwitchFileInfo{ExtendedInfo: db.ExtendedFileInfo{FileName: "Moon Runner [0100000000010800][v131072].nsz", BaseFolder: "/games"},
		Metadata: &switchfs.ContentMetaAttributes{Version: 131072}}
	local.Updates[131072] = update
	local.LatestUpdate = 131072
	for i := 1; i <= 70; i++ {
		id := fmt.Sprintf("01000000000110%02X", i)
		local.Dlc[id] = db.SwitchFileInfo{ExtendedInfo: db.ExtendedFileInfo{FileName: id + ".nsp", BaseFolder: "/games/dlc"},
			Metadata: &switchfs.ContentMetaAttributes{Type: "DLC"}}
	}
	if sources := emuPackSources(local); len(sources) != 72 {
		t.Errorf("the game, its update and its DLC: %d files", len(sources))
	}
	if titles := emuPackTitles(local); titles != 72 {
		t.Errorf("titles: %d", titles)
	}
	if name := emuPackName("Moon Runner", "0100000000010000", local, true); name != "Moon Runner [0100000000010000][v131072].nx" {
		t.Errorf("name: %s", name)
	}

	// a game split in a folder is not read
	local.File.ExtendedInfo.IsDir = true
	if emuPackSources(local) != nil {
		t.Error("a game split in a folder")
	}
}

// A .nx leaves out the DLC without files, so the files of the game are kept then; a game in sparse
// storage without files of its own is in its update.
func TestEmptyDlcs(t *testing.T) {
	file := []nup.PackedFile{{Path: "romfs/a.bin"}}
	packages := []nup.PackedPackage{{Source: nup.Source{Kind: nup.KindBase}}, {Source: nup.Source{Kind: nup.KindUpdate}, Files: file},
		{Source: nup.Source{Kind: nup.KindAddon}, Files: file}}
	if got := emptyDlcs(packages); got != 0 {
		t.Errorf("%d DLC without files, none expected", got)
	}
	if got := emptyDlcs(append(packages, nup.PackedPackage{Source: nup.Source{Kind: nup.KindAddon}})); got != 1 {
		t.Errorf("%d DLC without files, one expected", got)
	}
}

// The notes of a NUP that failed.
func TestEmuPackNotes(t *testing.T) {
	for err, note := range map[error]string{
		errEmuPackExists:     NOTE_EMU_PACK_EXISTS,
		optimize.ErrNotBuilt: NOTE_EMU_PACK_NOT_BUILT,
		fmt.Errorf("%w: game.nsp: hash", errEmuPackDamaged):                                                               NOTE_EMU_PACK_DAMAGED,
		errors.New("this game uses sparse storage: it holds only what its update reads, so its NUP needs the update too"): NOTE_EMU_PACK_SPARSE,
		errorString(NOTE_EMU_PACK_KEYS):                                                                                   NOTE_EMU_PACK_KEYS,
		errors.New("x.cnmt.nca: prod.keys has no key_area_key_application of generation 21"):                              NOTE_EMU_PACK_OLD_KEYS,
		errors.New("something else"):                                                                                      NOTE_EMU_PACK_FAILED,
	} {
		if got := emuPackNote(err); got != note {
			t.Errorf("%v: %s", err, got)
		}
	}
	if emuFormat("nx") != EMU_FORMAT_NX || emuFormat("") != EMU_FORMAT_NUP || emuFormat("zip") != EMU_FORMAT_NUP {
		t.Error("format")
	}
}
