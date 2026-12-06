package web

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/dtrunk90/switch-library-manager-web/internal/diskfree"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
)

// Screenshots for offline use: an administrator downloads, when they choose, the screenshots of
// the games of the library into the image cache, where the pages already take them from (see
// HandleImages). Without it a screenshot is only fetched the first time a page shows it, so a
// game never opened has none without internet, or on a network that blocks the image server of
// Nintendo.

// offlineShotsPath is the path of the plan and of the start of the download.
const offlineShotsPath = "/api/screenshots/offline"

// TASK_SCREENSHOTS is the task of the download.
const TASK_SCREENSHOTS = "screenshots"

// offlineShotsPerGame is how many screenshots of each game are downloaded: the first ones, which
// the page of the game shows first.
const offlineShotsPerGame = 8

// offlineShotsMinFree is the free space the download leaves on the disk of the data folder: it
// stops before taking it.
const offlineShotsMinFree = 5 << 30

// offlineShotsGuess is the size taken for a screenshot when none is in the cache yet to measure.
const offlineShotsGuess = 250 << 10

// offlineShotsWorkers are the screenshots downloaded at once: fewer than the slots of
// fetchRemoteCover, which the pages share, so their covers do not wait for the download.
const offlineShotsWorkers = 2

// offlineShotsMaxFailures is how many screenshots in a row may fail before the download stops:
// the server does not answer, or the network blocks it.
const offlineShotsMaxFailures = 10

const (
	NOTE_SCREENSHOTS_LOW_DISK = "Stopped: less than 5 GB would be left free on the disk. The screenshots downloaded are kept."
	NOTE_SCREENSHOTS_OFFLINE  = "Stopped: the image server of Nintendo does not answer from your network. The screenshots downloaded are kept."
)

// offlineShots is the download going on, if any.
type offlineShots struct {
	mutex  sync.Mutex
	cancel context.CancelFunc
}

// OfflineShotsPlan is what the download would do, for the dialog before it starts.
type OfflineShotsPlan struct {
	// the games of the library with screenshots, and their screenshots
	Games int `json:"games"`
	Shots int `json:"shots"`
	// the screenshots already in the cache, and the ones left, of how many games
	Saved        int   `json:"saved"`
	Missing      int   `json:"missing"`
	MissingGames int   `json:"missingGames"`
	Estimate     int64 `json:"estimate"`
	// the disk of the data folder
	Free    int64 `json:"free"`
	Total   int64 `json:"total"`
	MinFree int64 `json:"minFree"`
	Running bool  `json:"running"`
	// the screenshots left to download, by their names on the image server
	names []string
}

// offlineShotsPlan counts the screenshots of the games of the library and the ones in the cache.
func (web *Web) offlineShotsPlan() OfflineShotsPlan {
	return web.offlineShotsPlanOf(web.offlineShotsRunning())
}

// offlineShotsPlanOf is offlineShotsPlan, told whether a download goes on.
func (web *Web) offlineShotsPlanOf(running bool) OfflineShotsPlan {
	plan := OfflineShotsPlan{MinFree: offlineShotsMinFree, Running: running}
	switchDB, localDB := web.state.get()
	if switchDB == nil || localDB == nil {
		return plan
	}
	folder := filepath.Join(web.dataFolder, "img")
	seen := map[string]bool{}
	var measured, sizes int64
	for id, local := range localDB.TitlesMap {
		title := switchDB.TitlesMap[id]
		if !local.BaseExist || title == nil {
			continue
		}
		names := screenshotNames(web.titleDetails(title, i18n.DEFAULT_LANGUAGE).Screenshots)
		if len(names) == 0 {
			continue
		}
		plan.Games++
		gameMissing := false
		for _, name := range names {
			if seen[name] {
				continue
			}
			seen[name] = true
			plan.Shots++
			if info, err := os.Stat(filepath.Join(folder, name)); err == nil && info.Size() > 0 {
				plan.Saved++
				measured++
				sizes += info.Size()
				continue
			}
			plan.Missing++
			plan.names = append(plan.names, name)
			gameMissing = true
		}
		if gameMissing {
			plan.MissingGames++
		}
	}
	average := int64(offlineShotsGuess)
	if measured > 0 {
		average = sizes / measured
	}
	plan.Estimate = average * int64(plan.Missing)
	if err := os.MkdirAll(folder, 0755); err == nil {
		if free, total, err := diskfree.Space(folder); err == nil {
			plan.Free, plan.Total = int64(free), int64(total)
		}
	}
	return plan
}

// screenshotNames are the names on the image server of the first screenshots of a game; the
// screenshots of other servers are left alone, as the pages show them from there.
func screenshotNames(urls []string) []string {
	names := []string{}
	for _, url := range urls {
		if name, ok := strings.CutPrefix(url, remoteCoverBase); ok && remoteCoverName.MatchString(name) {
			names = append(names, name)
			if len(names) == offlineShotsPerGame {
				break
			}
		}
	}
	return names
}

func (web *Web) offlineShotsRunning() bool {
	web.offlineShots.mutex.Lock()
	defer web.offlineShots.mutex.Unlock()
	return web.offlineShots.cancel != nil
}

var (
	errOfflineShotsRunning = errors.New("The screenshots are already being downloaded.")
	errOfflineShotsNothing = errors.New("Every screenshot is already downloaded.")
	errOfflineShotsNoRoom  = errors.New("There is not enough free space: less than 5 GB would be left on the disk.")
)

