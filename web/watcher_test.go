package web

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/fsnotify/fsnotify"
)

func TestFolderFingerprintChangesWithFiles(t *testing.T) {
	folder := t.TempDir()
	empty := folderFingerprint([]string{folder})

	game := filepath.Join(folder, "sub", "game [0100000000010000][v0].nsp")
	if err := os.MkdirAll(filepath.Dir(game), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(game, []byte("abc"), 0644); err != nil {
		t.Fatal(err)
	}
	added := folderFingerprint([]string{folder})
	if added == empty {
		t.Fatal("adding a file must change the fingerprint")
	}
	if again := folderFingerprint([]string{folder}); again != added {
		t.Fatal("the fingerprint must be stable while nothing changes")
	}

	// a file still being copied grows
	if err := os.WriteFile(game, []byte("abcdef"), 0644); err != nil {
		t.Fatal(err)
	}
	if grown := folderFingerprint([]string{folder}); grown == added {
		t.Fatal("a changed size must change the fingerprint")
	}

	renamed := filepath.Join(folder, "renamed.nsp")
	if err := os.Rename(game, renamed); err != nil {
		t.Fatal(err)
	}
	before := folderFingerprint([]string{folder})
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(renamed, later, later); err != nil {
		t.Fatal(err)
	}
	if folderFingerprint([]string{folder}) == before {
		t.Fatal("a replaced file must change the fingerprint")
	}

	if err := os.Remove(renamed); err != nil {
		t.Fatal(err)
	}
	if folderFingerprint([]string{folder}) != empty {
		t.Fatal("removing every file must give the fingerprint of an empty folder")
	}
}

func TestFolderFingerprintIgnoresMissingFolders(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	if folderFingerprint([]string{missing}) != folderFingerprint(nil) {
		t.Fatal("a missing folder must count as empty")
	}
}

func TestOnlyChangedFoldersAreReadAgain(t *testing.T) {
	root := t.TempDir()
	old := time.Now().Add(-time.Hour)
	for i := 0; i < 20; i++ {
		dir := filepath.Join(root, "game "+string(rune('a'+i)))
		os.MkdirAll(dir, 0755)
		file := filepath.Join(dir, "game.nsz")
		os.WriteFile(file, []byte("data"), 0644)
		os.Chtimes(file, old, old)
		os.Chtimes(dir, old, old)
	}
	os.Chtimes(root, old, old)

	tree := newDirTree()
	first, dirs := tree.refresh([]string{root}, nil)
	if tree.lastRead != 21 || len(dirs) != 21 {
		t.Fatalf("the first check reads every folder: %d read, %d found", tree.lastRead, len(dirs))
	}
	if again, _ := tree.refresh([]string{root}, nil); again != first || tree.lastRead != 0 {
		t.Fatalf("an unchanged library is not read again: %d folders read", tree.lastRead)
	}

	// a new file is noticed by reading only its folder
	added := filepath.Join(root, "game c", "update.nsp")
	os.WriteFile(added, []byte("new"), 0644)
	changed, _ := tree.refresh([]string{root}, nil)
	if changed == first || tree.lastRead != 1 {
		t.Fatalf("one folder changed: fingerprint changed %v, %d folders read", changed != first, tree.lastRead)
	}
	// while it is recent, the folder is read again, so a file being copied is seen growing
	os.WriteFile(added, []byte("new and bigger"), 0644)
	if grown, _ := tree.refresh([]string{root}, nil); grown == changed {
		t.Fatal("a file growing in a recently changed folder must change the fingerprint")
	}
}

// What changes in a folder the scan leaves out is no reason to scan: it is neither read nor
// watched.
func TestExcludedFoldersAreNotWatched(t *testing.T) {
	root := t.TempDir()
	build := filepath.Join(root, "_build", "deep")
	os.MkdirAll(build, 0755)
	os.MkdirAll(filepath.Join(root, "Game"), 0755)
	os.WriteFile(filepath.Join(root, "Game", "game.nsp"), []byte("game"), 0644)
	exclude := []string{"_build"}

	tree := newDirTree()
	before, dirs := tree.refresh([]string{root}, exclude)
	if len(dirs) != 2 {
		t.Fatalf("the library and its game folder only: %v", dirs)
	}
	os.WriteFile(filepath.Join(build, "game.nsp"), []byte("built"), 0644)
	if after, _ := tree.refresh([]string{root}, exclude); after != before {
		t.Fatal("a file in a folder left out changed the fingerprint")
	}
	if after, _ := tree.refresh([]string{root}, nil); after == before {
		t.Fatal("without the setting it counts")
	}
}

// What changes in a folder with the file .slmignore is no reason to scan either; putting the
// file in is, as the games in the folder leave the library.
func TestFoldersWithTheMarkerAreNotWatched(t *testing.T) {
	root := t.TempDir()
	tests := filepath.Join(root, "Tests")
	os.MkdirAll(filepath.Join(tests, "deep"), 0755)
	os.WriteFile(filepath.Join(tests, "a.nsp"), []byte("game"), 0644)
	tree := newDirTree()
	withGames, _ := tree.refresh([]string{root}, nil)
	os.WriteFile(filepath.Join(tests, ".slmignore"), nil, 0644)
	// the folder changed: read again at once, as a folder just changed
	before, dirs := tree.refresh([]string{root}, nil)
	if before == withGames {
		t.Fatal("putting the file in changes the fingerprint")
	}
	if len(dirs) != 2 {
		t.Fatalf("the library and the folder with the file, not the folders inside it: %v", dirs)
	}
	os.WriteFile(filepath.Join(tests, "deep", "b.nsp"), []byte("game"), 0644)
	if after, _ := tree.refresh([]string{root}, nil); after != before {
		t.Fatal("a file in a folder left out changed the fingerprint")
	}
}

func TestWatchFingerprintIsKeptBetweenRuns(t *testing.T) {
	web := newTestWeb(t)
	if web.savedWatchFingerprint() != 0 {
		t.Fatal("nothing was scanned yet")
	}
	// nothing asked: nothing saved
	web.saveWatchFingerprint()
	if web.savedWatchFingerprint() != 0 {
		t.Fatal("no fingerprint without a scan of the watcher")
	}
	web.watchFingerprint.Store(1234567890123)
	web.saveWatchFingerprint()
	if web.savedWatchFingerprint() != 1234567890123 {
		t.Fatal("the next run knows the folders were scanned")
	}

	// the folders did not change since: no scan
	w := &folderWatcher{web: web, scanned: web.savedWatchFingerprint()}
	w.scanIfChanged(1234567890123)
	if web.state.IsSynchronizing() {
		t.Fatal("unchanged folders are not scanned again after a restart")
	}
}

// While a task changes the files the watcher does not scan; a scan done after the task
// covers its changes, so the watcher does not scan them again.
func TestWatcherWaitsForTasksOnTheFiles(t *testing.T) {
	web := newTestWeb(t)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.WatchFolders = true })
	w := &folderWatcher{web: web, tree: newDirTree(), watched: map[string]struct{}{}}
	current := w.fingerprint()

	// the folders changed while a compression runs
	web.organizing.Store(true)
	w.lastCheck, w.scanned = current, current+1
	w.checkPolled()
	if web.state.IsSynchronizing() {
		t.Fatal("no scan while a task changes the files")
	}

	// a scan started while the task ran (a synchronization asked meanwhile) does not cover
	// what came after it
	web.scanStarted.Store(w.busySeen.Add(-time.Minute).UnixNano())
	web.scansDone.Add(1)
	web.organizing.Store(false)
	if w.waiting() || w.scanned == current {
		t.Fatalf("a scan started during the task does not count: %d %v", w.scanned, w.waited)
	}
	web.organizing.Store(true)
	w.waiting()

	// the task scanned the library when it ended
	web.organizing.Store(false)
	web.scanStarted.Store(time.Now().Add(time.Millisecond).UnixNano())
	web.scansDone.Add(1)
	if !w.waiting() || w.scanned != current || w.waited {
		t.Fatalf("the scan of the task counts for the watcher: %d %v", w.scanned, w.waited)
	}
	if w.waiting() {
		t.Fatal("the watcher works again")
	}

	// a task that did not scan: the watcher looks at the changes itself
	web.organizing.Store(true)
	w.waiting()
	web.organizing.Store(false)
	if w.waiting() {
		t.Fatal("the watcher scans what the task changed")
	}
}

