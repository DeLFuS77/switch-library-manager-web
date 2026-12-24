package web

import (
	"errors"
	"path/filepath"
	"sync"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
)

const (
	// downloaded covers are shown in batches, so pages are not rebuilt after every image
	coverBatchInterval = 15 * time.Second
	coverBatchSize     = 250
	// the covers that could not be downloaded for lack of a connection wait this long before
	// another task tries them, unless the user asks
	coverOfflineWait = 15 * time.Minute
)

// coverLoader downloads the covers of the library after a scan, in the background.
type coverLoader struct {
	mutex   sync.Mutex
	running bool
	// a scan finished while covers were being downloaded: look again when done
	again bool
	// when the downloads last found no connection, and the covers they had to download
	offlineAt time.Time
	offline   map[string]bool
}

// waitsForConnection tells whether the covers to download are the ones the last task could not
// download for lack of a connection, a moment ago: trying them again at once would only fill the
// history of the tasks with the same warning. New games bring new covers, which are tried.
func (c *coverLoader) waitsForConnection(urls []string, now time.Time) bool {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.offlineAt.IsZero() || now.Sub(c.offlineAt) >= coverOfflineWait {
		return false
	}
	for _, url := range urls {
		if !c.offline[url] {
			return false
		}
	}
	return true
}

// noteConnection keeps whether the downloads found no connection, with the covers they had.
func (c *coverLoader) noteConnection(offline bool, urls []string, now time.Time) {
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if !offline {
		c.offlineAt, c.offline = time.Time{}, nil
		return
	}
	c.offlineAt, c.offline = now, make(map[string]bool, len(urls))
	for _, url := range urls {
		c.offline[url] = true
	}
}

// coverUpdate is the icon and banner found for a game, by title ID prefix.
type coverUpdate struct {
	icon   string
	banner string
}

// coverTarget is a game waiting for a cover.
type coverTarget struct {
	prefix string
	icon   bool
}

// startCoverDownloads downloads the missing covers of the library in the background and
// shows them as they arrive. The library is usable meanwhile; covers not shown yet use the
// placeholder image.
func (web *Web) startCoverDownloads() {
	web.covers.mutex.Lock()
	if web.covers.running {
		web.covers.again = true
		web.covers.mutex.Unlock()
		return
	}
	web.covers.running = true
	web.covers.mutex.Unlock()

	go func() {
		// a panic: the task of the covers ends failed, and the next scan starts them again
		defer func() {
			if recovered := recover(); recovered != nil {
				web.finishRunning(web.crashed(tasklog.TASK_COVERS, recovered), tasklog.TASK_COVERS, tasklog.TASK_THUMBNAILS, tasklog.TASK_PICTURES)
				web.covers.mutex.Lock()
				web.covers.running, web.covers.again = false, false
				web.covers.mutex.Unlock()
			}
		}()
		for {
			web.downloadMissingCovers()
			web.covers.mutex.Lock()
			if !web.covers.again {
				web.covers.running = false
				web.covers.mutex.Unlock()
				return
			}
			web.covers.again = false
			web.covers.mutex.Unlock()
		}
	}()
}

