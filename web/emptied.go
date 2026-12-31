package web

import (
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"sync"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/notify"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// emptiedWatch keeps the folders of the library the last scan found emptied, as when their disk
// is not connected (see db.EmptiedError), and the ones the user said are empty.
type emptiedWatch struct {
	mutex    sync.Mutex
	folders  []db.EmptiedFolder
	accepted map[string]bool
	reported map[string]bool
}

// mayBeEmpty tells a folder that is found empty with nothing wrong: the inbox, which empties as
// its games go to the library, and one the user says is empty.
func (web *Web) mayBeEmpty(folder string) bool {
	if inbox := inboxFolder(settings.ReadSettings(web.dataFolder)); inbox != "" && filepath.Clean(inbox) == filepath.Clean(folder) {
		return true
	}
	web.emptied.mutex.Lock()
	defer web.emptied.mutex.Unlock()
	return web.emptied.accepted[filepath.Clean(folder)]
}

// noteScan keeps what a scan found of the emptied folders, and tells it once.
func (web *Web) noteScan(err error) {
	var emptied *db.EmptiedError
	if err != nil && !errors.As(err, &emptied) {
		return
	}
	fresh := []db.EmptiedFolder{}
	web.emptied.mutex.Lock()
	if emptied == nil {
		web.emptied.folders, web.emptied.accepted, web.emptied.reported = nil, nil, nil
	} else {
		web.emptied.folders = emptied.Folders
		if web.emptied.reported == nil {
			web.emptied.reported = map[string]bool{}
		}
		for _, folder := range emptied.Folders {
			if !web.emptied.reported[folder.Folder] {
				web.emptied.reported[folder.Folder] = true
				fresh = append(fresh, folder)
			}
		}
	}
	web.emptied.mutex.Unlock()
	if len(fresh) > 0 {
		web.notifyEmptied(fresh)
	}
}

// emptiedFolders are the folders of the library found emptied that are still in the settings.
func (web *Web) emptiedFolders() []db.EmptiedFolder {
	web.emptied.mutex.Lock()
	folders := slices.Clone(web.emptied.folders)
	web.emptied.mutex.Unlock()
	if len(folders) == 0 {
		return nil
	}
	configured := configuredFolders(settings.ReadSettings(web.dataFolder))
	return slices.DeleteFunc(folders, func(emptied db.EmptiedFolder) bool {
		return !slices.ContainsFunc(configured, func(folder string) bool { return filepath.Clean(folder) == emptied.Folder })
	})
}

const emptiedText = "It had %v files in the last scan: its disk may not be connected. The library stays as it was."

// notifyEmptied tells the configured channels of the emptied folders.
func (web *Web) notifyEmptied(folders []db.EmptiedFolder) {
	settingsObj := settings.ReadSettings(web.dataFolder)
	if !notify.Configured(settingsObj.Notifications) {
		return
	}
	lang := web.notificationLanguage(settingsObj.Language)
	items, text := []NotificationItem{}, ""
	for _, emptied := range folders {
		item := NotificationItem{Key: "emptied:" + emptied.Folder, Kind: "disk", Name: emptied.Folder, Detail: i18n.Translatef(lang, emptiedText, i18n.FormatNumber(lang, emptied.Files))}
		items = append(items, item)
		text += "• " + i18n.Translatef(lang, "%v: %v", item.Name, item.Detail) + "\n"
	}
	if err := notify.Send(settingsObj.Notifications, i18n.Translate(lang, "Switch Library Manager: a folder of the library is empty"), text, items); err != nil {
		web.sugarLogger.Warnf("Failed to send notification: %v", err)
	}
}

// handleEmptied is the answer of an administrator to a folder found emptied: it is empty, and the
// library is scanned again without its games.
func (web *Web) handleEmptied() {
	web.router.HandleFunc("/library/empty-folder", func(w http.ResponseWriter, r *http.Request) {
		folder := r.FormValue("folder")
		if !slices.ContainsFunc(web.emptiedFolders(), func(emptied db.EmptiedFolder) bool { return emptied.Folder == folder }) {
			writeGlobalError(w, http.StatusBadRequest, web.requestLanguage(r), "Invalid request")
			return
		}
		web.emptied.mutex.Lock()
		if web.emptied.accepted == nil {
			web.emptied.accepted = map[string]bool{}
		}
		web.emptied.accepted[folder] = true
		web.emptied.mutex.Unlock()
		web.Rescan(tasklog.TRIGGER_MANUAL)
		writeJSON(w, http.StatusAccepted, map[string]any{"empty": folder})
	}).Methods("POST")
}
