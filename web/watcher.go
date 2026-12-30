package web

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/fsnotify/fsnotify"
)

const (
	// network shares do not report changes, so the folders are also checked regularly
	watchPollInterval = 2 * time.Minute
	// the fingerprint of the folders at the last scan of the watcher, kept between runs
	WATCH_FINGERPRINT_FILENAME = "folders.fingerprint"
)

var (
	// wait for this long without file events before checking, so a copy can finish
	watchQuietPeriod = 10 * time.Second
	// a folder must look the same twice in a row, this far apart, before it is scanned
	watchStableDelay = 3 * time.Second
)

// scanFolders returns the configured library folders, with the inbox as the last one: of a game
// that is in both, the library keeps its own file. All that is in them is the library's, to be
// walked, organized and tidied; so a flat inbox (process.Inbox), of which only its loose games
// are, is not one of them (see foldersWithInbox).
func scanFolders(s *settings.AppSettings) []string {
	folders := configuredFolders(s)
	if inbox := inboxOf(s); inbox.Folder != "" && !inbox.Flat {
		folders = append(folders, inbox.Folder)
	}
	return folders
}

// configuredFolders are the library folders of the settings, without looking at the disk.
func configuredFolders(s *settings.AppSettings) []string {
	folders := []string{}
	for _, folder := range append([]string{s.Folder}, s.ScanFolders...) {
		if folder != "" {
			folders = append(folders, folder)
		}
	}
	return folders
}

// foldersWithInbox is scanFolders with a flat inbox too: every folder a game can be in, for what
// tells them or looks at their disks, and never for what walks them or deletes in them.
func foldersWithInbox(s *settings.AppSettings) []string {
	folders := configuredFolders(s)
	if inbox := inboxFolder(s); inbox != "" {
		folders = append(folders, inbox)
	}
	return folders
}

// folderFingerprint summarizes the paths, sizes and modification times of every file in
// the folders. It changes when a file is added, removed, renamed or rewritten.
func folderFingerprint(folders []string) uint64 {
	fingerprint, _ := newDirTree().refresh(folders, nil)
	return fingerprint
}

// watchInterval is how often the folders are checked, from the settings.
func watchInterval(s *settings.AppSettings) time.Duration {
	if _, ok := allowedWatchIntervals[s.WatchIntervalMinutes]; ok && s.WatchIntervalMinutes > 0 {
		return time.Duration(s.WatchIntervalMinutes) * time.Minute
	}
	return watchPollInterval
}

// allowed values of watch_interval_minutes
var allowedWatchIntervals = map[int]struct{}{0: {}, 2: {}, 10: {}, 30: {}, 60: {}}

// changesLost is told when more changed at once than could be told: what it was is not known.
var changesLost = fsnotify.Event{}

// folderWatcher rescans the library when the files in the library folders change.
type folderWatcher struct {
	// ends run once closed; nil in the app, where it goes on until the end
	stop   chan struct{}
	web    *Web
	tree   *dirTree
	notify *folderNotifier
	// what notify tells, read all the time (see listen)
	events <-chan fsnotify.Event
	// the folders notify has open, which a task lets go of too (see release)
	watching  sync.Mutex
	watched   map[string]struct{}
	letGo     atomic.Bool
	scanned   uint64
	lastCheck uint64
	// the folders found by the last check
	dirs []string
	// the inbox when only its loose games count, "" otherwise
	flatInbox string
	// a task changed the files while the watcher waited, and the scans done by then
	waited     bool
	waitedScan uint64
	// the last time the watcher saw a task on the files running
	busySeen time.Time
	// the last scan asked for by the app that the watcher took into account, and the last change
	// the folders reported
	appScanAt time.Time
	lastEvent time.Time
}

// appScanRequest is a scan the app asked for after it changed the files (a task on files,
// Organize, a cleanup, an upload), with the scans done by then.
type appScanRequest struct {
	at    time.Time
	scans uint64
}

// noteAppScan tells the watcher that the scan about to start follows changes the app made to
// the files itself (a task on files, Organize, an upload): a task too short for the watcher to
// see it running is not scanned again a few seconds after its own scan.
func (web *Web) noteAppScan(trigger string) {
	if trigger == tasklog.TRIGGER_COMPRESS || trigger == tasklog.TRIGGER_ORGANIZE || trigger == tasklog.TRIGGER_UPLOAD {
		web.appScan.Store(&appScanRequest{at: time.Now(), scans: web.scansDone.Load()})
	}
}

