package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/activity"
	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/gorilla/mux"
)

// Checking every game installed on a console, from the page Consoles, and repairing the damaged
// ones.
//
//   - POST /api/install/consoles/{id}/verify asks a console of the user to check all its games: an
//     item with "action": "verify-all" waits for it with what is sent to it. NXDock asks on the
//     console first and answers as for an install (POST /install/push/answer).
//   - While it checks, NXDock tells how far it is with POST /install/verify/result: {"done",
//     "total", "running", "bad": [{"titleId", "name", "parts"}]}, the last one with "running":
//     false. The last one told is kept in the folder of the consoles, and the card of the console
//     shows it: a bar while it runs, then the damaged games. One that ends before its last game says
//     why in "stopped": "asked" or "cut" (see netVerifyState).
//   - A console that is not heard any more is not checking: NXDock was closed, or lost the connection.
//     The card says so, and its games can be checked and repaired again (NXDock #25).
//   - POST /api/install/consoles/{id}/verify/stop takes back what was asked and stops the check: an
//     item with "action": "verify-stop" tells it to the console.
//   - POST /api/install/consoles/{id}/repair asks the console to repair each damaged game: one item
//     with "action": "repair" and its "titleId", which NXDock repairs from the library.

const (
	netInstallVerifyResult = NET_INSTALL_PREFIX + "verify/result"
	// the damaged games kept of a check at most, and the parts named of each
	netVerifyBadMax   = 5000
	netVerifyPartsMax = 50
	// the longest name of a damaged game and of a part of it
	netVerifyNameMax = 200
	netVerifyPartMax = 64
	// why a check ended before its last game: it was asked to, or the console was not heard any more
	netVerifyAsked = "asked"
	netVerifyCut   = "cut"
)

var (
	// NXDock asks for what is sent to it every few seconds while it is open: not heard for this
	// long, it is closed, asleep or without the connection
	netConsoleSilence = time.Minute
	// a check with nothing new for this long is over though the console is heard: an NXDock that was
	// closed and opened meanwhile knows nothing of it
	netVerifyNoNews = time.Hour
)

// the actions a console is asked besides installing a file and removing a game (see netPushItem)
const (
	netPushVerifyAll  = "verify-all"
	netPushVerifyStop = "verify-stop"
	netPushRepair     = "repair"
	netPushPrepare    = "prepare"
)

var errNetVerifyNothing = errors.New("Nothing to repair: the last check of the console found no damaged game.")

// netVerifyBad is a damaged game a console found, with the parts of it that are damaged (the game,
// an update as "v3.0.1", a DLC).
type netVerifyBad struct {
	TitleId string   `json:"titleId"`
	Name    string   `json:"name"`
	Parts   []string `json:"parts"`
}

