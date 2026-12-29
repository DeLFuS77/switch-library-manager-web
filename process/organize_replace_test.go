package process

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
)

// replaceFixture is an inbox with a game, and a library where a modified copy has the name it takes
// there. It gives the options to move it, and what the modified one was given to discard.
func replaceFixture(t *testing.T) (library string, original string, modified string, move func(replacing Replacing, dryRun bool) []Operation) {
	t.Helper()
	library = t.TempDir()
	inbox := t.TempDir()
	local, remote := fixtureLibrary(t, inbox)
	local.TitlesMap[groupID].Updates, local.TitlesMap[groupID].Dlc = nil, nil
	original = filepath.Join(inbox, "base.nsp")
	modified = filepath.Join(library, "Test Game", "Test Game [0100E95004039000][BASE][v0].nsp")
	writeFixture(t, modified, "with mods")
	options := organizeOptions()
	options.Inbox = inbox
	return library, original, modified, func(replacing Replacing, dryRun bool) []Operation {
		t.Helper()
		ops, err := OrganizeInbox(library, []string{library}, []string{original}, local, remote, options, replacing, dryRun, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ops
	}
}

func contentsOf(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// onlyFile tells that a folder has nothing else than one file: no copy half made, nor a name of the way.
func onlyFile(t *testing.T, path string) {
	t.Helper()
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("only %s: %v", filepath.Base(path), entries)
	}
}

// A file takes the place of another one only when it was told to: the other one goes as the run
// deletes files, and then the file has its name, on the same disk or on another one (#274).
func TestAFileTakesThePlaceOfTheOneItWasTold(t *testing.T) {
	for _, across := range []bool{false, true} {
		library, original, modified, move := replaceFixture(t)
		if across {
			acrossDisks(t, nil)
		}
		kept := filepath.Join(library, "kept aside")
		reasons := []string{}
		replacing := Replacing{Files: map[string][]string{original: {modified}}, Discard: func(path string, reason string) error {
			reasons = append(reasons, path+" "+reason)
			return os.Rename(path, kept)
		}}

		ops := move(replacing, true)
		if len(ops) != 2 || ops[0].Kind != OP_DELETE || ops[0].From != modified || ops[1].Kind != OP_MOVE || ops[1].From != original || ops[1].To != modified {
			t.Fatalf("across %v: the preview tells both, in order: %+v", across, ops)
		}
		if contentsOf(t, modified) != "with mods" || contentsOf(t, original) != "base" || len(reasons) != 0 {
			t.Fatalf("across %v: a preview changes nothing", across)
		}

		ops = move(replacing, false)
		if len(failedOps(ops)) != 0 || len(ops) != 2 || ops[0].Kind != OP_DELETE || ops[1].Kind != OP_MOVE {
			t.Fatalf("across %v: %+v", across, ops)
		}
		if db.KeptBy(ops[0].Reason) != original || len(reasons) != 1 || reasons[0] != modified+" "+ops[0].Reason {
			t.Fatalf("across %v: why it goes: %v %+v", across, reasons, ops[0])
		}
		if contentsOf(t, modified) != "base" || contentsOf(t, kept) != "with mods" {
			t.Fatalf("across %v: the original has its name", across)
		}
		assertExists(t, original, false)
		onlyFile(t, modified)
		rename = renameNoReplace
	}
}

// Without being told so, or told of another file, the name is taken as always.
func TestAFileNeverTakesAnotherPlace(t *testing.T) {
	library, original, modified, move := replaceFixture(t)
	discard := func(path string, _ string) error {
		t.Fatalf("discarded %s", path)
		return nil
	}
	other := filepath.Join(library, "another.nsp")
	writeFixture(t, other, "another")
	for _, files := range []map[string][]string{nil, {original: {other}}, {other: {modified}}} {
		ops := move(Replacing{Files: files, Discard: discard}, false)
		if len(ops) != 1 || ops[0].Kind != OP_SKIP || ops[0].Reason != REASON_NAME_TAKEN_AT_DESTINATION {
			t.Fatalf("%v: %+v", files, ops)
		}
		if contentsOf(t, modified) != "with mods" || contentsOf(t, original) != "base" {
			t.Fatalf("%v: something changed", files)
		}
	}
}

// When a step cannot be done, both files stay where they were.
func TestReplacingLosesNothingWhenItFails(t *testing.T) {
	inUse := errors.New("the file is in use")
	for _, across := range []bool{false, true} {
		// the one of the library cannot go
		_, original, modified, move := replaceFixture(t)
		if across {
			acrossDisks(t, nil)
		}
		ops := move(Replacing{Files: map[string][]string{original: {modified}}, Discard: func(string, string) error { return inUse }}, false)
		if failed := failedOps(ops); len(ops) != 1 || len(failed) != 1 || failed[0].Kind != OP_MOVE || !strings.Contains(failed[0].Error, inUse.Error()) {
			t.Fatalf("across %v: %+v", across, ops)
		}
		if contentsOf(t, modified) != "with mods" || contentsOf(t, original) != "base" {
			t.Fatalf("across %v: both stay", across)
		}
		onlyFile(t, modified)
		rename = renameNoReplace
	}

	// the one of the inbox cannot be moved: nobody touches the one of the library
	_, original, modified, move := replaceFixture(t)
	t.Cleanup(func() { rename = renameNoReplace })
	rename = func(from, to string) error { return &os.LinkError{Op: "rename", Old: from, New: to, Err: inUse} }
	ops := move(Replacing{Files: map[string][]string{original: {modified}}, Discard: func(path string, _ string) error {
		t.Fatalf("discarded %s", path)
		return nil
	}}, false)
	if len(failedOps(ops)) != 1 || contentsOf(t, modified) != "with mods" || contentsOf(t, original) != "base" {
		t.Fatalf("both stay: %+v", ops)
	}
}

// The name is taken again just after the modified one went: the original goes back to the inbox, and
// what came is not written over.
func TestReplacingWhenTheNameIsTakenAgain(t *testing.T) {
	for _, across := range []bool{false, true} {
		library, original, modified, move := replaceFixture(t)
		if across {
			acrossDisks(t, nil)
		}
		kept := filepath.Join(library, "kept aside")
		ops := move(Replacing{Files: map[string][]string{original: {modified}}, Discard: func(path string, _ string) error {
			if err := os.Rename(path, kept); err != nil {
				return err
			}
			return os.WriteFile(path, []byte("came meanwhile"), 0o644)
		}}, false)
		if countKind(ops, OP_DELETE) != 1 || countKind(ops, OP_MOVE) != 0 || countKind(ops, OP_SKIP) != 1 {
			t.Fatalf("across %v: what was done is told: %+v", across, ops)
		}
		if contentsOf(t, original) != "base" || contentsOf(t, modified) != "came meanwhile" || contentsOf(t, kept) != "with mods" {
			t.Fatalf("across %v: something was lost", across)
		}
		onlyFile(t, modified)
		rename = renameNoReplace
	}
}

// A stop in the middle leaves the original with a name the scan knows, never as a leftover to clean up.
func TestTheOriginalIsNeverALeftoverOnItsWay(t *testing.T) {
	_, original, modified, move := replaceFixture(t)
	seen := ""
	move(Replacing{Files: map[string][]string{original: {modified}}, Discard: func(path string, _ string) error {
		entries, _ := os.ReadDir(filepath.Dir(path))
		for _, entry := range entries {
			if entry.Name() != filepath.Base(path) {
				seen = entry.Name()
			}
		}
		return os.Remove(path)
	}}, false)
	if seen == "" || strings.HasPrefix(seen, ".") || filepath.Ext(seen) != ".nsp" {
		t.Fatalf("its name on the way: %q", seen)
	}
	if contentsOf(t, modified) != "base" {
		t.Fatal("it arrives")
	}
}