// A task too short for the watcher to see it running is not scanned again after its own scan,
// when the folders reported no change since that scan began; a change after it, or a scan that
// did not end, leaves the folders to the watcher.
func TestWatcherLeavesTheScanOfAShortTask(t *testing.T) {
	web := newTestWeb(t)
	folder := t.TempDir()
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.WatchFolders, s.Folder = true, folder })
	notify, err := newFolderNotifier()
	if err != nil {
		t.Skip("no notifications of changes here")
	}
	defer notify.Close()
	w := &folderWatcher{web: web, tree: newDirTree(), notify: notify, watched: map[string]struct{}{}}
	w.scanned = w.fingerprint()

	// a compression wrote its file, and asked for a scan once it ended
	os.WriteFile(filepath.Join(folder, "Game [0100000000010000][v0].nsz"), []byte("game"), 0o644)
	w.lastEvent = time.Now()
	web.noteAppScan(tasklog.TRIGGER_COMPRESS)
	web.state.startSync()
	if !w.waiting() {
		t.Fatal("its scan is waited for")
	}
	web.scanStarted.Store(time.Now().UnixNano())
	web.scansDone.Add(1)
	web.state.endSync()
	if !w.waiting() || w.scanned != w.fingerprint() {
		t.Fatal("the scan of the task covers what it changed")
	}

	// a file copied in afterwards is the watcher's
	os.WriteFile(filepath.Join(folder, "Other [0100000000020000][v0].nsp"), []byte("other"), 0o644)
	w.lastEvent = time.Now()
	if w.waiting() {
		t.Fatal("a later change is scanned")
	}
	// so is a change during the scan of a task
	web.noteAppScan(tasklog.TRIGGER_ORGANIZE)
	web.scanStarted.Store(time.Now().UnixNano())
	web.scansDone.Add(1)
	w.lastEvent = time.Now().Add(2 * time.Second)
	if w.waiting() {
		t.Fatal("a change while the scan ran is scanned")
	}
	// a scan asked for something else than a change of the app is no task's
	web.noteAppScan(tasklog.TRIGGER_MANUAL)
	if asked := web.appScan.Load(); asked == nil || !asked.at.Equal(w.appScanAt) {
		t.Fatal("only the scans after the changes of the app")
	}
}

