package web

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/activity"
	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/gorilla/mux"
)

// Sending a game to a console from the web, and what is installed on the console.
//
//   - A user who may download chooses, on the page of a game, one of their consoles and the files
//     to send: POST /api/install/push. The files wait in memory for that console, 24 hours at most.
//   - NXDock waits for them with GET /install/push/wait (a long poll), asks the user of the
//     console whether to install, and tells the answer with POST /install/push/answer, which is
//     noted in the activity.
//   - When the user of the console agrees, NXDock sends what is installed on it with POST
//     /install/inventory: the app keeps it in the data folder, one file per console, and shows it
//     on the page of each game and with the consoles.
//
// The console signs in with its key, as for the rest of /install/, behind the same gate: turned
// on, with users, and only on the local network unless allowed.

const (
	netInstallPushWait   = NET_INSTALL_PREFIX + "push/wait"
	netInstallPushAnswer = NET_INSTALL_PREFIX + "push/answer"
	netInstallInventory  = NET_INSTALL_PREFIX + "inventory"
	// the paths of the web
	netInstallPushSend       = "/api/install/push"
	netInstallConsoles       = "/api/install/consoles"
	netInstallGame           = "/api/install/game/"
	netInventoryForgetPrefix = "/api/install/inventory/"

	// installs waiting for a console at most, and how long they wait
	netPushMax  = 50
	netPushLife = 24 * time.Hour
	// how long a console waits for an install by default, and at most, in seconds
	netPushWaitDefault = 25
	netPushWaitMax     = 55
	// the titles kept of what is installed on a console at most, and the longest request that
	// tells them, with the system of the console and the time played
	netInventoryMax     = 20000
	netInventoryMaxBody = 4 << 20
	// the folder of the data folder with what is installed on each console
	netInventoryFolder = "consoles"
)