// netVerifyState is how far the check of all the games of a console is, as it told it last.
type netVerifyState struct {
	KeyId   string `json:"keyId"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Running bool   `json:"running"`
	// why it ended before its last game (netVerifyAsked, netVerifyCut); "" when it did not
	Stopped string         `json:"stopped,omitempty"`
	Bad     []netVerifyBad `json:"bad"`
	Updated time.Time      `json:"updated"`
}

// netConsolesHeard is when each console was heard last since the app started, and the ones that wait
// for what is sent to them right now.
type netConsolesHeard struct {
	mutex sync.Mutex
	last  map[string]time.Time
	open  map[string]int
	since time.Time
}

// note takes a console as heard now, and gives when it was heard before (zero: never).
func (h *netConsolesHeard) note(keyId string, now time.Time) time.Time {
	h.mutex.Lock()
	defer h.mutex.Unlock()
	if h.last == nil {
		h.last, h.open = map[string]time.Time{}, map[string]int{}
	}
	before := h.last[keyId]
	h.last[keyId] = now
	return before
}

// waits notes that a console waits for what is sent to it (by 1), or not any more (by -1).
func (h *netConsolesHeard) waits(keyId string, by int) {
	h.note(keyId, time.Now())
	h.mutex.Lock()
	defer h.mutex.Unlock()
	h.open[keyId] += by
}

// silent tells a console that is not heard: neither now nor for netConsoleSilence, counted from the
// start of the app for one not heard since, and from after when that is later.
func (h *netConsolesHeard) silent(keyId string, after time.Time, now time.Time) bool {
	h.mutex.Lock()
	defer h.mutex.Unlock()
	if h.since.IsZero() {
		h.since = now
	}
	if h.open[keyId] > 0 {
		return false
	}
	last := h.since
	for _, when := range []time.Time{h.last[keyId], after} {
		if when.After(last) {
			last = when
		}
	}
	return now.Sub(last) > netConsoleSilence
}

func (web *Web) netVerifyPath(keyId string) string {
	return filepath.Join(web.dataFolder, netInventoryFolder, keyId+".verify.json")
}

// readNetVerify is the last check a console told, if it told one.
func (web *Web) readNetVerify(keyId string) (*netVerifyState, bool) {
	if !netKeyIdPattern.MatchString(keyId) {
		return nil, false
	}
	data, err := os.ReadFile(web.netVerifyPath(keyId))
	if err != nil {
		return nil, false
	}
	state := &netVerifyState{}
	if json.Unmarshal(data, state) != nil || state.KeyId != keyId {
		return nil, false
	}
	return state, true
}

// netVerifyNow is the check a console told last as it is now: one it told running is stopped when the
// console is not heard any more, or tells nothing new of it.
func (web *Web) netVerifyNow(keyId string, now time.Time) (*netVerifyState, bool) {
	state, ok := web.readNetVerify(keyId)
	if ok && state.Running && (web.netHeard.silent(keyId, state.Updated, now) || now.Sub(state.Updated) > netVerifyNoNews) {
		state.Running, state.Stopped = false, netVerifyCut
	}
	return state, ok
}

// saveNetVerify keeps the check of a console.
func (web *Web) saveNetVerify(state *netVerifyState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	web.netInventories.Lock()
	defer web.netInventories.Unlock()
	if err := os.MkdirAll(filepath.Join(web.dataFolder, netInventoryFolder), 0755); err != nil {
		return err
	}
	return durable.WriteFile(web.netVerifyPath(state.KeyId), data)
}

// stopNetVerify keeps the check of a console as stopped, when the last it told is running.
func (web *Web) stopNetVerify(keyId string, why string) error {
	state, ok := web.readNetVerify(keyId)
	if !ok || !state.Running {
		return nil
	}
	state.Running, state.Stopped = false, why
	return web.saveNetVerify(state)
}

// netConsoleBack is a console heard again after a silence: NXDock was closed meanwhile, and forgot
// the check it was doing and the question it was asked, or it slept, and then it tells them again.
func (web *Web) netConsoleBack(keyId string) {
	web.netPushes.drop(keyId, netPushVerifyAll, true)
	if err := web.stopNetVerify(keyId, netVerifyCut); err != nil {
		web.sugarLogger.Warnf("Network install: the check of a console could not be kept: %v", err)
	}
}

// netVerifyWaits tells a console that was asked to check its games and will answer: it did not get
// the question yet, or it has it on its screen.
func (web *Web) netVerifyWaits(keyId string, now time.Time) bool {
	given := web.netPushes.asked(keyId, netPushVerifyAll)
	if len(given) == 0 {
		return false
	}
	return web.netPushes.holds(keyId, netPushVerifyAll) || !web.netHeard.silent(keyId, given[0].made, now)
}

// netVerifyText cleans a text a console told: on one line, without signs of control, not too long.
func netVerifyText(text string, longest int) string {
	text = strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7F {
			return ' '
		}
		return r
	}, text)), " ")
	if runes := []rune(text); len(runes) > longest {
		text = string(runes[:longest])
	}
	return text
}

// cleanNetVerifyBad keeps the damaged games told well, once each.
func cleanNetVerifyBad(told []netVerifyBad) []netVerifyBad {
	bad := []netVerifyBad{}
	seen := map[string]bool{}
	for _, game := range told {
		game.TitleId = strings.ToUpper(strings.TrimSpace(game.TitleId))
		if !netTitleIdPattern.MatchString(game.TitleId) || seen[game.TitleId] {
			continue
		}
		seen[game.TitleId] = true
		game.Name = netVerifyText(game.Name, netVerifyNameMax)
		parts := []string{}
		for _, part := range game.Parts {
			if part = netVerifyText(part, netVerifyPartMax); part != "" && len(parts) < netVerifyPartsMax {
				parts = append(parts, part)
			}
		}
		game.Parts = parts
		bad = append(bad, game)
	}
	return bad
}

// handleNetVerifyResult keeps how far the check of all the games of the console is.
func (web *Web) handleNetVerifyResult(w http.ResponseWriter, r *http.Request) {
	if _, ok := web.netInstallGate(w, r); !ok {
		return
	}
	key, ok := netConsoleKey(w, r)
	if !ok {
		return
	}
	var body struct {
		Done    int            `json:"done"`
		Total   int            `json:"total"`
		Running bool           `json:"running"`
		Stopped string         `json:"stopped"`
		Bad     []netVerifyBad `json:"bad"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, netInventoryMaxBody)).Decode(&body); err != nil || body.Done < 0 || body.Total < 0 {
		http.Error(w, "how far the check is, as JSON", http.StatusBadRequest)
		return
	}
	if len(body.Bad) > netVerifyBadMax {
		http.Error(w, "at most 5000 damaged games", http.StatusRequestEntityTooLarge)
		return
	}
	state := netVerifyState{KeyId: key.KeyID, Done: min(body.Done, max(body.Total, body.Done)), Total: max(body.Total, body.Done),
		Running: body.Running, Bad: cleanNetVerifyBad(body.Bad), Updated: time.Now().UTC()}
	if !state.Running && body.Stopped != "" {
		state.Stopped = netVerifyCut
		if body.Stopped == netVerifyAsked {
			state.Stopped = netVerifyAsked
		}
	}
	web.netHeard.note(key.KeyID, time.Now())
	if err := web.saveNetVerify(&state); err != nil {
		web.sugarLogger.Warnf("Network install: the check of the console %s could not be kept: %v", key.KeyName, err)
		http.Error(w, "could not keep the check", http.StatusInternalServerError)
		return
	}
	if state.Stopped != "" {
		web.sugarLogger.Infof("Network install: the console %s (%s) stopped after %d of %d games, %d damaged", key.KeyName, key.Name, state.Done, state.Total, len(state.Bad))
	} else if !state.Running {
		web.sugarLogger.Infof("Network install: the console %s (%s) checked %d games, %d damaged", key.KeyName, key.Name, state.Done, len(state.Bad))
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": "kept"})
}

