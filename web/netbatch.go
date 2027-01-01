package web

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"github.com/gorilla/mux"
)

// Several games of the library sent to a console at once, from the selection of the Library.
//
//   - GET /api/install/consoles/{id}/games?ids=…&dlc=true tells what the console lacks of each
//     game chosen (the game, its newest update, its DLC), with the sizes, and the room left on it:
//     what is seen before anything is sent.
//   - POST /api/install/consoles/{id}/games with {"titleIds": […], "dlc": true} sends that, as
//     Send to console does: NXDock lists it all with its size and asks once.
//
// Both count with netBatchOf, so what is sent is what was shown.

// netBatchMax is how many games go at once at most: a page of the Library has 96.
const netBatchMax = 200

// netBatchGame is a game chosen, and the files of it the console lacks.
type netBatchGame struct {
	TitleId string `json:"titleId"`
	Name    string `json:"name"`
	// something of it is on the console already
	Installed bool            `json:"installed"`
	Files     []netUpdateFile `json:"files"`
	Size      int64           `json:"size"`
	// files of it already wait for the console: they are not sent twice
	Waiting int `json:"waiting"`
	// the firmware it needs, when the console told an older one
	NeedsFirmware string `json:"needsFirmware,omitempty"`
}

// netBatch is what a console lacks of the games chosen.
type netBatch struct {
	Console string `json:"console"`
	// the console told what is installed on it: if not, everything chosen goes
	Known  bool             `json:"known"`
	System *netConsoleFacts `json:"system,omitempty"`
	Games  []netBatchGame   `json:"games"`
	Files  int              `json:"files"`
	Size   int64            `json:"size"`
	// some of the files are compressed: they take more room once installed
	Compressed bool `json:"compressed"`
	// how many files may still wait for the console (netPushMax in all)
	Room int `json:"room"`
}

// waitingFiles are the files that wait for a console, by their id.
func (q *netPushQueue) waitingFiles(key string) map[string]bool {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	files := map[string]bool{}
	for _, push := range q.pending[key] {
		if push.item.Action == "" {
			files[push.fileId] = true
		}
	}
	return files
}

// netBatchOf is what the console lacks of the games of prefixes, in their order: the game when it
// is not installed, its newest update when it is newer than what the console has (or than the game
// that goes with it) and, with dlc, the DLC it lacks. A nil inventory is a console that told
// nothing: it lacks everything.
func netBatchOf(inventory *netInventory, kept []netFile, waiting map[string]bool, prefixes []string, dlc bool) []netBatchGame {
	type onConsole struct {
		game    bool
		version int
		dlc     map[string]bool
	}
	installed := map[string]*onConsole{}
	if inventory != nil {
		for _, item := range inventory.Items {
			prefix := netGamePrefix(item.TitleId)
			if prefix == "" {
				continue
			}
			has := installed[prefix]
			if has == nil {
				has = &onConsole{dlc: map[string]bool{}}
				installed[prefix] = has
			}
			if item.Type == "dlc" {
				has.dlc[item.TitleId] = true
				continue
			}
			has.game = has.game || item.Type == "game"
			has.version = max(has.version, item.Version)
		}
	}
	type inLibrary struct {
		name         string
		game, update *netFile
		dlc          []netFile
	}
	library := map[string]*inLibrary{}
	for _, prefix := range prefixes {
		library[prefix] = &inLibrary{}
	}
	for i := range kept {
		file := &kept[i]
		entry := library[file.gameKey]
		if entry == nil {
			continue
		}
		if entry.name == "" {
			entry.name = file.game
		}
		switch file.kind {
		case netFolderGames:
			if entry.game == nil || file.version > entry.game.version {
				entry.game = file
			}
		case netFolderUpdates:
			if entry.update == nil || file.version > entry.update.version {
				entry.update = file
			}
		case netFolderDlc:
			entry.dlc = append(entry.dlc, *file)
		}
	}
	games := make([]netBatchGame, 0, len(prefixes))
	for _, prefix := range prefixes {
		entry, has := library[prefix], installed[prefix]
		if has == nil {
			has = &onConsole{}
		}
		game := netBatchGame{TitleId: strings.ToUpper(prefix) + "000", Name: entry.name, Installed: has.game, Files: []netUpdateFile{}}
		firmware := 0
		add := func(file netFile) {
			if waiting[file.id] {
				game.Waiting++
				return
			}
			game.Files = append(game.Files, netUpdateFileOf(file))
			game.Size += file.size
			// a DLC tells the version of its game it needs there, not a firmware
			if file.kind != netFolderDlc {
				firmware = max(firmware, file.requiredSystem)
			}
		}
		// an update or a DLC without its game, neither there nor here, is of no use
		useful := has.game || entry.game != nil || inventory == nil
		version := has.version
		if !has.game && entry.game != nil {
			add(*entry.game)
			// a file of the game with its update inside brings that one
			version = max(version, entry.game.version)
		}
		if useful && entry.update != nil && entry.update.version > version {
			add(*entry.update)
		}
		if useful && dlc {
			sort.SliceStable(entry.dlc, func(i, j int) bool { return netPushName(entry.dlc[i]) < netPushName(entry.dlc[j]) })
			for _, file := range entry.dlc {
				if !has.dlc[file.titleId] {
					add(file)
				}
			}
		}
		if inventory != nil && inventory.System != nil && firmware > 0 {
			if told, ok := parseFirmware(inventory.System.Firmware); ok && firmware > told {
				game.NeedsFirmware = firmwareVersion(firmware)
			}
		}
		games = append(games, game)
	}
	return games
}

