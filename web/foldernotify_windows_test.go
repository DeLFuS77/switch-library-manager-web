package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/windows"
)

// watches tells whether what changes in a folder is told.
func watches(n *folderNotifier, folder string) bool {
	if !isFolder(folder) {
		return false
	}
	n.mutex.Lock()
	defer n.mutex.Unlock()
	for _, tree := range n.trees {
		inside := process.PathKey(folder) == process.PathKey(tree.path) || tree.deep && process.InsideFolder(folder, tree.path)
		if inside && !tree.over() && n.counted.Load().counts(filepath.Join(folder, "game.nsp"), tree.deep) {
			return true
		}
	}
	return false
}

// openWatcher is the watcher of the folders of the settings, that tells what changes in them but
// does nothing about it.
func openWatcher(t *testing.T, web *Web) *folderWatcher {
	t.Helper()
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.WatchFolders = true })
	notify, err := newFolderNotifier()
	if err != nil {
		t.Fatal(err)
	}
	w := &folderWatcher{web: web, tree: newDirTree(), notify: notify, watched: map[string]struct{}{}, stop: make(chan struct{})}
	w.listen()
	w.fingerprint()
	w.updateWatches()
	t.Cleanup(func() {
		close(w.stop)
		if err := notify.Close(); err != nil {
			t.Error(err)
		}
	})
	return w
}

// toldUntil are the news of the watcher until a file is made, by their paths below a folder; the
// file is made in the folder, and is the last thing told.
func toldUntil(t *testing.T, w *folderWatcher, folder string) []string {
	t.Helper()
	last := filepath.Join(folder, "last "+strconv.FormatInt(time.Now().UnixNano(), 10)+".nsp")
	writeAt(t, last)
	told := []string{}
	for deadline := time.After(10 * time.Second); ; {
		select {
		case event := <-w.events:
			if event != changesLost && !w.news(event) {
				continue
			}
			if event.Name == last {
				return told
			}
			name, err := filepath.Rel(folder, event.Name)
			if err != nil {
				name = "?" + event.Name
			}
			// (the last file of the time before is told as written too)
			if !slices.Contains(told, name) && !strings.HasPrefix(name, "last ") {
				told = append(told, name)
			}
		case <-deadline:
			t.Fatalf("the last file is not told, only %v", told)
		}
	}
}

func writeAt(t *testing.T, parts ...string) {
	t.Helper()
	path := filepath.Join(parts...)
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte("game"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// libraryWeb is an app with one library folder, with these files in it.
func libraryWeb(t *testing.T, files ...string) (*Web, string) {
	t.Helper()
	web, library := newTestWeb(t), t.TempDir()
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.Folder = library })
	for _, file := range files {
		writeAt(t, library, file)
	}
	return web, library
}

// The Explorer, or any other program, gives another name to the folder of a game with folders in it
// while the library is watched: nothing tells the watcher to let go of it, as the app does before
// it renames one itself. What changes later in those folders is told with the new name.
func TestAnotherProgramRenamesAFolderWatched(t *testing.T) {
	web, library := titleFilesWeb(t)
	w := openWatcher(t, web)
	if err := os.Rename(filepath.Join(library, "sky garden"), filepath.Join(library, "Another name")); err != nil {
		t.Fatalf("the folder cannot be renamed while it is watched: %v", err)
	}
	if told := toldUntil(t, w, library); !slices.Contains(told, "sky garden") || !slices.Contains(told, "Another name") {
		t.Fatalf("told: %v", told)
	}
	file := filepath.Join("Another name", "upd", "new.nsp")
	writeAt(t, library, file)
	if told := toldUntil(t, w, library); !slices.Equal(told, []string{file}) {
		t.Fatalf("told: %v", told)
	}
	// so are deleted
	if err := os.RemoveAll(filepath.Join(library, "Another name")); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(library, "Another name")) {
		t.Fatal("the folder is still there")
	}
}

