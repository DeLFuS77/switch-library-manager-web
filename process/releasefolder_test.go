package process

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// A folder is let go of just before it changes its name, and only then (#266): what has it open is
// told while it still has the old one.
func TestFoldersAreReleasedBeforeTheirRename(t *testing.T) {
	setup := func(t *testing.T, names ...string) (string, *fileOperations, *[]string) {
		root := t.TempDir()
		for _, name := range names {
			if err := os.MkdirAll(filepath.Join(root, name, "dlc"), 0o755); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(root, name, "dlc", "game.nsp"), []byte("data"), 0o644)
		}
		released := &[]string{}
		o := newOrganizer(root, []string{root}, nil, nil, nil, settings.OrganizeOptions{ReleaseFolder: func(folder string) {
			if _, err := os.Stat(folder); err != nil {
				t.Errorf("released once it was gone: %v", err)
			}
			*released = append(*released, folder)
		}}, false)
		return root, o.ops, released
	}
	t.Run("another name", func(t *testing.T) {
		root, ops, released := setup(t, "old")
		if err := ops.renameFolder(filepath.Join(root, "old"), filepath.Join(root, "New")); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(*released, []string{filepath.Join(root, "old")}) {
			t.Fatalf("released: %v", *released)
		}
	})
	t.Run("a preview", func(t *testing.T) {
		root, ops, released := setup(t, "old")
		ops.dryRun = true
		if err := ops.renameFolder(filepath.Join(root, "old"), filepath.Join(root, "New")); err != nil || len(*released) != 0 {
			t.Fatalf("a preview touches nothing: %v %v", err, *released)
		}
	})
	t.Run("a name taken", func(t *testing.T) {
		root, ops, released := setup(t, "old", "New")
		if err := ops.renameFolder(filepath.Join(root, "old"), filepath.Join(root, "New")); err != errFolderNameTaken || len(*released) != 0 {
			t.Fatalf("nothing is renamed: %v %v", err, *released)
		}
	})
	t.Run("only its case", func(t *testing.T) {
		if !caseInsensitive(t, t.TempDir()) {
			t.Skip("this disk tells the cases apart")
		}
		root, ops, released := setup(t, "old")
		if err := ops.renameFolder(filepath.Join(root, "old"), filepath.Join(root, "OLD")); err != nil {
			t.Fatal(err)
		}
		// Organize, by a file of it
		if err := ops.move(filepath.Join(root, "OLD", "dlc", "game.nsp"), filepath.Join(root, "Old", "dlc", "game.nsp")); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(*released, []string{filepath.Join(root, "old"), filepath.Join(root, "OLD")}) {
			t.Fatalf("released: %v", *released)
		}
	})
}
