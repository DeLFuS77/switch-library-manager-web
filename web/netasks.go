package web

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/activity"
	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/gorilla/mux"
)

// A game asked for from the parental controls of NXDock.
//
//   - The console asks for a game of the library with POST /install/asks {"titleId"}, and reads
//     what became of what it asked for with GET /install/asks: waiting, accepted or declined.
//   - The user of the console sees it as a notice on top of any page, and decides: GET
//     /api/install/asks and POST /api/install/asks/{console}/{titleId}.
//   - Accepted, the game goes to the console with its newest update and its DLC, marked as asked
//     for: NXDock puts it in its queue without asking again.
//
// They are kept in console-asks.json, as the answer may come hours later.

const (
	netInstallAsks = NET_INSTALL_PREFIX + "asks"
	netAsksApi     = "/api/install/asks"
	netAsksFile    = "console-asks.json"

	netAskWaiting  = "waiting"
	netAskAccepted = "accepted"
	netAskDeclined = "declined"

	// games waiting for an answer of a console at most
	netAsksMax = 20
	// how long one waits for an answer, and how long the answer is told: a game declined cannot be
	// asked for again until then
	netAskWaitingLife = 7 * 24 * time.Hour
	netAskDecidedLife = 24 * time.Hour
)

const (
	netAskGone   = "The game is no longer asked for: somebody answered already."
	netAskNoGame = "The game is no longer in the library."
)

// netAsk is a game a console asked for.
type netAsk struct {
	KeyId   string    `json:"keyId"`
	Owner   string    `json:"owner"`
	TitleId string    `json:"titleId"`
	State   string    `json:"state"`
	When    time.Time `json:"when"`
}

// netAsks keeps what the consoles asked for, read from its file the first time.
type netAsks struct {
	mutex sync.Mutex
	read  bool
	list  []netAsk
}

// netAskRow is a game asked for, as the notice shows it.
type netAskRow struct {
	KeyId   string    `json:"keyId"`
	Console string    `json:"console"`
	TitleId string    `json:"titleId"`
	Game    string    `json:"game"`
	Cover   string    `json:"cover,omitempty"`
	When    time.Time `json:"when"`
}

// netAskState is a game asked for, as the console reads it.
type netAskState struct {
	TitleId string `json:"titleId"`
	State   string `json:"state"`
}

func (web *Web) netAsksPath() string {
	return filepath.Join(web.dataFolder, netAsksFile)
}

// netAsksNow are the games asked for, without the old ones. With the mutex held.
func (web *Web) netAsksNow(now time.Time) []netAsk {
	asks := &web.netAsks
	if !asks.read {
		asks.read = true
		if data, ok := durable.ReadStore(web.netAsksPath()); ok {
			durable.ParseStore(web.netAsksPath(), data, &asks.list)
		}
	}
	kept := []netAsk{}
	for _, ask := range asks.list {
		life := netAskDecidedLife
		if ask.State == netAskWaiting {
			life = netAskWaitingLife
		}
		if now.Sub(ask.When) < life {
			kept = append(kept, ask)
		}
	}
	asks.list = kept
	return kept
}

// netAsksKeep writes the games asked for. With the mutex held.
func (web *Web) netAsksKeep(list []netAsk) error {
	data, err := json.Marshal(list)
	if err == nil {
		err = durable.WriteFile(web.netAsksPath(), data)
	}
	if err != nil {
		web.sugarLogger.Warnf("Network install: the games asked for could not be kept: %v", err)
		return err
	}
	web.netAsks.list = list
	return nil
}

