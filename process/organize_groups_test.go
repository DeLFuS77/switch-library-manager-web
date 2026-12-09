package process

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
)

// A run that leaves out the deletions and the empty folders deletes nothing, and one that leaves
// out the renames keeps a file with its name (#250).
func TestFileOperationsApplyOnlyTheGroupsChosen(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "Game", "a [0100000000010000][v0].nsp")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("game"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(root, "Empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}

	f := newFileOperations(false)
	f.chooseGroups([]string{GROUP_MOVE})
	if err := f.remove(db.ExtendedFileInfo{FileName: filepath.Base(file), BaseFolder: filepath.Dir(file), Size: 4}, "duplicate"); err != nil {
		t.Fatal(err)
	}
	f.deleteEmptyFolders(root, []string{root}, []string{empty})
	if err := f.move(file, filepath.Join(filepath.Dir(file), "b [0100000000010000][v0].nsp")); err != nil {
		t.Fatal(err)
	}
	if len(f.operations) != 0 {
		t.Fatalf("nothing of the groups left out: %+v", f.operations)
	}
	for _, path := range []string{file, empty} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s must stay", path)
		}
	}

	if got := MoveGroup(file, filepath.Join(root, "Other", filepath.Base(file))); got != GROUP_MOVE {
		t.Fatalf("to another folder is a move: %s", got)
	}
}