// Folders made one in another, or moved in with folders in them, are watched at once: a file copied
// to the last one puts the check off until it is whole.
func TestFoldersMadeAreWatchedAtOnce(t *testing.T) {
	web, library := libraryWeb(t, "Game/game.nsp")
	w := openWatcher(t, web)
	outside := filepath.Join(filepath.Dir(library), "moved")
	writeAt(t, outside, "deep", "deeper", "a.nsp")
	if err := os.Rename(outside, filepath.Join(library, "moved")); err != nil {
		t.Fatal(err)
	}
	toldUntil(t, w, library)
	writeAt(t, library, "moved", "deep", "deeper", "b.nsp")
	writeAt(t, library, "New", "one", "two", "c.nsp")
	told := toldUntil(t, w, library)
	for _, name := range []string{`moved\deep\deeper\b.nsp`, `New\one\two\c.nsp`} {
		if !slices.Contains(told, name) {
			t.Errorf("%s is not told: %v", name, told)
		}
	}
	// a file that grows is told again and again
	file, err := os.OpenFile(filepath.Join(library, "moved", "deep", "deeper", "b.nsp"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	file.WriteString("more")
	file.Close()
	if told := toldUntil(t, w, library); !slices.Equal(told, []string{`moved\deep\deeper\b.nsp`}) {
		t.Fatalf("a file that grows: %v", told)
	}
}

// What changes in the folders left out never wakes the watcher, nor puts a check off, though it
// comes through the handle of the library: not even as the folder it is in, which Windows tells as
// written.
func TestWhatIsLeftOutIsNotTold(t *testing.T) {
	quarantine := db.QUARANTINE_FOLDER
	web, library := libraryWeb(t, "Game/game.nsp", "Game/_build/deep/a.nsp", "_build/a.nsp", "Tests/a.nsp", "Tests/.slmignore",
		"Tests/deep/a.nsp", quarantine+"/1/a.nsp", "_build/chosen/_build/a.nsp", "_build/chosen/a.nsp")
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.ExcludeFolders, s.ScanFolders = []string{"_build"}, []string{filepath.Join(library, "_build", "chosen")}
	})
	w := openWatcher(t, web)
	if open := w.notify.WatchList(); !slices.Equal(open, []string{library}) {
		t.Fatalf("one folder has all of them: %v", open)
	}
	for _, name := range []string{"_build/new.nsp", "_build/new/deep/new.nsp", "Game/_build/new.nsp", "Game/_build/deep/new.nsp",
		"Tests/new.nsp", "Tests/deep/new.nsp", "Tests/deep/new/new.nsp", quarantine + "/1/new.nsp", quarantine + "/2/new.nsp",
		"_build/chosen/_build/new.nsp", "_build/chosen/_build/deep/new.nsp"} {
		writeAt(t, library, name)
	}
	for _, name := range []string{"_build/a.nsp", "Game/_build", "Tests/deep", quarantine} {
		if err := os.RemoveAll(filepath.Join(library, name)); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(library, "Game", "_build again"), 0o755)
	if told := toldUntil(t, w, library); len(told) != 0 {
		t.Fatalf("told: %v", told)
	}
	// what counts is told among them: a folder chosen in one left out, and the file that brings
	// a folder back
	writeAt(t, library, "_build", "chosen", "new.nsp")
	writeAt(t, library, "Game", "rebuild_build.nsp")
	os.Remove(filepath.Join(library, "Tests", ".slmignore"))
	if told := toldUntil(t, w, library); !slices.Equal(told, []string{`_build\chosen\new.nsp`, `Game\rebuild_build.nsp`, `Tests\.slmignore`}) {
		t.Fatalf("told: %v", told)
	}
	// after a check the folder is as any other
	w.fingerprint()
	writeAt(t, library, "Tests", "deep", "new.nsp")
	if told := toldUntil(t, w, library); !slices.Contains(told, `Tests\deep\new.nsp`) {
		t.Fatalf("told: %v", told)
	}
}