var (
	netTitleIdPattern = regexp.MustCompile(`^[0-9A-F]{16}$`)
	netKeyIdPattern   = regexp.MustCompile(`^[0-9a-f]{16}$`)
	netPushIdPattern  = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

var (
	errNetPushConsole  = errors.New("the console was not found")
	errNetPushNoFiles  = errors.New("choose at least one file to send")
	errNetPushGone     = errors.New("a file to send is no longer in the library")
	errNetPushFull     = errors.New("the console already has 50 installs waiting: open NXDock on it first")
	errNetPushNotAllow = errors.New("only a user who may download sends to a console")
)

// netPushOffMessage tells a user who sends to a console that the network install is off.
const netPushOffMessage = "Install over the network is off: an administrator has to turn it on before the console can install."

// netPushItem is a file sent to a console, as the console gets it.
type netPushItem struct {
	Id      string `json:"id"`
	FileId  string `json:"fileId"`
	Url     string `json:"url"`
	Game    string `json:"game"`
	TitleId string `json:"titleId"`
	Kind    string `json:"kind"`
	Version int    `json:"version"`
	Size    int64  `json:"size"`
	Format  string `json:"format"`
	Name    string `json:"name"`
	From    string `json:"from"`
	// what the console is asked: nothing to install a file, netPushRemove to remove the game of
	// TitleId (the ID of the application), named Game, from the console; netPushVerifyAll to check
	// all its games, netPushRepair to repair the game of TitleId (see netverify.go), and
	// netPushPrepare to get ready as the console of the id From, named Name (see netprepare.go)
	Action string `json:"action,omitempty"`
	// asked for with the parental controls of the console on and accepted here: it does not ask again
	Asked bool `json:"asked,omitempty"`
}

// the actions a console is asked besides installing a file (see netPushItem)
const netPushRemove = "remove"

// what NXDock tells it did with a game it was asked to remove, besides accepting it
const (
	netRemoveDone    = "removed"
	netRemoveFailed  = "failed"
	netRemoveMissing = "missing"
)

// netPush is a file sent to a console that waits for it, or that it got and has not answered; or,
// with item.Action, a game it is asked to remove.
type netPush struct {
	id, keyId, keyName, owner, fileId, game string
	made                                    time.Time
	// as it was given to the console
	item netPushItem
	// sent Compressed: the file as it is, in the experimental format of NXPress, or the copy made
	// of it to send (see netsend.go)
	native bool
	copy   string
	// asked for with the parental controls of the console on (see netasks.go)
	asked bool
}

// netPushQueue holds the files sent to each console, by the id of its key.
type netPushQueue struct {
	mutex sync.Mutex
	// waiting, oldest first
	pending map[string][]*netPush
	// given to the console, until it answers, by the id of the push
	delivered map[string]*netPush
	// closed when a file is sent to a console, so the request that waits for it answers
	signal map[string]chan struct{}
}

// forgetOld drops what waited too long. With the mutex held.
func (q *netPushQueue) forgetOld(now time.Time) {
	for key, list := range q.pending {
		kept := list[:0]
		for _, push := range list {
			if now.Sub(push.made) < netPushLife {
				kept = append(kept, push)
			}
		}
		if len(kept) == 0 {
			delete(q.pending, key)
		} else {
			q.pending[key] = kept
		}
	}
	for id, push := range q.delivered {
		if now.Sub(push.made) >= netPushLife {
			delete(q.delivered, id)
		}
	}
}

// add sends files to a console: all of them or, with too many waiting, none.
func (q *netPushQueue) add(pushes []*netPush) error {
	if len(pushes) == 0 {
		return nil
	}
	key := pushes[0].keyId
	q.mutex.Lock()
	defer q.mutex.Unlock()
	if q.pending == nil {
		q.pending, q.delivered, q.signal = map[string][]*netPush{}, map[string]*netPush{}, map[string]chan struct{}{}
	}
	q.forgetOld(time.Now())
	if len(q.pending[key])+len(pushes) > netPushMax {
		return errNetPushFull
	}
	q.pending[key] = append(q.pending[key], pushes...)
	if signal, ok := q.signal[key]; ok {
		close(signal)
		delete(q.signal, key)
	}
	return nil
}

// take gives what waits for a console, which is then given; with nothing waiting, what tells
// when something comes.
func (q *netPushQueue) take(key string) ([]*netPush, <-chan struct{}) {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	if q.pending == nil {
		q.pending, q.delivered, q.signal = map[string][]*netPush{}, map[string]*netPush{}, map[string]chan struct{}{}
	}
	q.forgetOld(time.Now())
	if list := q.pending[key]; len(list) > 0 {
		delete(q.pending, key)
		return list, nil
	}
	signal, ok := q.signal[key]
	if !ok {
		signal = make(chan struct{})
		q.signal[key] = signal
	}
	return nil, signal
}

// given keeps a push given to the console until it answers.
func (q *netPushQueue) given(push *netPush) {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	if len(q.delivered) > 20*netPushMax {
		// a console that never answers does not fill the memory
		oldest := ""
		for id, other := range q.delivered {
			if oldest == "" || other.made.Before(q.delivered[oldest].made) {
				oldest = id
			}
		}
		delete(q.delivered, oldest)
	}
	q.delivered[push.id] = push
}

// answered takes the push a console answers, only one given to that console.
func (q *netPushQueue) answered(key string, id string) (*netPush, bool) {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	push, ok := q.delivered[id]
	if !ok || push.keyId != key {
		return nil, false
	}
	delete(q.delivered, id)
	return push, true
}

// waiting counts what waits for a console.
func (q *netPushQueue) waiting(key string) int {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	q.forgetOld(time.Now())
	count := 0
	for _, push := range q.pending[key] {
		// one that only stops a check is nothing the user waits for
		if push.item.Action != netPushVerifyStop {
			count++
		}
	}
	return count
}

// holds tells that what a console was asked to do of an action is still here: it did not get it yet.
func (q *netPushQueue) holds(key string, action string) bool {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	return slices.ContainsFunc(q.pending[key], func(push *netPush) bool { return push.item.Action == action })
}

// drop forgets what a console was asked to do of an action, or only what it got and did not answer.
func (q *netPushQueue) drop(key string, action string, onlyGiven bool) {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	if list := q.pending[key]; len(list) > 0 && !onlyGiven {
		if list = slices.DeleteFunc(list, func(push *netPush) bool { return push.item.Action == action }); len(list) > 0 {
			q.pending[key] = list
		} else {
			delete(q.pending, key)
		}
	}
	for id, push := range q.delivered {
		if push.keyId == key && push.item.Action == action {
			delete(q.delivered, id)
		}
	}
}

// removals are the games a console was asked to remove, by the ID of the application, while it
// has not answered: waiting for it, or given to it.
func (q *netPushQueue) removals(key string) map[string]bool {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	q.forgetOld(time.Now())
	asked := map[string]bool{}
	for _, push := range q.pending[key] {
		if push.item.Action == netPushRemove {
			asked[push.item.TitleId] = true
		}
	}
	for _, push := range q.delivered {
		if push.keyId == key && push.item.Action == netPushRemove {
			asked[push.item.TitleId] = true
		}
	}
	return asked
}

// asked are what a console was asked to do of an action, while it has not answered: waiting for
// it, or given to it.
func (q *netPushQueue) asked(key string, action string) []*netPush {
	q.mutex.Lock()
	defer q.mutex.Unlock()
	q.forgetOld(time.Now())
	asked := []*netPush{}
	for _, push := range q.pending[key] {
		if push.item.Action == action {
			asked = append(asked, push)
		}
	}
	for _, push := range q.delivered {
		if push.keyId == key && push.item.Action == action {
			asked = append(asked, push)
		}
	}
	return asked
}

// netConsoleKey is the key of the console of a request: a key of the role Console.
func netConsoleKey(w http.ResponseWriter, r *http.Request) (*Principal, bool) {
	principal := principalFrom(r)
	if principal.Source != "key" || principal.Role != ROLE_CONSOLE || !netKeyIdPattern.MatchString(principal.KeyID) {
		http.Error(w, "only the key of a console", http.StatusForbidden)
		return nil, false
	}
	return principal, true
}

// netUserConsoles are the consoles of a user: their keys of the role Console.
func (web *Web) netUserConsoles(user string) []KeyRow {
	consoles := []KeyRow{}
	if user == "" {
		return consoles
	}
	if isDemoMode() {
		return demoConsoleKeys(user)
	}
	for _, key := range web.auth.keysOf(user).KeyRows(user) {
		if key.Role == ROLE_CONSOLE && strings.EqualFold(key.User, user) {
			consoles = append(consoles, key)
		}
	}
	return consoles
}

// netUserConsole is a console of a user by the id of its key.
func (web *Web) netUserConsole(user string, id string) (KeyRow, bool) {
	for _, key := range web.netUserConsoles(user) {
		if key.ID == id {
			return key, true
		}
	}
	return KeyRow{}, false
}

// netPushItemOf is a file of the library as the console gets it.
func netPushItemOf(file netFile) netPushItem {
	return netPushItem{FileId: file.id, Url: netInstallFiles + file.id + "/" + url.PathEscape(file.name), Game: file.game,
		TitleId: file.titleId, Kind: netCatalogKinds[file.kind], Version: file.version, Size: file.size,
		Format: strings.TrimPrefix(strings.ToLower(filepath.Ext(file.name)), "."), Name: netPushName(file)}
}

// netPushName is the name of a file sent: the one of the DLC, or the one of the file.
func netPushName(file netFile) string {
	if file.kind == netFolderDlc && file.dlcName != "" {
		return file.dlcName
	}
	return file.name
}

// handleNetPushSend sends files of the library to a console of the user.
func (web *Web) handleNetPushSend(w http.ResponseWriter, r *http.Request) {
	lang := web.requestLanguage(r)
	principal, ok := consoleOwner(r)
	if !ok {
		writeGlobalError(w, http.StatusForbidden, lang, errNetPushNotAllow.Error())
		return
	}
	appSettings := settings.ReadSettings(web.dataFolder)
	if !netInstallEnabled(appSettings) {
		writeGlobalError(w, http.StatusConflict, lang, netPushOffMessage)
		return
	}
	var body struct {
		KeyId   string   `json:"keyId"`
		FileIds []string `json:"fileIds"`
		// in the experimental format of NXPress, which NXDock decompresses while it installs
		Compressed bool `json:"compressed"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeGlobalError(w, http.StatusBadRequest, lang, errNetPushNoFiles.Error())
		return
	}
	console, ok := web.netUserConsole(principal.Name, body.KeyId)
	if !ok {
		writeGlobalError(w, http.StatusNotFound, lang, errNetPushConsole.Error())
		return
	}
	if len(body.FileIds) == 0 || len(body.FileIds) > netPushMax {
		writeGlobalError(w, http.StatusBadRequest, lang, errNetPushNoFiles.Error())
		return
	}
	_, byId := web.netFilesKept(appSettings.NetInstall)
	sent, preparing, status, message := web.netPushFiles(r, principal, console, body.FileIds, body.Compressed, byId)
	if status != http.StatusOK {
		writeGlobalError(w, status, lang, message)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": sent, "preparing": preparing, "console": console.Name})
}

// netPushFiles sends files of the library, by their ids, to a console of the user, and notes it in
// the activity. It gives how many were sent and how many of them are compressed first, or the
// status and the message of what stopped it: then nothing is sent.
func (web *Web) netPushFiles(r *http.Request, principal *Principal, console KeyRow, ids []string, compressed bool, byId map[string]netFile) (int, int, int, string) {
	return web.netPushChosen(r, principal, console, ids, compressed, false, byId)
}

// netPushAsked sends the files of a game asked for from the console, which puts them in its queue
// without asking. It gives the status and the message of what stopped it.
func (web *Web) netPushAsked(r *http.Request, principal *Principal, console KeyRow, ids []string, byId map[string]netFile) (int, string) {
	_, _, status, message := web.netPushChosen(r, principal, console, ids, false, true, byId)
	return status, message
}

func (web *Web) netPushChosen(r *http.Request, principal *Principal, console KeyRow, ids []string, compressed bool, asked bool, byId map[string]netFile) (int, int, int, string) {
	web.netCopySweep(false)
	now := time.Now()
	pushes := []*netPush{}
	// with Compressed, the NSP to compress first, and their files
	later := []*netPush{}
	sources := map[string]string{}
	var room int64
	seen := map[string]bool{}
	games := []string{}
	for _, id := range ids {
		file, found := byId[id]
		if !found {
			return 0, 0, http.StatusNotFound, errNetPushGone.Error()
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		random := make([]byte, 16)
		rand.Read(random)
		push := &netPush{id: hex.EncodeToString(random), keyId: console.ID, keyName: console.Name, owner: principal.Name,
			fileId: id, game: file.game, made: now, asked: asked}
		if !containsString(games, file.game) {
			games = append(games, file.game)
		}
		if compressed {
			switch netSendModeOf(file) {
			case netSendNative:
				push.native = true
			case netSendPrepare:
				if copy, _, ok := web.netSendFresh(file); ok {
					// made before and still good: the next 24 hours count from now
					os.Chtimes(copy, now, now)
					push.copy = copy
					break
				}
				later = append(later, push)
				sources[id] = file.path
				room += file.size
				continue
			}
		}
		pushes = append(pushes, push)
	}
	if len(later) > 0 {
		if web.netPushes.waiting(console.ID)+web.netCopyWaits.count(console.ID)+len(pushes)+len(later) > netPushMax {
			return 0, 0, http.StatusTooManyRequests, errNetPushFull.Error()
		}
		if err := web.netSendRoom(room); err != nil {
			return 0, 0, http.StatusInsufficientStorage, NOTE_NET_SEND_SPACE
		}
	}
	if err := web.netPushes.add(pushes); err != nil {
		return 0, 0, http.StatusTooManyRequests, err.Error()
	}
	web.netSendPrepare(later, sources)
	web.sugarLogger.Infof("Network install: %s sent %d files to the console %s, %d to compress first", principal.Name, len(pushes)+len(later), console.Name, len(later))
	if !isDemoMode() {
		web.activities().Add(activity.Entry{Time: now, User: principal.Name, Action: activity.ACTION_NET_PUSH,
			Detail: quotedKeyName(console.Name) + ": " + strings.Join(games, ", "), IP: clientIp(r)})
	}
	return len(pushes) + len(later), len(later), http.StatusOK, ""
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// netPushTimeout is how long a console waits, from ?timeout= in seconds.
func netPushTimeout(r *http.Request) time.Duration {
	seconds, err := strconv.Atoi(r.URL.Query().Get("timeout"))
	if err != nil || seconds <= 0 {
		seconds = netPushWaitDefault
	}
	return time.Duration(min(seconds, netPushWaitMax)) * time.Second
}

// handleNetPushWait answers a console that waits for what is sent to it: at once with what
// waits, or once something comes, or with nothing (204) at the end of the time it waits.
func (web *Web) handleNetPushWait(w http.ResponseWriter, r *http.Request) {
	options, ok := web.netInstallGate(w, r)
	if !ok {
		return
	}
	key, ok := netConsoleKey(w, r)
	if !ok {
		return
	}
	if now := time.Now(); web.netHeard.silent(key.KeyID, time.Time{}, now) {
		web.netConsoleBack(key.KeyID)
	}
	web.netHeard.waits(key.KeyID, 1)
	defer web.netHeard.waits(key.KeyID, -1)
	w.Header().Set("Cache-Control", "no-store")
	timer := time.NewTimer(netPushTimeout(r))
	defer timer.Stop()
	for {
		pushes, signal := web.netPushes.take(key.KeyID)
		if len(pushes) > 0 {
			var byId map[string]netFile
			items := []netPushItem{}
			for _, push := range pushes {
				// a game to remove has no file
				if push.item.Action != "" {
					push.item.Id = push.id
					// getting ready as another console tells which one in From
					if push.item.Action != netPushPrepare {
						push.item.From = push.owner
					}
					web.netPushes.given(push)
					items = append(items, push.item)
					continue
				}
				if byId == nil {
					_, byId = web.netFilesKept(options)
				}
				file, found := byId[push.fileId]
				if !found {
					// gone from the library since it was sent
					continue
				}
				push.item = web.netPushItemFor(push, file)
				push.item.Id, push.item.From, push.item.Asked = push.id, push.owner, push.asked
				web.netPushes.given(push)
				items = append(items, push.item)
			}
			if len(items) > 0 {
				writeJSON(w, http.StatusOK, map[string]any{"items": items})
				return
			}
			continue
		}
		select {
		case <-signal:
		case <-timer.C:
			w.WriteHeader(http.StatusNoContent)
			return
		case <-r.Context().Done():
			return
		case <-web.closingPages():
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
}

// handleNetPushAnswer notes the answer of the user of a console to a file sent to it.
func (web *Web) handleNetPushAnswer(w http.ResponseWriter, r *http.Request) {
	if _, ok := web.netInstallGate(w, r); !ok {
		return
	}
	key, ok := netConsoleKey(w, r)
	if !ok {
		return
	}
	// with a game to remove, what the console did: removed, failed or missing (not installed)
	var body struct {
		Id       string `json:"id"`
		Accepted bool   `json:"accepted"`
		Result   string `json:"result"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || !netPushIdPattern.MatchString(body.Id) {
		http.Error(w, "the id of an install sent to the console", http.StatusBadRequest)
		return
	}
	push, found := web.netPushes.answered(key.KeyID, body.Id)
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"state": "unknown"})
		return
	}
	if push.item.Action == netPushRemove {
		web.netRemoveAnswered(r, key, push, body.Accepted, body.Result)
		writeJSON(w, http.StatusOK, map[string]string{"state": "noted"})
		return
	}
	switch push.item.Action {
	case netPushVerifyAll, netPushVerifyStop, netPushRepair, netPushPrepare:
		web.netAskAnswered(key, push, body.Accepted, body.Result)
		writeJSON(w, http.StatusOK, map[string]string{"state": "noted"})
		return
	}
	action, word := activity.ACTION_NET_PUSH_NO, "declined"
	if body.Accepted {
		action, word = activity.ACTION_NET_PUSH_YES, "accepted"
	}
	web.sugarLogger.Infof("Network install: the console %s (%s) %s %s", key.KeyName, key.Name, word, push.item.Name)
	// a copy made to send and declined is not needed; one accepted is downloaded next, and goes
	// once nothing has used it for 24 hours
	if push.copy != "" && !body.Accepted {
		web.netSendDiscard(push.fileId)
	}
	web.netCopySweep(false)
	if !isDemoMode() {
		web.activities().Add(activity.Entry{Time: time.Now(), User: key.Name, Action: action,
			Detail: quotedKeyName(key.KeyName) + ": " + push.item.Name, IP: clientIp(r)})
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": "noted"})
}