// watchFoldersAgain tells the watcher that the folders of the settings changed: a file left in a new
// one is seen at once, and not after the next check of all of them.
func (web *Web) watchFoldersAgain() {
	select {
	case web.foldersChosen <- struct{}{}:
	default:
		// told already, or nobody watches
	}
}

// StartFolderWatcher watches the library folders and rescans the library when files are
// added, removed or replaced. Local folders report changes right away; every folder is
// also checked every few minutes, which covers network shares.
func (web *Web) StartFolderWatcher() {
	notify, err := newFolderNotifier()
	if err != nil {
		// polling still works
		web.sugarLogger.Warnf("File change notifications are not available, the folders are checked every %v - %v", watchPollInterval, err)
	}

	w := &folderWatcher{web: web, tree: newDirTree(), notify: notify, watched: map[string]struct{}{}}
	w.listen()
	web.watcher.Store(w)
	// the first look at the folders walks every file of the library, which takes minutes on
	// a NAS: it is done in the background, so the app opens meanwhile
	go func() {
		// the library may come from the cache of the previous run: files changed while the
		// app was stopped are picked up by the first check, as nothing counts as scanned yet
		w.lastCheck = w.fingerprint()
		// folders that did not change since the last scan of the previous run need no scan
		w.scanned = web.savedWatchFingerprint()
		w.updateWatches()
		w.run()
	}()
}

// fingerprint checks the library folders (see dirTree) and returns their fingerprint.
func (w *folderWatcher) fingerprint() uint64 {
	appSettings := settings.ReadSettings(w.web.dataFolder)
	folders := scanFolders(appSettings)
	fingerprint, dirs := w.tree.refresh(folders, appSettings.ExcludeFolders)
	w.flatInbox = ""
	if inbox := inboxOf(appSettings); inbox.Flat {
		w.flatInbox = inbox.Folder
		fingerprint ^= looseFingerprint(inbox.Folder)
		dirs = append(dirs, inbox.Folder)
	}
	w.dirs = dirs
	if w.notify != nil {
		w.notify.learn(folders, appSettings.ExcludeFolders, w.flatInbox, w.tree.leftOut)
	}
	return fingerprint
}

// foreign tells a change that is not of the library: all but the games in a flat inbox. The system
// may write there without a pause, and the watcher waits for one to scan; a folder made there is
// not to be watched either.
func (w *folderWatcher) foreign(path string) bool {
	return w.flatInbox != "" && process.Inbox{Folder: w.flatInbox, Flat: true}.HasFile(path) && !db.IsLooseGame(filepath.Base(path))
}

// news tells an event the library may have changed with.
func (w *folderWatcher) news(event fsnotify.Event) bool {
	return !w.foreign(event.Name) && !w.notify.idle(event)
}

// listen reads what notify tells from now on, whatever the watcher is doing, and keeps it for it.
// fsnotify may take no folder in or out while something it tells waits to be read: with many files
// changed during a check of the folders, the watcher waited for itself, and stopped for good.
func (w *folderWatcher) listen() {
	if w.notify == nil || w.events != nil {
		return
	}
	events := make(chan fsnotify.Event)
	w.events = events
	go func() {
		defer close(events)
		unread := []fsnotify.Event{}
		for {
			var next fsnotify.Event
			var out chan<- fsnotify.Event
			if len(unread) > 0 {
				next, out = unread[0], events
			}
			select {
			case event, ok := <-w.notify.Events:
				if !ok {
					return
				}
				// a file being copied tells the same again and again
				if last := len(unread) - 1; last < 0 || unread[last] != event {
					unread = append(unread, event)
				}
			case err, ok := <-w.notify.Errors:
				if !ok {
					return
				}
				w.web.sugarLogger.Debugf("Folder watcher error: %v", err)
			case out <- next:
				unread = unread[1:]
			case <-w.stop:
				return
			}
		}
	}()
}

