package db

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A folder of the library found empty is a disk not mounted, not a library deleted: the scan
// fails and the library stays, until the disk is back or the user says that it is empty.
func TestEmptiedFolderKeepsTheLibrary(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	writeGames(t, first, "One [0100000000010000][v0].nsp", "Two [0100000000020000][v0].nsp")
	if err := os.WriteFile(filepath.Join(second, "Three [0100000000030000][v0].nsp"), make([]byte, 300), 0o644); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	manager, err := NewLocalSwitchDBManager(data)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	titles := &SwitchTitlesDB{TitlesMap: map[string]*SwitchTitle{}}
	scan := func(ignoreCache bool) (*LocalSwitchFilesDB, error) {
		return manager.CreateLocalSwitchFilesDB(titles, data, []string{first, second}, nil, true, ignoreCache)
	}
	games := func(want int) {
		t.Helper()
		if localDB, err := scan(true); err != nil || localDB.NumFiles != want {
			t.Fatalf("want %d files: %+v, %v", want, localDB, err)
		}
	}
	games(3)

	// the disk goes, and only what the system leaves is in its folder
	away := filepath.Join(t.TempDir(), "away")
	if err := os.Rename(first, away); err != nil {
		t.Fatal(err)
	}
	os.Mkdir(first, 0o755)
	os.WriteFile(filepath.Join(first, "desktop.ini"), nil, 0o644)
	_, err = scan(true)
	var emptied *EmptiedError
	if !errors.As(err, &emptied) || len(emptied.Folders) != 1 || emptied.Folders[0] != (EmptiedFolder{Folder: filepath.Clean(first), Files: 2}) {
		t.Fatalf("the folder of the disk is told: %v", err)
	}
	if localDB, err := scan(false); err != nil || localDB.NumFiles != 3 || len(localDB.TitlesMap) != 3 {
		t.Fatalf("the library stays: %+v, %v", localDB, err)
	}

	// and is back
	os.RemoveAll(first)
	if err := os.Rename(away, first); err != nil {
		t.Fatal(err)
	}
	games(3)

	// a folder the user says is empty, or an inbox
	os.RemoveAll(first)
	os.Mkdir(first, 0o755)
	manager.MayBeEmpty = func(folder string) bool { return folder == second }
	if _, err := scan(true); err == nil {
		t.Fatal("another folder than the one said to be empty")
	}
	manager.MayBeEmpty = func(folder string) bool { return folder == first }
	games(1)
	// said once: it has no games to lose any more
	manager.MayBeEmpty = nil
	games(1)
}

// What the app does itself leaves folders empty with nothing wrong: the games it deletes, and
// the ones Organize moves to another folder with other names.
func TestFolderEmptiedByTheApp(t *testing.T) {
	library, other := t.TempDir(), t.TempDir()
	writeGames(t, other, "One [0100000000010000][v0].nsp", "Two [0100000000020000][v0].nsp", filepath.Join("Split [0100000000030000][v0].nsp", "00"))
	data := t.TempDir()
	manager, err := NewLocalSwitchDBManager(data)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	scan := func() (*LocalSwitchFilesDB, error) {
		return manager.CreateLocalSwitchFilesDB(&SwitchTitlesDB{TitlesMap: map[string]*SwitchTitle{}}, data, []string{library, other}, nil, true, true)
	}
	if _, err := scan(); err != nil {
		t.Fatal(err)
	}
	split := filepath.Join(other, "Split [0100000000030000][v0].nsp")
	if err := errors.Join(os.Rename(filepath.Join(other, "One [0100000000010000][v0].nsp"), filepath.Join(library, "The First Game.nsp")),
		os.Remove(filepath.Join(other, "Two [0100000000020000][v0].nsp")), os.RemoveAll(split)); err != nil {
		t.Fatal(err)
	}
	var emptied *EmptiedError
	if _, err := scan(); !errors.As(err, &emptied) || emptied.Folders[0].Files != 2 {
		t.Fatalf("the two files deleted by something else: %v", err)
	}
	manager.NoteRemoved(split)
	if _, err := scan(); !errors.As(err, &emptied) || emptied.Folders[0].Files != 1 {
		t.Fatalf("the one deleted by something else: %v", err)
	}
	manager.NoteRemoved(filepath.Join(other, "Two [0100000000020000][v0].nsp"))
	if localDB, err := scan(); err != nil || localDB.NumFiles != 1 {
		t.Fatalf("all of them moved or deleted by the app: %+v, %v", localDB, err)
	}
	if left := manager.removed.list(); len(left) > 0 {
		t.Fatalf("what the scan saw is forgotten: %v", left)
	}
}