// netAskFiles are the files of a game that go to a console that asked for it: the game, its newest
// update and its DLC, each once. None when the game itself is not in the library.
func netAskFiles(files []netFile, titleId string) (game netFile, ids []string) {
	for _, file := range files {
		if file.kind == netFolderGames && file.titleId == titleId {
			game, ids = file, []string{file.id}
			break
		}
	}
	if len(ids) == 0 {
		return game, nil
	}
	var update netFile
	seen := map[string]bool{}
	dlc := []string{}
	for _, file := range files {
		if file.gameKey != game.gameKey {
			continue
		}
		switch file.kind {
		case netFolderUpdates:
			if update.id == "" || file.version > update.version {
				update = file
			}
		case netFolderDlc:
			if !seen[file.titleId] {
				seen[file.titleId] = true
				dlc = append(dlc, file.id)
			}
		}
	}
	if update.id != "" {
		ids = append(ids, update.id)
	}
	return game, append(ids, dlc...)
}

// handleNetAsks tells a console what became of the games it asked for and, with POST, notes one more.
func (web *Web) handleNetAsks(w http.ResponseWriter, r *http.Request) {
	options, ok := web.netInstallGate(w, r)
	if !ok {
		return
	}
	key, ok := netConsoleKey(w, r)
	if !ok {
		return
	}
	titleId := ""
	if r.Method == http.MethodPost {
		var body struct {
			TitleId string `json:"titleId"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || !netTitleIdPattern.MatchString(strings.ToUpper(body.TitleId)) {
			http.Error(w, "the title ID of the game, 16 hexadecimal digits", http.StatusBadRequest)
			return
		}
		titleId = strings.ToUpper(body.TitleId)
	}
	game := netFile{}
	if titleId != "" {
		files, _ := web.netFilesKept(options)
		var ids []string
		// not 404, which NXDock takes for a library that knows nothing of this
		if game, ids = netAskFiles(files, titleId); len(ids) == 0 {
			http.Error(w, "the game is not in the library", http.StatusGone)
			return
		}
	}

	now := time.Now()
	web.netAsks.mutex.Lock()
	defer web.netAsks.mutex.Unlock()
	list := web.netAsksNow(now)
	waiting, known := 0, false
	for _, ask := range list {
		if ask.KeyId != key.KeyID {
			continue
		}
		known = known || ask.TitleId == titleId
		if ask.State == netAskWaiting {
			waiting++
		}
	}
	if titleId != "" && !known {
		if waiting >= netAsksMax {
			http.Error(w, "too many games wait for an answer", http.StatusTooManyRequests)
			return
		}
		list = append(append([]netAsk{}, list...), netAsk{KeyId: key.KeyID, Owner: key.Name, TitleId: titleId, State: netAskWaiting, When: now.UTC()})
		if web.netAsksKeep(list) != nil {
			http.Error(w, "could not keep what was asked for", http.StatusInternalServerError)
			return
		}
		web.sugarLogger.Infof("Network install: the console %s (%s) asked for %s", key.KeyName, key.Name, game.game)
		web.activities().Add(activity.Entry{Time: now, User: key.Name, Action: activity.ACTION_NET_ASK,
			Detail: quotedKeyName(key.KeyName) + ": " + game.game, IP: clientIp(r)})
	}
	states := []netAskState{}
	for _, ask := range list {
		if ask.KeyId == key.KeyID {
			states = append(states, netAskState{TitleId: ask.TitleId, State: ask.State})
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"asks": states})
}

// handleNetAskList gives the games the consoles of the user asked for that wait for an answer,
// oldest first.
func (web *Web) handleNetAskList(w http.ResponseWriter, r *http.Request) {
	rows := []netAskRow{}
	principal, ok := consoleOwner(r)
	if !ok || isDemoMode() {
		writeJSON(w, http.StatusOK, rows)
		return
	}
	mine := []netAsk{}
	web.netAsks.mutex.Lock()
	for _, ask := range web.netAsksNow(time.Now()) {
		if ask.State == netAskWaiting && strings.EqualFold(ask.Owner, principal.Name) {
			mine = append(mine, ask)
		}
	}
	web.netAsks.mutex.Unlock()
	options := settings.ReadSettings(web.dataFolder)
	if len(mine) == 0 || !netInstallEnabled(options) {
		writeJSON(w, http.StatusOK, rows)
		return
	}
	consoles := map[string]string{}
	for _, console := range web.netUserConsoles(principal.Name) {
		consoles[console.ID] = console.Name
	}
	files, _ := web.netFilesKept(options.NetInstall)
	for _, ask := range mine {
		// the key of the console revoked, or the game gone from the library: nothing to decide
		console, paired := consoles[ask.KeyId]
		game, ids := netAskFiles(files, ask.TitleId)
		if !paired || len(ids) == 0 {
			continue
		}
		cover := ""
		if game.cover != "" {
			cover = thumbUrl("/i/" + game.cover)
		}
		rows = append(rows, netAskRow{KeyId: ask.KeyId, Console: console, TitleId: ask.TitleId, Game: game.game, Cover: cover, When: ask.When})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].When.Before(rows[j].When) })
	writeJSON(w, http.StatusOK, rows)
}

// handleNetAskDecide sends a game asked for to its console, or tells it not now. Only the user of
// the console decides.
func (web *Web) handleNetAskDecide(w http.ResponseWriter, r *http.Request) {
	lang := web.requestLanguage(r)
	principal, ok := consoleOwner(r)
	if !ok || isDemoMode() {
		writeGlobalError(w, http.StatusForbidden, lang, errNetPushNotAllow.Error())
		return
	}
	accept := r.FormValue("action") == "accept"
	if !accept && r.FormValue("action") != "decline" {
		writeGlobalError(w, http.StatusBadRequest, lang, netAskGone)
		return
	}
	titleId := strings.ToUpper(mux.Vars(r)["titleId"])
	console, ok := web.netUserConsole(principal.Name, mux.Vars(r)["id"])
	if !ok {
		writeGlobalError(w, http.StatusNotFound, lang, errNetPushConsole.Error())
		return
	}
	options := settings.ReadSettings(web.dataFolder)
	if accept && !netInstallEnabled(options) {
		writeGlobalError(w, http.StatusConflict, lang, netPushOffMessage)
		return
	}
	files, byId := web.netFilesKept(options.NetInstall)
	game, ids := netAskFiles(files, titleId)

	// held until the answer is kept: two tabs do not send it twice
	web.netAsks.mutex.Lock()
	defer web.netAsks.mutex.Unlock()
	list := append([]netAsk{}, web.netAsksNow(time.Now())...)
	place := -1
	for i, ask := range list {
		if ask.KeyId == console.ID && ask.TitleId == titleId && ask.State == netAskWaiting {
			place = i
		}
	}
	if place < 0 {
		writeGlobalError(w, http.StatusGone, lang, netAskGone)
		return
	}
	state := netAskDeclined
	if accept {
		if len(ids) == 0 {
			writeGlobalError(w, http.StatusGone, lang, netAskNoGame)
			return
		}
		if status, message := web.netPushAsked(r, principal, console, ids, byId); status != http.StatusOK {
			writeGlobalError(w, status, lang, message)
			return
		}
		state = netAskAccepted
	}
	list[place].State, list[place].When = state, time.Now().UTC()
	if web.netAsksKeep(list) != nil {
		// told to the console all the same, until the app starts again
		web.netAsks.list = list
	}
	if !accept {
		web.sugarLogger.Infof("Network install: %s declined %s, asked for by the console %s", principal.Name, titleId, console.Name)
		web.activities().Add(activity.Entry{Time: time.Now(), User: principal.Name, Action: activity.ACTION_NET_ASK_NO,
			Detail: quotedKeyName(console.Name) + ": " + game.game, IP: clientIp(r)})
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": state, "game": game.game, "console": console.Name})
}

// netAskPath tells the path the user of a console answers with.
func netAskPath(path string) bool {
	return strings.HasPrefix(path, netAsksApi+"/")
}