// netAskConsole is a user asking one of their consoles something from the page Consoles: the
// console of the path, with the network install on. ok is false when it was answered already.
func (web *Web) netAskConsole(w http.ResponseWriter, r *http.Request) (*Principal, KeyRow, string, bool) {
	lang := web.requestLanguage(r)
	principal, ok := consoleOwner(r)
	if !ok {
		writeGlobalError(w, http.StatusForbidden, lang, errNetPushNotAllow.Error())
		return nil, KeyRow{}, lang, false
	}
	if !netInstallEnabled(settings.ReadSettings(web.dataFolder)) {
		writeGlobalError(w, http.StatusConflict, lang, netPushOffMessage)
		return nil, KeyRow{}, lang, false
	}
	console, ok := web.netUserConsole(principal.Name, mux.Vars(r)["id"])
	if !ok {
		writeGlobalError(w, http.StatusNotFound, lang, errNetPushConsole.Error())
		return nil, KeyRow{}, lang, false
	}
	return principal, console, lang, true
}

// netAskPush is an item that asks a console something, made now.
func netAskPush(console KeyRow, owner string, item netPushItem) *netPush {
	random := make([]byte, 16)
	rand.Read(random)
	return &netPush{id: hex.EncodeToString(random), keyId: console.ID, keyName: console.Name, owner: owner, game: item.Game, made: time.Now(), item: item}
}

