package process

import (
	"path/filepath"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
)

// modOps are the moves and skips of a run that concern the file path.
func modOps(ops []Operation, path string) []Operation {
	list := []Operation{}
	for _, op := range ops {
		if op.From == path && (op.Kind == OP_MOVE || op.Kind == OP_SKIP) {
			list = append(list, op)
		}
	}
	return list
}

// With the option, the ZIP of a mod goes to the folder of its game, in the mods subfolder, with
// its own name; a second run moves nothing more (#220).
func TestModsGoWithTheirGame(t *testing.T) {
	library := t.TempDir()
	local, remote := fixtureLibrary(t, library)
	mod := filepath.Join(library, "Mods", "HD Textures.zip")
	writeFixture(t, mod, "mod")
	local.Mods = []db.LibraryMod{{TitleId: "0100E95004039000", Path: mod}}
	options := organizeOptions()
	options.BaseFolder = "Base"
	options.OrganizeMods = true
	options.ModsFolder = "Mods"

	ops, err := OrganizeByFolders(library, local, remote, options, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if failed := failedOps(ops); len(failed) != 0 {
		t.Fatalf("no errors: %+v", failed)
	}
	moved := filepath.Join(library, "Test Game", "Mods", "HD Textures.zip")
	assertExists(t, moved, true)
	assertExists(t, mod, false)

	local.Mods[0].Path = moved
	again, err := OrganizeByFolders(library, local, remote, options, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := modOps(again, moved); len(got) != 0 {
		t.Fatalf("a second run leaves the mod: %+v", got)
	}
}

// Without the option, or without a folder per game, the mods stay where they are.
func TestModsStayWithoutTheOption(t *testing.T) {
	for _, perGame := range []bool{true, false} {
		library := t.TempDir()
		local, remote := fixtureLibrary(t, library)
		mod := filepath.Join(library, "HD.zip")
		writeFixture(t, mod, "mod")
		local.Mods = []db.LibraryMod{{TitleId: "0100E95004039000", Path: mod}}
		options := organizeOptions()
		options.CreateFolderPerGame = perGame
		options.OrganizeMods = !perGame
		ops, err := OrganizeByFolders(library, local, remote, options, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := modOps(ops, mod); len(got) != 0 {
			t.Fatalf("per game %v: the mod stays: %+v", perGame, got)
		}
		assertExists(t, mod, true)
	}
}

// A mod whose name is taken in the folder of its game stays where it is, and is told.
func TestModNameTakenStays(t *testing.T) {
	library := t.TempDir()
	local, remote := fixtureLibrary(t, library)
	mod := filepath.Join(library, "HD.zip")
	writeFixture(t, mod, "mod")
	writeFixture(t, filepath.Join(library, "Test Game", "HD.zip"), "another mod")
	local.Mods = []db.LibraryMod{{TitleId: "0100E95004039000", Path: mod}}
	options := organizeOptions()
	options.OrganizeMods = true

	ops, err := OrganizeByFolders(library, local, remote, options, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := modOps(ops, mod)
	if len(got) != 1 || got[0].Kind != OP_SKIP || got[0].Reason != REASON_MOD_NAME_TAKEN {
		t.Fatalf("the mod is told left: %+v", got)
	}
	assertExists(t, mod, true)
}