func (web *Web) downloadMissingCovers() {
	switchDB, localDB := web.state.get()
	if switchDB == nil || localDB == nil {
		return
	}
	if !web.backgroundAllowed() {
		web.waitForBackgroundHours()
		return
	}
	// "Search covers again" tries them, connection or not
	web.background.mutex.Lock()
	forced := web.background.forced
	web.background.mutex.Unlock()
	defer web.endForcedCovers()

	// covers cached by an earlier run are shown at once, the others are downloaded
	ready := map[string]coverUpdate{}
	waiting := map[string][]coverTarget{}
	urls := []string{}
	need := func(prefix string, url string, icon bool) {
		if db.CoverCached(web.dataFolder, url) {
			update := ready[prefix]
			if icon {
				update.icon = filepath.Base(url)
			} else {
				update.banner = filepath.Base(url)
			}
			ready[prefix] = update
			return
		}
		if _, ok := waiting[url]; !ok {
			urls = append(urls, url)
		}
		waiting[url] = append(waiting[url], coverTarget{prefix: prefix, icon: icon})
	}
	// a cover that failed recently (often removed from the US store) is taken from
	// another store when one has it
	pick := func(url string, fallback string) string {
		if fallback != "" && fallback != url && (url == "" || len(db.CoversToTry(web.dataFolder, []string{url})) == 0) {
			return fallback
		}
		return url
	}
	for prefix, local := range localDB.TitlesMap {
		if !local.BaseExist {
			continue
		}
		title, ok := switchDB.TitlesMap[prefix]
		icon, banner := "", ""
		if ok {
			icon, banner = title.Attributes.IconUrl, title.Attributes.BannerUrl
		}
		// titles the US store does not sell at all may be in another store
		id := prefix + "000"
		if ok {
			id = title.Attributes.Id
		}
		if fallback, found := web.coverFallbackFor(id); found {
			icon, banner = pick(icon, fallback.IconUrl), pick(banner, fallback.BannerUrl)
		}
		// the icon read from its own file before: a scan makes the library again without it,
		// and reading every such file again after each scan took seconds and a task each time
		if local.Icon == "" && (icon == "" || !db.CoverCached(web.dataFolder, icon)) {
			if name := extractedIconName(prefix); db.CoverCached(web.dataFolder, name) {
				update := ready[prefix]
				update.icon = name
				ready[prefix] = update
				icon = ""
			}
		}
		if local.Icon == "" && icon != "" {
			need(prefix, icon, true)
		}
		if local.Banner == "" && banner != "" {
			need(prefix, banner, false)
		}
	}
	// the covers and banners of the stores of the languages in use (#218): pages take them
	// once they are in the image cache
	languageUrls, languageReady := web.languageImageUrls(switchDB, localDB)
	language := make(map[string]bool, len(languageUrls))
	for _, url := range languageUrls {
		language[url] = true
		if _, ok := waiting[url]; !ok {
			urls = append(urls, url)
		}
	}
	if languageReady {
		web.invalidateDerived()
	}
	if len(ready) > 0 {
		web.state.applyCovers(ready)
	}
	// covers that failed recently (removed from the cover server) wait a day
	urls = db.CoversToTry(web.dataFolder, urls)
	// no connection a moment ago for these very covers: what needs none is done, without a task
	if len(urls) > 0 && !forced && web.covers.waitsForConnection(urls, time.Now()) {
		urls = nil
	}
	if len(urls) == 0 {
		extracted := web.extractMissingIcons(0)
		web.saveCovers(len(ready) > 0 || extracted > 0)
		web.pregenerateThumbnails()
		web.shrinkPictures()
		return
	}
	web.sugarLogger.Infof("[Downloading %d covers in the background]", len(urls))
	taskId := web.taskLog().Start(tasklog.TASK_COVERS, tasklog.TRIGGER_SCAN)
	web.taskLog().Progress(taskId, 0, len(urls), "Downloading covers")

	var mutex sync.Mutex
	batch := map[string]coverUpdate{}
	lastFlush := time.Now()
	downloaded, languageDownloaded := 0, 0
	flush := func() {
		if len(batch) > 0 {
			web.state.applyCovers(batch)
			batch = map[string]coverUpdate{}
		}
		lastFlush = time.Now()
	}
	coversErr := db.DownloadCovers(web.dataFolder, urls,
		// a scan replaces the library: stop, and start again after it
		func() bool { return web.state.IsSynchronizing() || !web.backgroundAllowed() },
		func(url string) {
			mutex.Lock()
			defer mutex.Unlock()
			downloaded++
			web.taskLog().Progress(taskId, downloaded, len(urls), "Downloading covers")
			if language[url] {
				noteLanguageImage(url)
				languageDownloaded++
			}
			for _, target := range waiting[url] {
				update := batch[target.prefix]
				if target.icon {
					update.icon = filepath.Base(url)
				} else {
					update.banner = filepath.Base(url)
				}
				batch[target.prefix] = update
			}
			if len(batch) >= coverBatchSize || time.Since(lastFlush) >= coverBatchInterval {
				flush()
			}
		})
	mutex.Lock()
	flush()
	mutex.Unlock()
	if languageDownloaded > 0 {
		web.invalidateDerived()
	}
	web.sugarLogger.Infof("[%d covers downloaded]", downloaded)
	web.taskLog().SetResult(taskId, 0, downloaded)
	offline := errors.Is(coversErr, db.ErrNoConnection)
	web.covers.noteConnection(offline, urls, time.Now())
	if offline {
		web.sugarLogger.Warnf("The cover server does not answer, the covers left are downloaded after the next scan: %v", coversErr)
		web.taskLog().Warn(taskId, tasklog.NOTE_COVERS_OFFLINE, coversErr.Error())
	}
	if !web.backgroundAllowed() && !web.state.IsSynchronizing() {
		// the background hours ended: continue when they begin again
		web.taskLog().Warn(taskId, tasklog.NOTE_PAUSED_FOR_HOURS, "")
		web.taskLog().Finish(taskId, nil)
		web.waitForBackgroundHours()
		web.saveCovers(downloaded > 0)
		return
	}
	if web.state.IsSynchronizing() {
		// the scan that interrupted the downloads starts them again once it ends (afterScan):
		// asked again now, they would start over at once, again and again while it runs
		web.taskLog().Warn(taskId, tasklog.NOTE_PAUSED_FOR_SCAN, "")
		web.taskLog().Finish(taskId, nil)
		return
	}
	// games still without a cover take the icon stored in their files
	extracted := web.extractMissingIcons(taskId)
	web.taskLog().SetResult(taskId, 0, downloaded+extracted)
	web.taskLog().Finish(taskId, nil)
	web.saveCovers(downloaded > 0 || extracted > 0 || len(ready) > 0)
	web.pregenerateThumbnails()
	web.shrinkPictures()
}

// saveCovers stores the library with its covers for the next start.
func (web *Web) saveCovers(changed bool) {
	if !changed || web.localDbManager == nil || web.state.IsSynchronizing() {
		return
	}
	_, localDB := web.state.get()
	if localDB == nil {
		return
	}
	if err := web.localDbManager.SaveTitles(localDB.TitlesMap); err != nil {
		web.sugarLogger.Warnf("The covers could not be saved: %v", err)
	}
}

// applyCovers replaces the library with a copy that has the new covers, so pages reading
// the current one are not affected.
func (s *WebState) applyCovers(updates map[string]coverUpdate) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.localDB == nil {
		return
	}
	titles := make(map[string]*db.SwitchGameFiles, len(s.localDB.TitlesMap))
	for prefix, title := range s.localDB.TitlesMap {
		titles[prefix] = title
	}
	for prefix, update := range updates {
		title, ok := titles[prefix]
		if !ok {
			continue
		}
		changed := *title
		if update.icon != "" {
			changed.Icon = update.icon
		}
		if update.banner != "" {
			changed.Banner = update.banner
		}
		titles[prefix] = &changed
	}
	library := *s.localDB
	library.TitlesMap = titles
	s.localDB = &library
	s.version++
}

// endForcedCovers ends a run of "Search covers again", which ignores the background hours.
func (web *Web) endForcedCovers() {
	web.background.mutex.Lock()
	web.background.forced = false
	web.background.mutex.Unlock()
}