// netBatchFor is netBatchOf for a console, with its room, and the files of the library by id.
func (web *Web) netBatchFor(console KeyRow, options settings.NetInstallOptions, titleIds []string, dlc bool) (netBatch, map[string]netFile) {
	kept, byId := web.netFilesKept(options)
	inventory, known := web.readNetInventory(console.ID)
	batch := netBatch{Console: console.Name, Known: known, Room: max(0, netPushMax-web.netPushes.waiting(console.ID)-web.netCopyWaits.count(console.ID))}
	if known {
		batch.System = inventory.System
	}
	prefixes, seen := []string{}, map[string]bool{}
	for _, id := range titleIds {
		if prefix := netGamePrefix(id); prefix != "" && !seen[prefix] {
			seen[prefix] = true
			prefixes = append(prefixes, prefix)
		}
	}
	batch.Games = netBatchOf(inventory, kept, web.netPushes.waitingFiles(console.ID), prefixes, dlc)
	for _, game := range batch.Games {
		batch.Files += len(game.Files)
		batch.Size += game.Size
		for _, file := range game.Files {
			storage := byId[file.FileId].storage
			batch.Compressed = batch.Compressed || (storage != "" && storage != switchfs.StoragePlain)
		}
	}
	return batch, byId
}

// netBatchConsole is the console of the user a batch is for, once everything that stops it was
// looked at, and whether it may go on.
func (web *Web) netBatchConsole(w http.ResponseWriter, r *http.Request) (*Principal, KeyRow, settings.NetInstallOptions, bool) {
	lang := web.requestLanguage(r)
	principal, ok := netPairer(r)
	if !ok {
		writeGlobalError(w, http.StatusForbidden, lang, errNetPushNotAllow.Error())
		return nil, KeyRow{}, settings.NetInstallOptions{}, false
	}
	appSettings := settings.ReadSettings(web.dataFolder)
	if !netInstallEnabled(appSettings) {
		writeGlobalError(w, http.StatusConflict, lang, netPushOffMessage)
		return nil, KeyRow{}, settings.NetInstallOptions{}, false
	}
	console, ok := web.netUserConsole(principal.Name, mux.Vars(r)["id"])
	if !ok {
		writeGlobalError(w, http.StatusNotFound, lang, errNetPushConsole.Error())
		return nil, KeyRow{}, settings.NetInstallOptions{}, false
	}
	return principal, console, appSettings.NetInstall, true
}

// netBatchIds are the title IDs of the games chosen: between one and netBatchMax, all well written.
func netBatchIds(ids []string) ([]string, bool) {
	if len(ids) == 0 || len(ids) > netBatchMax {
		return nil, false
	}
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.ToUpper(strings.TrimSpace(id))
		if !netTitleIdPattern.MatchString(id) {
			return nil, false
		}
		clean = append(clean, id)
	}
	return clean, true
}

// handleNetBatch tells what a console lacks of the games chosen.
func (web *Web) handleNetBatch(w http.ResponseWriter, r *http.Request) {
	_, console, options, ok := web.netBatchConsole(w, r)
	if !ok {
		return
	}
	ids, ok := netBatchIds(strings.Split(r.URL.Query().Get("ids"), ","))
	if !ok {
		writeGlobalError(w, http.StatusBadRequest, web.requestLanguage(r), "Invalid Title ID (16 hexadecimal characters)")
		return
	}
	batch, _ := web.netBatchFor(console, options, ids, r.URL.Query().Get("dlc") == "true")
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, batch)
}

// handleNetBatchSend sends to a console what it lacks of the games chosen, as many files as may
// wait for it, in the order of the games: it tells how many were sent and how many are left.
func (web *Web) handleNetBatchSend(w http.ResponseWriter, r *http.Request) {
	lang := web.requestLanguage(r)
	principal, console, options, ok := web.netBatchConsole(w, r)
	if !ok {
		return
	}
	var body struct {
		TitleIds []string `json:"titleIds"`
		Dlc      bool     `json:"dlc"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body)
	ids, ok := netBatchIds(body.TitleIds)
	if err != nil || !ok {
		writeGlobalError(w, http.StatusBadRequest, lang, "Invalid Title ID (16 hexadecimal characters)")
		return
	}
	batch, byId := web.netBatchFor(console, options, ids, body.Dlc)
	if batch.Files == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"queued": 0, "left": 0, "console": console.Name})
		return
	}
	if batch.Room == 0 {
		writeGlobalError(w, http.StatusTooManyRequests, lang, errNetPushFull.Error())
		return
	}
	files := []string{}
	for _, game := range batch.Games {
		for _, file := range game.Files {
			files = append(files, file.FileId)
		}
	}
	sent, _, status, message := web.netPushFiles(r, principal, console, files[:min(batch.Room, len(files))], false, byId)
	if status != http.StatusOK {
		writeGlobalError(w, status, lang, message)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"queued": sent, "left": len(files) - sent, "console": console.Name})
}