// within runs what must end soon, and tells whether it did.
func within(limit time.Duration, run func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		run()
	}()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

// Many files changing while the watcher does something else (it checks the folders, which takes
// minutes with a large library) never stop it: fsnotify may take no folder in or out until what it
// tells is read.
func TestManyChangesDoNotStopTheWatcher(t *testing.T) {
	web := newTestWeb(t)
	folder := t.TempDir()
	later := filepath.Join(folder, "later")
	os.Mkdir(later, 0o755)
	notify, err := newFolderNotifier()
	if err != nil {
		t.Skip("no notifications of changes here")
	}
	w := &folderWatcher{web: web, tree: newDirTree(), notify: notify, watched: map[string]struct{}{}, stop: make(chan struct{})}
	w.listen()
	w.add(folder)
	const files = 300
	for i := range files {
		os.WriteFile(filepath.Join(folder, strconv.Itoa(i)+".nsp"), []byte("game"), 0o644)
	}
	time.Sleep(200 * time.Millisecond)
	if !within(5*time.Second, func() { w.add(later) }) {
		t.Fatal("the watcher stopped with the changes unread")
	}
	t.Cleanup(func() {
		close(w.stop)
		notify.Close()
	})
	// and none of them is lost
	told := map[string]bool{}
	for deadline := time.After(10 * time.Second); len(told) < files; {
		select {
		case event := <-w.events:
			told[event.Name] = true
		case <-deadline:
			t.Fatalf("%d of %d files told", len(told), files)
		}
	}
}