// Of a flat inbox at the top of a drive only its loose games are told: neither what the system
// writes there, nor anything of the folders of the drive but the library.
func TestOnlyTheGamesOfAFlatInboxAreTold(t *testing.T) {
	web, drive, library := driveWeb(t)
	w := openWatcher(t, web)
	if open := w.notify.WatchList(); len(open) != 2 || !slices.Contains(open, drive) || !slices.Contains(open, library) {
		t.Fatalf("the drive and the library: %v", open)
	}
	for _, name := range []string{"pagefile.sys", "new.log", "Other/new.nsp", "Downloads/deep/new.nsp"} {
		writeAt(t, drive, name)
	}
	os.RemoveAll(filepath.Join(drive, "Empty"))
	if told := toldUntil(t, w, drive); len(told) != 0 {
		t.Fatalf("told: %v", told)
	}
	writeAt(t, drive, "new.nsp")
	// the library has its own handle, so nothing tells which comes first
	writeAt(t, library, "first", "new.nsp")
	time.Sleep(200 * time.Millisecond)
	told := toldUntil(t, w, drive)
	slices.Sort(told)
	if !slices.Equal(told, []string{`Games\first\new.nsp`, "new.nsp"}) {
		t.Fatalf("told: %v", told)
	}
	// chosen as a folder of the library, it counts with all in it
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.Folder, s.InboxFolder = drive, "" })
	w.fingerprint()
	w.updateWatches()
	writeAt(t, drive, "Other", "newer.nsp")
	if told := toldUntil(t, w, drive); !slices.Equal(told, []string{`Other\newer.nsp`}) {
		t.Fatalf("told: %v", told)
	}
}

// A folder chosen inside another one is not opened, or the folders between them could not be
// renamed; behind a link nothing else tells of it.
func TestFoldersChosenInsideOthers(t *testing.T) {
	web, library := libraryWeb(t, "Game/upd/a.nsp")
	elsewhere := t.TempDir()
	writeAt(t, elsewhere, "deep", "a.nsp")
	link := filepath.Join(library, "link")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, elsewhere).CombinedOutput(); err != nil {
		t.Skipf("no junction: %v %s", err, output)
	}
	inside, behind := filepath.Join(library, "Game", "UPD"), filepath.Join(link, "deep")
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.ScanFolders = []string{inside, behind, library} })
	w := openWatcher(t, web)
	if open := w.notify.WatchList(); len(open) != 2 || !slices.Contains(open, library) || !slices.Contains(open, behind) {
		t.Fatalf("open: %v", open)
	}
	writeAt(t, library, "Game", "upd", "new.nsp")
	writeAt(t, behind, "new.nsp")
	time.Sleep(200 * time.Millisecond)
	told := toldUntil(t, w, library)
	slices.Sort(told)
	if !slices.Equal(told, []string{`Game\upd\new.nsp`, `link\deep\new.nsp`}) {
		t.Fatalf("told: %v", told)
	}
	if err := os.Rename(filepath.Join(library, "Game"), filepath.Join(library, "Other")); err != nil {
		t.Fatal(err)
	}
	// the app lets go of a folder that is open on its own
	w.release(link)
	if open := w.notify.WatchList(); !slices.Equal(open, []string{library}) {
		t.Fatalf("open: %v", open)
	}
}