// netInventoryItem is a title installed on a console.
type netInventoryItem struct {
	TitleId string `json:"titleId"`
	Type    string `json:"type"` // game, update or dlc
	Version int    `json:"version"`
	Storage string `json:"storage,omitempty"` // sd or nand
}

// netInventory is what is installed on a console, as it told it last; the newer versions of
// NXDock tell its system and how much each game was played too (see netconsoles.go).
type netInventory struct {
	KeyId   string             `json:"keyId"`
	Console string             `json:"console"`
	Owner   string             `json:"owner"`
	Updated time.Time          `json:"updated"`
	Items   []netInventoryItem `json:"items"`
	System  *netConsoleFacts   `json:"system,omitempty"`
	Play    []netPlayEntry     `json:"play,omitempty"`
}

var netInventoryTypes = map[string]bool{"game": true, "update": true, "dlc": true}

func (web *Web) netInventoryPath(keyId string) string {
	return filepath.Join(web.dataFolder, netInventoryFolder, keyId+".json")
}

// readNetInventory is what is installed on a console, if it told it: a copy of its own, which
// the caller may change.
func (web *Web) readNetInventory(keyId string) (*netInventory, bool) {
	if !netKeyIdPattern.MatchString(keyId) {
		return nil, false
	}
	path := web.netInventoryPath(keyId)
	info, err := os.Stat(path)
	if err != nil {
		return nil, false
	}
	inventory, ok := web.netInventoryFiles.get(path, info)
	if !ok {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, false
		}
		inventory = &netInventory{}
		if json.Unmarshal(data, inventory) != nil {
			return nil, false
		}
		web.netInventoryFiles.put(path, info, inventory)
	}
	if inventory.KeyId != keyId {
		return nil, false
	}
	return inventory.clone(), true
}