// The folder of a game with folders in it changes its name while it is watched, which Windows
// refuses with one of them open (#266), and is watched with its new name.
func TestRenameTitleWithItsFolderWatched(t *testing.T) {
	web, library := titleFilesWeb(t)
	web.foldersChosen = make(chan struct{}, 1)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.WatchFolders = true })
	notify, err := newFolderNotifier()
	if err != nil {
		t.Skip("no notifications of changes here")
	}
	w := &folderWatcher{web: web, tree: newDirTree(), notify: notify, watched: map[string]struct{}{}, stop: make(chan struct{})}
	w.listen()
	w.fingerprint()
	w.updateWatches()
	web.watcher.Store(w)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.run()
	}()
	t.Cleanup(func() {
		close(w.stop)
		<-ended
		notify.Close()
	})
	watched := func(parts ...string) bool {
		return watches(notify, filepath.Join(append([]string{library}, parts...)...))
	}
	if !watched("sky garden", "upd") {
		t.Fatalf("not watched: %v", notify.WatchList())
	}
	rename, err := web.renameTitle("0100000000010000", true, false)
	if err != nil || rename.FolderError != "" {
		t.Fatalf("the folder keeps its name: %v %s", err, rename.FolderError)
	}
	if now := tree(t, library); now != renamedTree {
		t.Fatalf("renamed:\n%s", now)
	}
	for deadline := time.Now().Add(10 * time.Second); !watched("Sky Garden Story", "upd") || !watched("Sky Garden Story", "notes"); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("not watched again: %v", notify.WatchList())
		}
	}
	if watched("sky garden") || watched("sky garden", "upd") {
		t.Fatalf("its old name is watched: %v", notify.WatchList())
	}
	waitForBackgroundWork(web)
}

// A watcher that does not answer never holds a rename back: it goes on, and fails as it may.
func TestReleaseDoesNotWaitForAStoppedWatcher(t *testing.T) {
	defer func(wait time.Duration) { watchReleaseWait = wait }(watchReleaseWait)
	watchReleaseWait = 100 * time.Millisecond
	folder := t.TempDir()
	notify, err := newFolderNotifier()
	if err != nil {
		t.Skip("no notifications of changes here")
	}
	t.Cleanup(func() { notify.Close() })
	w := &folderWatcher{web: newTestWeb(t), tree: newDirTree(), notify: notify, watched: map[string]struct{}{}}
	below := filepath.Join(folder, "below")
	os.Mkdir(below, 0o755)
	w.add(folder)
	w.add(below)
	// nobody reads what it tells
	for i := range 300 {
		os.WriteFile(filepath.Join(folder, strconv.Itoa(i)+".nsp"), []byte("game"), 0o644)
	}
	time.Sleep(200 * time.Millisecond)
	if !within(5*time.Second, func() { w.release(folder) }) {
		t.Fatal("the rename waits for good")
	}
}

// Changes that could not be told end in a check of the folders, which they never put off: a folder
// left out may cause them without a pause.
func TestChangesLostEndInACheck(t *testing.T) {
	defer func(quiet, stable time.Duration) { watchQuietPeriod, watchStableDelay = quiet, stable }(watchQuietPeriod, watchStableDelay)
	watchQuietPeriod, watchStableDelay = 300*time.Millisecond, time.Millisecond
	web := newTestWeb(t)
	folder := t.TempDir()
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.WatchFolders, s.Folder = true, folder })
	os.WriteFile(filepath.Join(folder, "game.nsp"), []byte("game"), 0o644)
	notify, err := newFolderNotifier()
	if err != nil {
		t.Skip("no notifications of changes here")
	}
	defer notify.Close()
	events := make(chan fsnotify.Event)
	w := &folderWatcher{web: web, tree: newDirTree(), notify: notify, events: events, watched: map[string]struct{}{}, stop: make(chan struct{})}
	// scanned already: the check finds nothing new, and no scan starts
	w.scanned = w.fingerprint()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		w.run()
	}()
	for start := time.Now(); time.Since(start) < 900*time.Millisecond; time.Sleep(20 * time.Millisecond) {
		events <- changesLost
	}
	close(w.stop)
	<-ended
	if w.lastCheck != w.scanned || w.lastEvent.IsZero() {
		t.Fatal("the folders were not checked")
	}
}