// handleNetConsoleVerify asks a console of the user to check all its games.
func (web *Web) handleNetConsoleVerify(w http.ResponseWriter, r *http.Request) {
	principal, console, lang, ok := web.netAskConsole(w, r)
	if !ok {
		return
	}
	// asked already: once is enough, unless NXDock was closed with the question on its screen
	if web.netVerifyWaits(console.ID, time.Now()) {
		writeJSON(w, http.StatusOK, map[string]any{"state": "asked", "console": console.Name})
		return
	}
	web.netPushes.drop(console.ID, netPushVerifyAll, false)
	if web.netPushes.waiting(console.ID)+web.netCopyWaits.count(console.ID) >= netPushMax {
		writeGlobalError(w, http.StatusTooManyRequests, lang, errNetPushFull.Error())
		return
	}
	if err := web.netPushes.add([]*netPush{netAskPush(console, principal.Name, netPushItem{Action: netPushVerifyAll})}); err != nil {
		writeGlobalError(w, http.StatusTooManyRequests, lang, err.Error())
		return
	}
	web.sugarLogger.Infof("Network install: %s asked the console %s to check all its games", principal.Name, console.Name)
	if !isDemoMode() {
		web.activities().Add(activity.Entry{Time: time.Now(), User: principal.Name, Action: activity.ACTION_NET_VERIFY,
			Detail: quotedKeyName(console.Name), IP: clientIp(r)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": "asked", "console": console.Name})
}

// handleNetConsoleVerifyStop takes back the check a console of the user was asked for, or stops the
// one it is doing: the card says so at once, and the console is told.
func (web *Web) handleNetConsoleVerifyStop(w http.ResponseWriter, r *http.Request) {
	principal, console, lang, ok := web.netAskConsole(w, r)
	if !ok {
		return
	}
	state, told := web.readNetVerify(console.ID)
	// a question it did not get yet is only taken back
	given := len(web.netPushes.asked(console.ID, netPushVerifyAll)) > 0 && !web.netPushes.holds(console.ID, netPushVerifyAll)
	web.netPushes.drop(console.ID, netPushVerifyAll, false)
	if given || (told && state.Running) {
		web.netPushes.drop(console.ID, netPushVerifyStop, false)
		if err := web.netPushes.add([]*netPush{netAskPush(console, principal.Name, netPushItem{Action: netPushVerifyStop})}); err != nil {
			writeGlobalError(w, http.StatusTooManyRequests, lang, err.Error())
			return
		}
	}
	if err := web.stopNetVerify(console.ID, netVerifyAsked); err != nil {
		web.sugarLogger.Warnf("Network install: the check of the console %s could not be kept: %v", console.Name, err)
	}
	web.sugarLogger.Infof("Network install: %s stopped the check of the games of the console %s", principal.Name, console.Name)
	writeJSON(w, http.StatusOK, map[string]any{"state": "stopped", "console": console.Name})
}

// handleNetConsoleRepair asks a console of the user to repair each damaged game its last check
// found, but the ones it was asked to repair already and has not answered.
func (web *Web) handleNetConsoleRepair(w http.ResponseWriter, r *http.Request) {
	principal, console, lang, ok := web.netAskConsole(w, r)
	if !ok {
		return
	}
	state, ok := web.netVerifyNow(console.ID, time.Now())
	if !ok || state.Running || len(state.Bad) == 0 {
		writeGlobalError(w, http.StatusConflict, lang, errNetVerifyNothing.Error())
		return
	}
	asked := map[string]bool{}
	for _, push := range web.netPushes.asked(console.ID, netPushRepair) {
		asked[push.item.TitleId] = true
	}
	pushes, names := []*netPush{}, []string{}
	looks := web.netGameLooks(lang)
	for _, bad := range state.Bad {
		if asked[bad.TitleId] {
			continue
		}
		name := netVerifyGameName(looks, bad)
		pushes = append(pushes, netAskPush(console, principal.Name, netPushItem{Action: netPushRepair, TitleId: bad.TitleId, Game: name, Name: name}))
		names = append(names, name)
	}
	if len(pushes) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"asked": 0, "console": console.Name})
		return
	}
	if web.netPushes.waiting(console.ID)+web.netCopyWaits.count(console.ID)+len(pushes) > netPushMax {
		writeGlobalError(w, http.StatusTooManyRequests, lang, errNetPushFull.Error())
		return
	}
	if err := web.netPushes.add(pushes); err != nil {
		writeGlobalError(w, http.StatusTooManyRequests, lang, err.Error())
		return
	}
	web.sugarLogger.Infof("Network install: %s asked the console %s to repair %d games", principal.Name, console.Name, len(pushes))
	if !isDemoMode() {
		web.activities().Add(activity.Entry{Time: time.Now(), User: principal.Name, Action: activity.ACTION_NET_REPAIR,
			Detail: quotedKeyName(console.Name) + ": " + strings.Join(names, ", "), IP: clientIp(r)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"asked": len(pushes), "console": console.Name})
}

// netVerifyGameName is the name of a damaged game: as the library has it, else as the console told
// it, else its title ID.
func netVerifyGameName(looks map[string]TitleItem, bad netVerifyBad) string {
	if look, ok := looks[netGamePrefix(bad.TitleId)]; ok && look.Name != "" {
		return look.Name
	}
	if bad.Name != "" {
		return bad.Name
	}
	return bad.TitleId
}

// netAskAnswered notes what a console answered to a check of all its games, a repair or getting
// ready from another console: the console does the work itself and tells it on its screen.
func (web *Web) netAskAnswered(key *Principal, push *netPush, accepted bool, result string) {
	word := "declined"
	if accepted {
		word = "accepted"
	}
	what := push.item.Action
	if push.item.Game != "" {
		what += " " + push.item.Game
	}
	web.sugarLogger.Infof("Network install: the console %s (%s) %s %s %s", key.KeyName, key.Name, word, what, result)
	// a check accepted shows on the card from now on, before the console tells how far it is
	if accepted && push.item.Action == netPushVerifyAll {
		if !web.netVerifyRunning(key.KeyID) {
			web.saveNetVerify(&netVerifyState{KeyId: key.KeyID, Running: true, Bad: []netVerifyBad{}, Updated: time.Now().UTC()})
		}
	}
}

// netVerifyRunning tells a console that is checking its games, as it told it last.
func (web *Web) netVerifyRunning(keyId string) bool {
	state, ok := web.netVerifyNow(keyId, time.Now())
	return ok && state.Running
}