// netInventoryFiles keeps the inventories read, by the path of their file, with the size and the
// time of the file then: a page of the Library read and decoded those of the user's consoles
// several times. Each file the app writes is forgotten too, in case its time does not change.
type netInventoryFiles struct {
	mutex sync.Mutex
	known map[string]netInventoryFile
}

type netInventoryFile struct {
	size      int64
	modTime   time.Time
	inventory *netInventory
}

func (f *netInventoryFiles) get(path string, info os.FileInfo) (*netInventory, bool) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	known, ok := f.known[path]
	if !ok || known.size != info.Size() || !known.modTime.Equal(info.ModTime()) {
		return nil, false
	}
	return known.inventory, true
}

func (f *netInventoryFiles) put(path string, info os.FileInfo, inventory *netInventory) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	// one file for each console: a bound only against a folder filled by something else
	if f.known == nil || len(f.known) >= 1024 {
		f.known = map[string]netInventoryFile{}
	}
	f.known[path] = netInventoryFile{size: info.Size(), modTime: info.ModTime(), inventory: inventory}
}

// forget drops what was read of the inventory of a console, once the app wrote it.
func (f *netInventoryFiles) forget(path string) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	delete(f.known, path)
}

// clone is a copy of the inventory that shares nothing with it.
func (inventory *netInventory) clone() *netInventory {
	copied := *inventory
	// an empty list stays one, not nil: it is written as [] and not null
	if inventory.Items != nil {
		copied.Items = append(make([]netInventoryItem, 0, len(inventory.Items)), inventory.Items...)
	}
	if inventory.Play != nil {
		copied.Play = append(make([]netPlayEntry, 0, len(inventory.Play)), inventory.Play...)
	}
	if inventory.System != nil {
		system := *inventory.System
		copied.System = &system
	}
	return &copied
}