func (w *folderWatcher) run() {
	interval := watchInterval(settings.ReadSettings(w.web.dataFolder))
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	quiet := time.NewTimer(time.Hour)
	quiet.Stop()
	// a check waits for the folders to be quiet
	waiting := false

	w.listen()
	events := w.events
	for {
		select {
		case event, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			if event == changesLost {
				// what counts may have changed: a check tells, which this never puts off, as what a
				// folder left out may cause again and again
				w.lastEvent = time.Now()
				if !waiting {
					waiting = true
					quiet.Reset(watchQuietPeriod)
				}
				continue
			}
			if !w.news(event) {
				continue
			}
			if !wholeTrees && event.Has(fsnotify.Create) {
				// new sub-folders are watched too
				if info, err := os.Stat(event.Name); err == nil && info.IsDir() {
					w.add(event.Name)
				}
			}
			w.lastEvent = time.Now()
			waiting = true
			quiet.Reset(watchQuietPeriod)
		case <-w.stop:
			return
		case <-w.web.foldersChosen:
			w.lastCheck = w.fingerprint()
			w.updateWatches()
		case <-quiet.C:
			waiting = false
			w.checkStable()
		case <-ticker.C:
			// the interval can be changed in the settings
			if wanted := watchInterval(settings.ReadSettings(w.web.dataFolder)); wanted != interval {
				interval = wanted
				ticker.Reset(interval)
			}
			w.checkPolled()
			w.updateWatches()
		}
	}
}

// waiting tells whether the watcher leaves the folders alone: while a task changes the
// files (a compression writes and renames them one after the other) a scan would only read
// them halfway, and the task scans the library itself when it ends. A scan done after the
// task covers what the task changed, so the watcher does not scan again.
func (w *folderWatcher) waiting() bool {
	if w.web.filesBusy() {
		if !w.waited {
			w.waited, w.waitedScan = true, w.web.scansDone.Load()
		}
		w.busySeen = time.Now()
		return true
	}
	if !w.waited {
		return w.coveredByAppScan()
	}
	// only a scan that started once the task had ended covers what it changed: one started
	// meanwhile (a synchronization asked during a long check) missed what came after it
	if w.web.scansDone.Load() > w.waitedScan && time.Unix(0, w.web.scanStarted.Load()).After(w.busySeen) {
		w.waited = false
		w.appScanSeen()
		current := w.fingerprint()
		w.lastCheck, w.scanned = current, current
		w.web.watchFingerprint.Store(current)
		w.web.saveWatchFingerprint()
		return true
	}
	if w.web.state.IsSynchronizing() {
		// the scan of the task is running
		return true
	}
	// the task did not scan: the watcher does, if the files changed
	w.waited = false
	return false
}

// coveredByAppScan tells whether the changes the watcher found are the ones of a task it did
// not see running, which the scan the app asked for at its end covers: waited for while that
// scan runs, and taken for scanned once it ended, when the folders reported no change since it
// began (the events of the task itself reach the watcher a moment late). Without notifications
// of the changes, a scan that failed or a change since, the folders are left to the watcher.
func (w *folderWatcher) coveredByAppScan() bool {
	asked := w.web.appScan.Load()
	if w.notify == nil || asked == nil || !asked.at.After(w.appScanAt) {
		return false
	}
	if w.web.state.IsSynchronizing() {
		return true
	}
	w.appScanAt = asked.at
	started := time.Unix(0, w.web.scanStarted.Load())
	if w.web.scansDone.Load() <= asked.scans || started.Before(asked.at) || w.lastEvent.After(started.Add(time.Second)) {
		return false
	}
	current := w.fingerprint()
	w.lastCheck, w.scanned = current, current
	w.web.watchFingerprint.Store(current)
	w.web.saveWatchFingerprint()
	return true
}

// appScanSeen marks the scans the app asked for so far as taken into account: a later look at
// the folders never takes their changes for those of the app.
func (w *folderWatcher) appScanSeen() {
	if asked := w.web.appScan.Load(); asked != nil && asked.at.After(w.appScanAt) {
		w.appScanAt = asked.at
	}
}

// checkStable scans the library if the folders changed and stopped changing.
func (w *folderWatcher) checkStable() {
	if !w.enabled() || w.waiting() {
		return
	}
	first := w.fingerprint()
	time.Sleep(watchStableDelay)
	second := w.fingerprint()
	w.lastCheck = second
	if first == second {
		w.scanIfChanged(second)
	}
}