// startOfflineShots downloads the screenshots left, as a task.
func (web *Web) startOfflineShots() (OfflineShotsPlan, error) {
	if web.offlineShotsRunning() {
		return OfflineShotsPlan{}, errOfflineShotsRunning
	}
	// counted without the lock, which the plan of the dialog takes too
	plan := web.offlineShotsPlanOf(false)
	if plan.Missing == 0 {
		return plan, errOfflineShotsNothing
	}
	if plan.Total > 0 && plan.Free < offlineShotsMinFree {
		return plan, errOfflineShotsNoRoom
	}
	web.offlineShots.mutex.Lock()
	defer web.offlineShots.mutex.Unlock()
	// another start may have come while it counted
	if web.offlineShots.cancel != nil {
		return OfflineShotsPlan{}, errOfflineShotsRunning
	}
	ctx, cancel := context.WithCancel(context.Background())
	web.offlineShots.cancel = cancel
	taskId := web.taskLog().Start(TASK_SCREENSHOTS, tasklog.TRIGGER_MANUAL)
	web.backgroundWork.Add(1)
	go func() {
		defer web.backgroundWork.Add(-1)
		defer func() {
			web.offlineShots.mutex.Lock()
			web.offlineShots.cancel = nil
			web.offlineShots.mutex.Unlock()
			cancel()
		}()
		web.downloadOfflineShots(ctx, taskId, plan.names)
	}()
	return plan, nil
}

// downloadOfflineShots downloads names into the image cache, a few at a time (the slots of
// fetchRemoteCover), and ends the task: cancelled, stopped for the disk or the network, or done.
func (web *Web) downloadOfflineShots(ctx context.Context, taskId int64, names []string) {
	folder := filepath.Join(web.dataFolder, "img")
	var (
		mutex            sync.Mutex
		done, downloaded int
		failuresInARow   int
		stop             *tasklog.Note
		jobs             = make(chan string)
		workers          sync.WaitGroup
	)
	stopping := func() bool {
		mutex.Lock()
		defer mutex.Unlock()
		return stop != nil
	}
	// one slot of fetchRemoteCover less than it has, so the pages always find one free
	for w := 0; w < offlineShotsWorkers; w++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for name := range jobs {
				_, err := web.fetchRemoteCover(name)
				mutex.Lock()
				done++
				if err == nil {
					downloaded++
					failuresInARow = 0
				} else {
					failuresInARow++
					if failuresInARow >= offlineShotsMaxFailures && stop == nil {
						stop = &tasklog.Note{Text: NOTE_SCREENSHOTS_OFFLINE}
					}
				}
				web.taskLog().Progress(taskId, done, len(names), "Downloading screenshots")
				mutex.Unlock()
			}
		}()
	}
	cancelled := false
	for i, name := range names {
		if ctx.Err() != nil {
			cancelled = true
			break
		}
		if stopping() {
			break
		}
		// the disk is looked at every few screenshots, not for each one
		if i%20 == 0 {
			if free, total, err := diskfree.Space(folder); err == nil && total > 0 && int64(free) < offlineShotsMinFree {
				mutex.Lock()
				stop = &tasklog.Note{Text: NOTE_SCREENSHOTS_LOW_DISK}
				mutex.Unlock()
				break
			}
		}
		select {
		case jobs <- name:
		case <-ctx.Done():
			cancelled = true
		}
		if cancelled {
			break
		}
	}
	close(jobs)
	workers.Wait()
	// a Cancel that came once the last ones were handed out, before they were all downloaded
	if !cancelled && stop == nil && ctx.Err() != nil && done < len(names) {
		cancelled = true
	}

	web.taskLog().SetResult(taskId, 0, downloaded)
	switch {
	case cancelled:
		web.taskLog().Finish(taskId, &tasklog.Note{Text: tasklog.NOTE_COMPRESS_CANCELED})
	case stop != nil:
		web.taskLog().Warn(taskId, stop.Text, "")
		web.taskLog().Finish(taskId, nil)
	default:
		web.taskLog().Finish(taskId, nil)
	}
	web.sugarLogger.Infof("[%d screenshots downloaded for offline use]", downloaded)
}

// cancelOfflineShots stops the download going on; false when none is.
func (web *Web) cancelOfflineShots() bool {
	web.offlineShots.mutex.Lock()
	defer web.offlineShots.mutex.Unlock()
	if web.offlineShots.cancel == nil {
		return false
	}
	web.offlineShots.cancel()
	return true
}

// HandleOfflineShots adds the paths of the screenshots for offline use, all for the
// administrators: the plan (in adminOnlyPages: it tells the space of the disk of the server, and
// counting takes a while), the start and the cancel (see roleAllows).
func (web *Web) HandleOfflineShots() {
	web.router.HandleFunc(offlineShotsPath, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, web.offlineShotsPlan())
	}).Methods(http.MethodGet)
	web.router.HandleFunc(offlineShotsPath, func(w http.ResponseWriter, r *http.Request) {
		lang := web.requestLanguage(r)
		if isDemoMode() {
			writeGlobalError(w, http.StatusForbidden, lang, DEMO_DISABLED)
			return
		}
		plan, err := web.startOfflineShots()
		switch {
		case errors.Is(err, errOfflineShotsNothing):
			writeJSON(w, http.StatusOK, map[string]any{"nothing": true})
		case errors.Is(err, errOfflineShotsRunning):
			writeGlobalError(w, http.StatusConflict, lang, err.Error())
		case err != nil:
			writeGlobalError(w, http.StatusInsufficientStorage, lang, err.Error())
		default:
			writeJSON(w, http.StatusAccepted, map[string]any{"started": true, "missing": plan.Missing})
		}
	}).Methods(http.MethodPost)
	web.router.HandleFunc(offlineShotsPath+"/cancel", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"cancelled": web.cancelOfflineShots()})
	}).Methods(http.MethodPost)
}
