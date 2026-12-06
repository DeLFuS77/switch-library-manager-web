package web

import (
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
)

// afterScan runs the background work that follows a new library: covers, thumbnails and
// the lists the pages show, so opening a page for the first time is fast.
func (web *Web) afterScan() {
	// the scan knows the compressed copies written before it started
	scanStarted := time.Unix(0, web.scanStarted.Load())
	web.forgetWritten(scanStarted)
	// and the files Organize moved before: the tasks waiting take their new paths, and the old
	// ones are forgotten, as they may hold other files by now
	web.queue().follow(web.moves.resolve)
	web.moves.forget(scanStarted)
	// files found at another path (the folder of the library changed) keep the results of their
	// checks, before a check waiting in the queue or the lists look at them
	web.keepRelocatedResults()
	// a pack or a check of the whole library waiting in the queue goes on with the new library
	web.queueAfterScan()
	// games bought since leave the wishlist
	web.forgetOwnedWishes()
	web.startCoverDownloads()
	web.afterScanWork.Add(1)
	web.backgroundWork.Add(1)
	go func() {
		defer web.backgroundWork.Add(-1)
		defer web.afterScanWork.Done()
		// a panic: what is left of this work waits for the next scan, the app goes on
		defer func() {
			if recovered := recover(); recovered != nil {
				web.crashed("The work after the scan", recovered)
			}
		}()
		// first: the lists show the dates the games were added
		web.recordHistory()
		// temporary files of tasks stopped in the middle that did not go on
		web.cleanLeftovers()
		web.warmPages()
		// the list of files the consoles are given, when installing over the network is on
		web.warmNetFiles()
		web.lookupTimesToBeat(tasklog.TRIGGER_SCAN)
		// the games without their title key, for Issues and Compress
		web.checkTitleKeys()
		// the title languages asked for while it ran
		web.addPendingTitleLanguages()
	}()
}

// keepRelocatedResults gives the files of the library the results of the checks of the same
// files at the paths they had before (see verifyStore.adoptRelocated), and saves them.
func (web *Web) keepRelocatedResults() {
	if web.stopping.Load() {
		return
	}
	paths := []string{}
	for _, file := range web.libraryFiles(verifyExtensions...) {
		paths = append(paths, file.Path)
	}
	if len(paths) == 0 {
		return
	}
	store := web.verifications()
	moved := store.adoptRelocated(paths)
	if moved == 0 {
		return
	}
	web.sugarLogger.Infof("[File check] %d results kept for files found at another path", moved)
	if err := store.save(); err != nil {
		web.sugarLogger.Warnf("Failed to save the verification results: %v", err)
	}
	web.invalidateDerived()
}

// warmPages builds the lists of the main pages in the default languages before anyone asks.
func (web *Web) warmPages() {
	if web.state.IsSynchronizing() {
		return
	}
	web.navCounts()
	web.compressedCopies()
	web.spaceContent()
	for _, lang := range web.titleLanguagesWithDefault() {
		filter := &TitleItemFilter{}
		filter.Normalize()
		web.getLibraryWithFacets(filter, lang)
		web.getMissingUpdates(filter, lang)
		web.getMissingDLC(filter, lang)
		web.getMissingGames(filter, lang)
	}
}

// titleLanguagesWithDefault are the languages pages are shown in: the default one and the
// languages in use.
func (web *Web) titleLanguagesWithDefault() []string {
	return append([]string{i18n.DEFAULT_LANGUAGE}, web.titleLanguages()...)
}

// PartialLibrary shows the games a slow scan found so far (see db.PartialLibraryReceiver).
// The scan goes on and replaces it with the whole library at the end.
func (web *Web) PartialLibrary(titles map[string]*db.SwitchGameFiles, skipped map[db.ExtendedFileInfo]db.SkippedFile, files int) {
	web.state.setPartialLibrary(&db.LocalSwitchFilesDB{TitlesMap: titles, Skipped: skipped, NumFiles: files})
}

// setPartialLibrary replaces the library while the synchronization keeps running.
func (s *WebState) setPartialLibrary(localDB *db.LocalSwitchFilesDB) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if !s.isSynchronizing {
		return
	}
	s.localDB = localDB
	s.version++
}