// checkPolled scans the library if the folders changed since the last scan and look the
// same as at the previous check, so files still being copied are not scanned half-written.
func (w *folderWatcher) checkPolled() {
	if !w.enabled() || w.waiting() {
		return
	}
	current := w.fingerprint()
	previous := w.lastCheck
	w.lastCheck = current
	if current == previous {
		w.scanIfChanged(current)
	}
}

func (w *folderWatcher) scanIfChanged(fingerprint uint64) {
	if fingerprint == w.scanned {
		return
	}
	// walks the folders again; the metadata of unchanged files comes from the cache, so this is quick
	w.web.watchFingerprint.Store(fingerprint)
	if w.web.scanInBackground(true, tasklog.TRIGGER_WATCHER) {
		w.appScanSeen()
		w.scanned = fingerprint
		w.web.sugarLogger.Info("[Library folders changed, scanning]")
	}
	// if a synchronization is running, the next check tries again
}

func (w *folderWatcher) enabled() bool {
	return settings.ReadSettings(w.web.dataFolder).WatchFolders
}

// updateWatches follows changes of the configured folders.
func (w *folderWatcher) updateWatches() {
	if w.notify == nil {
		return
	}

	// the folders found by the last check; walking them again would read every folder
	wanted := map[string]struct{}{}
	if w.enabled() {
		for _, dir := range w.notify.toWatch(w.dirs) {
			wanted[dir] = struct{}{}
		}
	}

	w.watching.Lock()
	for path := range w.watched {
		if _, ok := wanted[path]; !ok || w.notify.lost(path) {
			w.notify.Remove(path)
			delete(w.watched, path)
		}
	}
	w.watching.Unlock()
	for path := range wanted {
		w.add(path)
	}
}

func (w *folderWatcher) add(path string) {
	w.watching.Lock()
	defer w.watching.Unlock()
	if _, ok := w.watched[path]; ok {
		return
	}
	if err := w.notify.Add(path); err != nil {
		w.web.sugarLogger.Debugf("Not watching %s: %v", path, err)
		return
	}
	w.watched[path] = struct{}{}
}

// watchReleaseWait is how long a task waits for the watcher to let go of a folder.
var watchReleaseWait = 5 * time.Second

// release lets go of a folder and of all in it, for a task about to change its name: Windows
// refuses to rename a folder while one below it is open, as each folder watched on its own is
// (#266). The folders are watched again once the task ends (see watchReleased). A task never waits
// for long: with the watcher busy the rename goes on, and fails as it did.
func (w *folderWatcher) release(folder string) {
	if w.notify == nil {
		return
	}
	w.letGo.Store(true)
	var late atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.watching.Lock()
		defer w.watching.Unlock()
		if late.Load() {
			return
		}
		for path := range w.watched {
			if process.InsideFolder(path, folder) {
				w.notify.Remove(path)
				delete(w.watched, path)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(watchReleaseWait):
		late.Store(true)
		w.web.sugarLogger.Debugf("The watcher did not let go of %s in time", folder)
	}
}

// watchReleased has the folders a task let go of watched again, with the names they have now.
func (web *Web) watchReleased() {
	if w := web.watcher.Load(); w != nil && w.letGo.Swap(false) {
		web.watchFoldersAgain()
	}
}

// savedWatchFingerprint returns the fingerprint of the folders at the last scan of the
// watcher in the previous run, or 0.
func (web *Web) savedWatchFingerprint() uint64 {
	data, err := os.ReadFile(filepath.Join(web.dataFolder, WATCH_FINGERPRINT_FILENAME))
	if err != nil {
		return 0
	}
	fingerprint, _ := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	return fingerprint
}

// saveWatchFingerprint remembers the fingerprint of the folders the watcher scanned, once
// the scan is done and saved.
func (web *Web) saveWatchFingerprint() {
	fingerprint := web.watchFingerprint.Load()
	if fingerprint == 0 {
		return
	}
	if err := os.WriteFile(filepath.Join(web.dataFolder, WATCH_FINGERPRINT_FILENAME), []byte(strconv.FormatUint(fingerprint, 10)), 0644); err != nil {
		web.sugarLogger.Debugf("The fingerprint of the folders could not be saved: %v", err)
	}
}