// netInventoryForget deletes what is known to be installed on a console, and the time played
// kept of each day.
func (web *Web) netInventoryForget(keyId string) error {
	if !netKeyIdPattern.MatchString(keyId) {
		return nil
	}
	web.netInventories.Lock()
	defer web.netInventories.Unlock()
	for _, path := range []string{web.netInventoryPath(keyId), web.netPlayHistoryPath(keyId)} {
		web.netInventoryFiles.forget(path)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

// cleanNetInventory keeps the titles told well, once each.
func cleanNetInventory(items []netInventoryItem) []netInventoryItem {
	cleaned := []netInventoryItem{}
	seen := map[string]bool{}
	for _, item := range items {
		item.TitleId = strings.ToUpper(strings.TrimSpace(item.TitleId))
		item.Type = strings.ToLower(strings.TrimSpace(item.Type))
		item.Storage = strings.ToLower(strings.TrimSpace(item.Storage))
		if !netTitleIdPattern.MatchString(item.TitleId) || !netInventoryTypes[item.Type] || item.Version < 0 {
			continue
		}
		if item.Storage != "sd" && item.Storage != "nand" {
			item.Storage = ""
		}
		id := item.TitleId + "|" + item.Type + "|" + item.Storage
		if seen[id] {
			continue
		}
		seen[id] = true
		cleaned = append(cleaned, item)
	}
	return cleaned
}

// handleNetInventory keeps what is installed on the console, in place of what it told before,
// with its system ("console") and the time played of each game ("play") when it tells them;
// {"off": true} forgets it.
func (web *Web) handleNetInventory(w http.ResponseWriter, r *http.Request) {
	if _, ok := web.netInstallGate(w, r); !ok {
		return
	}
	key, ok := netConsoleKey(w, r)
	if !ok {
		return
	}
	// the system and the titles played are read fact by fact: one told wrong is left out, not the
	// whole inventory
	var body struct {
		Off     bool               `json:"off"`
		Items   []netInventoryItem `json:"items"`
		Console json.RawMessage    `json:"console"`
		Play    []json.RawMessage  `json:"play"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, netInventoryMaxBody)).Decode(&body); err != nil {
		http.Error(w, "the titles installed on the console, as JSON", http.StatusBadRequest)
		return
	}
	if body.Off {
		if err := web.netInventoryForget(key.KeyID); err != nil {
			http.Error(w, "could not forget what is installed", http.StatusInternalServerError)
			return
		}
		web.sugarLogger.Infof("Network install: the console %s (%s) no longer tells what is installed on it", key.KeyName, key.Name)
		writeJSON(w, http.StatusOK, map[string]any{"off": true})
		return
	}
	if len(body.Items) > netInventoryMax {
		http.Error(w, "at most 20000 titles", http.StatusRequestEntityTooLarge)
		return
	}
	if len(body.Play) > netPlayMax {
		http.Error(w, "at most 5000 titles played", http.StatusRequestEntityTooLarge)
		return
	}
	now := time.Now().UTC()
	inventory := netInventory{KeyId: key.KeyID, Console: key.KeyName, Owner: key.Name, Updated: now, Items: cleanNetInventory(body.Items)}
	facts, dropped := netConsoleFactsOf(body.Console)
	inventory.System = facts
	if len(dropped) > 0 {
		web.sugarLogger.Warnf("Network install: the console %s (%s) told its system wrong, left out: %s", key.KeyName, key.Name, strings.Join(dropped, ", "))
	}
	if body.Play != nil {
		inventory.Play = netPlayOf(body.Play)
	}
	data, err := json.Marshal(inventory)
	if err == nil {
		web.netInventories.Lock()
		if err = os.MkdirAll(filepath.Join(web.dataFolder, netInventoryFolder), 0755); err == nil {
			err = durable.WriteFile(web.netInventoryPath(key.KeyID), data)
			web.netInventoryFiles.forget(web.netInventoryPath(key.KeyID))
		}
		if err == nil && body.Play != nil {
			// the inventory is kept even when the day played could not be
			if dayErr := web.keepNetPlayDay(key.KeyID, inventory.Play, now); dayErr != nil {
				web.sugarLogger.Warnf("Network install: the time played on the console %s could not be kept: %v", key.KeyName, dayErr)
			}
		}
		web.netInventories.Unlock()
	}
	if err != nil {
		web.sugarLogger.Warnf("Network install: what is installed on the console %s could not be kept: %v", key.KeyName, err)
		http.Error(w, "could not keep what is installed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"stored": len(inventory.Items), "played": len(inventory.Play)})
}

// netInventorySummary is what is known to be installed on a console, for the web.
type netInventorySummary struct {
	Titles  int       `json:"titles"`
	Items   int       `json:"items"`
	Updated time.Time `json:"updated"`
	// with the consoles: the games the library has something newer of (an update, or a DLC the
	// console lacks), and the size of the files that bring them up to date; missing while the list
	// of files is being made, and with the network install off
	Outdated     *int   `json:"outdated,omitempty"`
	ToUpdateSize *int64 `json:"toUpdateSize,omitempty"`
}

// netConsoleRow is a console of the user, for the web.
type netConsoleRow struct {
	Id        string               `json:"id"`
	Name      string               `json:"name"`
	Waiting   int                  `json:"waiting"`
	Inventory *netInventorySummary `json:"inventory,omitempty"`
	// the system of the console, when it told it
	System *netConsoleFacts `json:"system,omitempty"`
	// for the page of a game: what of it is installed on the console
	Installed *netGameOnConsole `json:"installed,omitempty"`
	// and what NXDock chose for it on the console: its language and the cheats turned on
	Prefs *netGamePrefs `json:"prefs,omitempty"`
}

// netGameOnConsole is a game installed on a console: its newest version, where, and its DLC.
type netGameOnConsole struct {
	Version int    `json:"version"`
	Storage string `json:"storage,omitempty"`
	Dlc     int    `json:"dlc"`
}

// netGamePrefix is the key that groups a title with its game, as the library has it.
func netGamePrefix(titleId string) string {
	prefix, err := db.TitleIDPrefix(strings.ToLower(titleId))
	if err != nil {
		return ""
	}
	return prefix
}

func summarizeNetInventory(inventory *netInventory) *netInventorySummary {
	games := map[string]bool{}
	for _, item := range inventory.Items {
		if prefix := netGamePrefix(item.TitleId); prefix != "" {
			games[prefix] = true
		}
	}
	return &netInventorySummary{Titles: len(games), Items: len(inventory.Items), Updated: inventory.Updated}
}

// netGameInInventory is what of a game (by its prefix) is installed on a console, if anything.
func netGameInInventory(inventory *netInventory, prefix string) *netGameOnConsole {
	var found *netGameOnConsole
	for _, item := range inventory.Items {
		if netGamePrefix(item.TitleId) != prefix {
			continue
		}
		if found == nil {
			found = &netGameOnConsole{}
		}
		switch item.Type {
		case "dlc":
			found.Dlc++
		case "game":
			if item.Storage != "" {
				found.Storage = item.Storage
			}
			found.Version = max(found.Version, item.Version)
		default:
			if found.Storage == "" {
				found.Storage = item.Storage
			}
			found.Version = max(found.Version, item.Version)
		}
	}
	return found
}

// netConsoleRows are the consoles of the user, with what is known to be installed on them; with a
// prefix, what of that game. counted adds what the library has newer for each, when the list of
// files is made in time (see netConsolesCountWait).
func (web *Web) netConsoleRows(user string, prefix string, counted bool) []netConsoleRow {
	rows := []netConsoleRow{}
	var kept []netFile
	listed, ready := false, false
	for _, key := range web.netUserConsoles(user) {
		row := netConsoleRow{Id: key.ID, Name: key.Name, Waiting: web.netPushes.waiting(key.ID)}
		if inventory, ok := web.readNetInventory(key.ID); ok {
			row.Inventory = summarizeNetInventory(inventory)
			row.System = inventory.System
			if prefix != "" {
				row.Installed = netGameInInventory(inventory, prefix)
			}
			if counted && !listed {
				listed = true
				kept, _, ready = web.netFilesReady(settings.ReadSettings(web.dataFolder).NetInstall, netConsolesCountWait)
			}
			if ready {
				switchDB, _ := web.state.get()
				games, files := compareNetConsole(inventory, kept, switchDB)
				countNetConsole(row.Inventory, games, files)
			}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool { return strings.ToLower(rows[i].Name) < strings.ToLower(rows[j].Name) })
	return rows
}

// handleNetConsoles gives the consoles of the user, with what is installed on them and, with the
// network install on, what the library has newer for them.
func (web *Web) handleNetConsoles(w http.ResponseWriter, r *http.Request) {
	enabled := netInstallEnabled(settings.ReadSettings(web.dataFolder))
	rows := []netConsoleRow{}
	if principal, ok := consoleOwner(r); ok {
		rows = web.netConsoleRows(principal.Name, "", enabled)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled, "consoles": rows})
}

// netGameFile is a file of a game that may be sent to a console.
type netGameFile struct {
	Id      string `json:"id"`
	Kind    string `json:"kind"`
	Version int    `json:"version"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	// ticked at first: the game and its newest update, as what the console has is not known
	Checked bool `json:"checked"`
	// what Compressed sends: its size (0 while not known), an NSP compressed first, or a file
	// compressed already or a game card, sent as it is
	CompressedSize int64 `json:"compressedSize"`
	CompressFirst  bool  `json:"compressFirst"`
	AsIs           bool  `json:"asIs"`
	// the firmware it needs (18.1.0), so the dialog warns of a console with an older one
	RequiredFirmware string `json:"requiredFirmware,omitempty"`
}

// handleNetGame gives, for the page of a game, the consoles of the user with what of the game is
// installed on them, and the files of the game that may be sent.
func (web *Web) handleNetGame(w http.ResponseWriter, r *http.Request) {
	appSettings := settings.ReadSettings(web.dataFolder)
	answer := map[string]any{"enabled": netInstallEnabled(appSettings), "consoles": []netConsoleRow{}, "files": []netGameFile{}}
	w.Header().Set("Cache-Control", "no-store")
	principal, ok := consoleOwner(r)
	prefix := netGamePrefix(mux.Vars(r)["titleId"])
	if !ok || prefix == "" {
		writeJSON(w, http.StatusOK, answer)
		return
	}
	consoles := web.netConsoleRows(principal.Name, prefix, false)
	prefs := web.netUserGamePrefs(principal.Name, mux.Vars(r)["titleId"])
	for i := range consoles {
		consoles[i].Prefs = prefs[consoles[i].Id]
	}
	answer["consoles"] = consoles
	if len(consoles) == 0 {
		writeJSON(w, http.StatusOK, answer)
		return
	}
	kept, _ := web.netFilesKept(appSettings.NetInstall)
	files := []netGameFile{}
	newest := -1
	for _, file := range kept {
		if file.gameKey == prefix && file.kind == netFolderUpdates {
			newest = max(newest, file.version)
		}
	}
	for _, file := range kept {
		if file.gameKey != prefix {
			continue
		}
		kind := netCatalogKinds[file.kind]
		entry := netGameFile{Id: file.id, Kind: kind, Version: file.version, Name: netPushName(file), Size: file.size,
			Checked: kind == "game" || (kind == "update" && file.version == newest), RequiredFirmware: firmwareVersion(file.requiredSystem)}
		switch netSendModeOf(file) {
		case netSendNative:
			entry.CompressedSize, _, _ = netNativeOf(file)
		case netSendPrepare:
			if _, copied, ok := web.netSendFresh(file); ok {
				entry.CompressedSize = copied.Size()
			} else {
				entry.CompressFirst = true
			}
		default:
			entry.CompressedSize, entry.AsIs = file.size, true
		}
		files = append(files, entry)
	}
	order := map[string]int{"game": 0, "update": 1, "dlc": 2}
	sort.SliceStable(files, func(i, j int) bool {
		if order[files[i].Kind] != order[files[j].Kind] {
			return order[files[i].Kind] < order[files[j].Kind]
		}
		if files[i].Version != files[j].Version {
			return files[i].Version > files[j].Version
		}
		return files[i].Name < files[j].Name
	})
	answer["files"] = files
	writeJSON(w, http.StatusOK, answer)
}

// handleNetInventoryForget forgets what is installed on a console of the user.
func (web *Web) handleNetInventoryForget(w http.ResponseWriter, r *http.Request) {
	lang := web.requestLanguage(r)
	principal, ok := consoleOwner(r)
	if !ok {
		writeGlobalError(w, http.StatusForbidden, lang, errNetPushNotAllow.Error())
		return
	}
	console, ok := web.netUserConsole(principal.Name, mux.Vars(r)["id"])
	if !ok {
		writeGlobalError(w, http.StatusNotFound, lang, errNetPushConsole.Error())
		return
	}
	if err := web.netInventoryForget(console.ID); err != nil {
		writeGlobalError(w, http.StatusInternalServerError, lang, "Error!")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": "forgotten"})
}

// handleNetPush adds the paths of sending to a console and of what is installed on it.
func (web *Web) handleNetPush() {
	web.router.HandleFunc(netInstallPushWait, web.handleNetPushWait).Methods(http.MethodGet)
	web.router.HandleFunc(netInstallPushAnswer, web.handleNetPushAnswer).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallInventory, web.handleNetInventory).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallPushSend, web.handleNetPushSend).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallConsoles, web.handleNetConsoles).Methods(http.MethodGet)
	web.router.HandleFunc(netInstallConsoles+"/{id:[0-9a-f]{16}}", web.handleNetConsoleDetail).Methods(http.MethodGet)
	web.router.HandleFunc(netInstallConsoles+"/{id:[0-9a-f]{16}}/update", web.handleNetConsoleUpdate).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallConsoles+"/{id:[0-9a-f]{16}}/games", web.handleNetBatch).Methods(http.MethodGet)
	web.router.HandleFunc(netInstallConsoles+"/{id:[0-9a-f]{16}}/games", web.handleNetBatchSend).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallConsoles+"/{id:[0-9a-f]{16}}/remove", web.handleNetConsoleRemove).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallConsoles+"/{id:[0-9a-f]{16}}/verify", web.handleNetConsoleVerify).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallConsoles+"/{id:[0-9a-f]{16}}/verify/stop", web.handleNetConsoleVerifyStop).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallConsoles+"/{id:[0-9a-f]{16}}/repair", web.handleNetConsoleRepair).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallConsoles+"/{id:[0-9a-f]{16}}/prepare", web.handleNetConsolePrepare).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallVerifyResult, web.handleNetVerifyResult).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallOthers, web.handleNetOthers).Methods(http.MethodGet)
	web.router.HandleFunc(netInstallAsks, web.handleNetAsks).Methods(http.MethodGet, http.MethodPost)
	web.router.HandleFunc(netAsksApi, web.handleNetAskList).Methods(http.MethodGet)
	web.router.HandleFunc(netAsksApi+"/{id:[0-9a-f]{16}}/{titleId:[0-9A-Fa-f]{16}}", web.handleNetAskDecide).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallPrefs, web.handleNetPrefsSet).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallPrefs+"/{titleId:[0-9A-Fa-f]{16}}", web.handleNetPrefsGet).Methods(http.MethodGet)
	web.router.HandleFunc(netInstallGame+"{titleId:[0-9A-Fa-f]{16}}", web.handleNetGame).Methods(http.MethodGet)
	web.router.HandleFunc(netInventoryForgetPrefix+"{id:[0-9a-f]{16}}", web.handleNetInventoryForget).Methods(http.MethodDelete)
	web.router.PathPrefix(netInstallCompressed).HandlerFunc(web.handleNetCompressed).Methods(http.MethodGet, http.MethodHead)
	// what the last run of the app made to send no longer waits for anything
	web.netCopySweep(true)
}