// A folder of the library that goes away is opened again once it is back, whatever became of it:
// deleted, renamed with another one in its place, or with its disk unplugged and plugged in again
// between two checks.
func TestAFolderThatComesBackIsWatchedAgain(t *testing.T) {
	check := func(w *folderWatcher) {
		w.fingerprint()
		w.updateWatches()
	}
	toldAgain := func(t *testing.T, w *folderWatcher, library string) {
		t.Helper()
		writeAt(t, library, "Game", "deep", "new.nsp")
		if told := toldUntil(t, w, library); !slices.Contains(told, `Game\deep\new.nsp`) {
			t.Fatalf("told: %v", told)
		}
	}
	t.Run("deleted", func(t *testing.T) {
		web, library := libraryWeb(t, "Game/deep/a.nsp")
		w := openWatcher(t, web)
		if err := os.RemoveAll(library); err != nil {
			t.Fatal(err)
		}
		for deadline := time.After(10 * time.Second); ; {
			select {
			case event := <-w.events:
				if event.Name != library {
					continue
				}
				if event.Op != fsnotify.Remove || !w.news(event) {
					t.Fatalf("told: %v", event)
				}
			case <-deadline:
				t.Fatal("not told")
			}
			break
		}
		if exists(library) {
			t.Fatal("the folder is still there")
		}
		check(w)
		if open := w.notify.WatchList(); len(open) != 0 || len(w.watched) != 0 {
			t.Fatalf("open: %v %v", open, w.watched)
		}
		os.MkdirAll(library, 0o755)
		check(w)
		toldAgain(t, w, library)
	})
	t.Run("replaced", func(t *testing.T) {
		web, library := libraryWeb(t, "Game/deep/a.nsp")
		w := openWatcher(t, web)
		before := w.notify.trees[library]
		check(w)
		if w.notify.trees[library] != before {
			t.Fatal("the same folder is not opened again")
		}
		if err := os.Rename(library, library+" old"); err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(library, 0o755)
		check(w)
		writeAt(t, library+" old", "Game", "not here.nsp")
		toldAgain(t, w, library)
		if err := os.RemoveAll(library + " old"); err != nil || !before.over() {
			t.Fatalf("the other one is still open: %v", err)
		}
	})
	t.Run("lost", func(t *testing.T) {
		web, library := libraryWeb(t, "Game/deep/a.nsp")
		w := openWatcher(t, web)
		tree := w.notify.trees[library]
		// what is asked of a disk ends with an error when it goes away
		if err := windows.CancelIoEx(tree.handle, nil); err != nil {
			t.Fatal(err)
		}
		if err := tree.wait(time.After(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if open := w.notify.WatchList(); len(open) != 0 {
			t.Fatalf("open: %v", open)
		}
		check(w)
		toldAgain(t, w, library)
	})
}

// With nobody to read what it tells, the notifier still opens and closes folders, and ends.
func TestFoldersComeAndGoWithTheEventsUnread(t *testing.T) {
	folder, later := t.TempDir(), t.TempDir()
	notify, err := newFolderNotifier()
	if err != nil {
		t.Fatal(err)
	}
	if err := notify.Add(folder); err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		writeAt(t, folder, strconv.Itoa(i)+".nsp")
	}
	if !within(5*time.Second, func() {
		for range 50 {
			if err := notify.Add(later); err != nil {
				t.Error(err)
			}
			writeAt(t, later, "a.nsp")
			if err := notify.Remove(later); err != nil {
				t.Error(err)
			}
		}
		if err := notify.Remove(folder); err != nil {
			t.Error(err)
		}
		if err := notify.Add(folder); err != nil {
			t.Error(err)
		}
		writeAt(t, folder, "again.nsp")
		if err := notify.Close(); err != nil {
			t.Error(err)
		}
	}) {
		t.Fatal("the notifier stopped with the changes unread")
	}
	if open := notify.WatchList(); len(open) != 0 {
		t.Fatalf("open: %v", open)
	}
}

// More changes than Windows keeps are told as lost, even when none of them counts, and the folder
// goes on being watched.
func TestTooManyChangesAreTold(t *testing.T) {
	web, library := libraryWeb(t, "Game/game.nsp", "_build/a.nsp")
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.ExcludeFolders = []string{"_build"} })
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.WatchFolders = true })
	notify, err := newFolderNotifier()
	if err != nil {
		t.Fatal(err)
	}
	w := &folderWatcher{web: web, tree: newDirTree(), notify: notify, watched: map[string]struct{}{}, stop: make(chan struct{})}
	w.fingerprint()
	w.updateWatches()
	t.Cleanup(func() {
		close(w.stop)
		notify.Close()
	})
	// nobody reads the first one, so the reader waits with it, and Windows keeps the others
	writeAt(t, library, "Game", "first.nsp")
	time.Sleep(200 * time.Millisecond)
	for i := range 1500 {
		writeAt(t, library, "_build", "a file with quite a long name, as many of them have "+strconv.Itoa(i)+".nsp")
	}
	w.listen()
	if told := toldUntil(t, w, library); !slices.Contains(told, "?") {
		t.Fatalf("not told: %v", told)
	}
	if told := toldUntil(t, w, library); len(told) != 0 {
		t.Fatalf("told: %v", told)
	}
}
