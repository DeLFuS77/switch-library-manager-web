package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/activity"
)

// Getting a console ready as another one is: the same games, updates and DLC.
//
//   - GET /install/consoles/others gives the console the other consoles of its user, with what is
//     installed on each as it told it last, so NXDock offers "Get this console ready" from one of
//     them. The saves go through /install/saves as always.
//   - On the page Consoles, Pass to another console asks a console of the user to get ready as the
//     one of the card: POST /api/install/consoles/{id}/prepare with {"to": the id of the other
//     console} sends it an item with "action": "prepare", "from": the id of the console of the card
//     and "name": its name. NXDock opens Get this console ready with it.

const netInstallOthers = NET_INSTALL_PREFIX + "consoles/others"

var errNetPrepareTarget = errors.New("Choose another of your consoles.")

// netOtherItem is a title installed on another console, as NXDock reads it.
type netOtherItem struct {
	TitleId string `json:"titleId"`
	Type    string `json:"type"`
	Version int    `json:"version"`
}

// netOtherConsole is another console of the user, with what is installed on it ("when" is when it
// told it, seconds since 1970; 0 when it never did).
type netOtherConsole struct {
	Id    string         `json:"id"`
	Name  string         `json:"name"`
	When  int64          `json:"when"`
	Items []netOtherItem `json:"items"`
}

// handleNetOthers gives the console the other consoles of its user.
func (web *Web) handleNetOthers(w http.ResponseWriter, r *http.Request) {
	if _, ok := web.netInstallGate(w, r); !ok {
		return
	}
	key, ok := netConsoleKey(w, r)
	if !ok {
		return
	}
	others := []netOtherConsole{}
	for _, console := range web.netUserConsoles(key.Name) {
		if console.ID == key.KeyID {
			continue
		}
		other := netOtherConsole{Id: console.ID, Name: console.Name, Items: []netOtherItem{}}
		if inventory, told := web.readNetInventory(console.ID); told {
			other.When = inventory.Updated.Unix()
			for _, item := range inventory.Items {
				other.Items = append(other.Items, netOtherItem{TitleId: item.TitleId, Type: item.Type, Version: item.Version})
			}
		}
		others = append(others, other)
	}
	sort.SliceStable(others, func(i, j int) bool { return strings.ToLower(others[i].Name) < strings.ToLower(others[j].Name) })
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, others)
}

// handleNetConsolePrepare asks another console of the user to get ready as the one of the path.
func (web *Web) handleNetConsolePrepare(w http.ResponseWriter, r *http.Request) {
	principal, source, lang, ok := web.netAskConsole(w, r)
	if !ok {
		return
	}
	var body struct {
		To string `json:"to"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	target, found := web.netUserConsole(principal.Name, body.To)
	if err != nil || !found || target.ID == source.ID {
		writeGlobalError(w, http.StatusBadRequest, lang, errNetPrepareTarget.Error())
		return
	}
	// asked already from this console: once is enough
	for _, push := range web.netPushes.asked(target.ID, netPushPrepare) {
		if push.item.From == source.ID {
			writeJSON(w, http.StatusOK, map[string]any{"state": "asked", "console": target.Name})
			return
		}
	}
	if web.netPushes.waiting(target.ID)+web.netCopyWaits.count(target.ID) >= netPushMax {
		writeGlobalError(w, http.StatusTooManyRequests, lang, errNetPushFull.Error())
		return
	}
	push := netAskPush(target, principal.Name, netPushItem{Action: netPushPrepare, From: source.ID, Name: source.Name})
	if err := web.netPushes.add([]*netPush{push}); err != nil {
		writeGlobalError(w, http.StatusTooManyRequests, lang, err.Error())
		return
	}
	web.sugarLogger.Infof("Network install: %s asked the console %s to get ready as %s", principal.Name, target.Name, source.Name)
	if !isDemoMode() {
		web.activities().Add(activity.Entry{Time: time.Now(), User: principal.Name, Action: activity.ACTION_NET_PREPARE,
			Detail: quotedKeyName(source.Name) + " → " + quotedKeyName(target.Name), IP: clientIp(r)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": "asked", "console": target.Name})
}
