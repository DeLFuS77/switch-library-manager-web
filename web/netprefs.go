package web

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
	"github.com/gorilla/mux"
)

// What NXDock remembers of each game on each console: the language and the region the game starts
// with, and the cheats turned on.
//
//   - POST /install/prefs with {"titleId", "key" (language, region or cheats), "value"} keeps a
//     choice of the console. "" is a choice too: as the console has it, or no cheats.
//   - GET /install/prefs/{TID16} gives the choices of the game: the ones of this console, and for
//     a key it never set, the newest one any other console of the same user set. A key never set
//     on any of them is not given, so NXDock tells a choice from nothing chosen.
//
// They are kept in console-prefs.json of the data folder, by user, game and console. The page of
// a game shows them, console by console (On your consoles).

const (
	netInstallPrefs = NET_INSTALL_PREFIX + "prefs"
	// the file of the data folder they are kept in
	netPrefsFile = "console-prefs.json"
	// the cheats turned on of a game at most, and the longest name of one
	netPrefsCheatsMax    = 200
	netPrefsCheatNameMax = 200
	// the games a user keeps choices of at most: the ones set longest ago go first
	netPrefsGamesMax = 5000
)

// the keys a console keeps, and the regions it may choose
const (
	netPrefLanguage = "language"
	netPrefRegion   = "region"
	netPrefCheats   = "cheats"
)

var (
	netPrefRegions = map[string]bool{"": true, "jpn": true, "usa": true, "eur": true, "aus": true, "chn": true, "kor": true, "twn": true}
	// a language as Atmosphère names it: en-US, ja, zh-Hans, es-419
	netPrefLanguagePattern = regexp.MustCompile(`^[a-z]{2,3}(-[A-Za-z0-9]{2,4})?$`)
)

// netPrefValue is a choice of a console, and when it made it.
type netPrefValue struct {
	Value string    `json:"value"`
	When  time.Time `json:"when"`
}

// netPrefsStore is console-prefs.json: by user (in lower case), the title ID of the game, the id of
// the key of the console and the key of the choice.
type netPrefsStore struct {
	Users map[string]map[string]map[string]map[string]netPrefValue `json:"users"`
}

func (web *Web) netPrefsPath() string {
	return filepath.Join(web.dataFolder, netPrefsFile)
}

// readNetPrefs reads the choices kept; empty when there are none.
func (web *Web) readNetPrefs() netPrefsStore {
	store := netPrefsStore{}
	if data, ok := durable.ReadStore(web.netPrefsPath()); ok {
		durable.ParseStore(web.netPrefsPath(), data, &store)
	}
	if store.Users == nil {
		store.Users = map[string]map[string]map[string]map[string]netPrefValue{}
	}
	return store
}

// netPrefValueOf cleans a choice told by a console, or tells it is not one.
func netPrefValueOf(key string, value string) (string, bool) {
	value = strings.TrimSpace(value)
	switch key {
	case netPrefLanguage:
		return value, value == "" || netPrefLanguagePattern.MatchString(value)
	case netPrefRegion:
		value = strings.ToLower(value)
		return value, netPrefRegions[value]
	case netPrefCheats:
		names := netPrefCheatNames(value)
		if len(names) > netPrefsCheatsMax {
			return "", false
		}
		for _, name := range names {
			if len([]rune(name)) > netPrefsCheatNameMax || strings.IndexFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7F }) >= 0 {
				return "", false
			}
		}
		return strings.Join(names, "\n"), true
	}
	return "", false
}

// netPrefCheatNames are the names of the cheats turned on, one per line; none for "".
func netPrefCheatNames(value string) []string {
	names := []string{}
	for _, line := range strings.Split(strings.ReplaceAll(value, "\r\n", "\n"), "\n") {
		if name := strings.TrimSpace(line); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// handleNetPrefsSet keeps a choice a console made for a game.
func (web *Web) handleNetPrefsSet(w http.ResponseWriter, r *http.Request) {
	if _, ok := web.netInstallGate(w, r); !ok {
		return
	}
	key, ok := netConsoleKey(w, r)
	if !ok {
		return
	}
	var body struct {
		TitleId string `json:"titleId"`
		Key     string `json:"key"`
		Value   string `json:"value"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		http.Error(w, "the title ID, the key and the value, as JSON", http.StatusBadRequest)
		return
	}
	titleId := strings.ToUpper(strings.TrimSpace(body.TitleId))
	if !netTitleIdPattern.MatchString(titleId) {
		http.Error(w, "the title ID of the game, 16 hexadecimal digits", http.StatusBadRequest)
		return
	}
	value, ok := netPrefValueOf(body.Key, body.Value)
	if !ok {
		http.Error(w, "language, region or cheats, with a value of that kind", http.StatusBadRequest)
		return
	}
	user := strings.ToLower(key.Name)
	web.netPrefs.Lock()
	defer web.netPrefs.Unlock()
	store := web.readNetPrefs()
	games := store.Users[user]
	if games == nil {
		games = map[string]map[string]map[string]netPrefValue{}
		store.Users[user] = games
	}
	consoles := games[titleId]
	if consoles == nil {
		consoles = map[string]map[string]netPrefValue{}
		games[titleId] = consoles
	}
	if consoles[key.KeyID] == nil {
		consoles[key.KeyID] = map[string]netPrefValue{}
	}
	consoles[key.KeyID][body.Key] = netPrefValue{Value: value, When: time.Now().UTC()}
	netPrefsTrim(games)
	data, err := json.Marshal(store)
	if err == nil {
		err = durable.WriteFile(web.netPrefsPath(), data)
	}
	if err != nil {
		web.sugarLogger.Warnf("Network install: the choices of the console %s could not be kept: %v", key.KeyName, err)
		http.Error(w, "could not keep the choice", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": "kept"})
}

// netPrefsTrim leaves out the games set longest ago, past the most kept of a user.
func netPrefsTrim(games map[string]map[string]map[string]netPrefValue) {
	for len(games) > netPrefsGamesMax {
		oldest, oldestWhen := "", time.Time{}
		for titleId, consoles := range games {
			newest := time.Time{}
			for _, values := range consoles {
				for _, value := range values {
					if value.When.After(newest) {
						newest = value.When
					}
				}
			}
			if oldest == "" || newest.Before(oldestWhen) {
				oldest, oldestWhen = titleId, newest
			}
		}
		delete(games, oldest)
	}
}

// netPrefsOf are the choices of a game for a console: its own, else the newest of the other
// consoles of the user, key by key; the keys never set are left out.
func netPrefsOf(consoles map[string]map[string]netPrefValue, keyId string) map[string]netPrefValue {
	chosen := map[string]netPrefValue{}
	for key, value := range consoles[keyId] {
		chosen[key] = value
	}
	for id, values := range consoles {
		if id == keyId {
			continue
		}
		for key, value := range values {
			if _, own := consoles[keyId][key]; own {
				continue
			}
			if known, ok := chosen[key]; !ok || value.When.After(known.When) {
				chosen[key] = value
			}
		}
	}
	return chosen
}

// netPrefsAnswer is the choices as NXDock reads them: the cheats as a list.
func netPrefsAnswer(chosen map[string]netPrefValue) map[string]any {
	answer := map[string]any{}
	for key, value := range chosen {
		if key == netPrefCheats {
			answer[key] = netPrefCheatNames(value.Value)
			continue
		}
		answer[key] = value.Value
	}
	return answer
}

// handleNetPrefsGet gives the choices of a game for the console that asks.
func (web *Web) handleNetPrefsGet(w http.ResponseWriter, r *http.Request) {
	if _, ok := web.netInstallGate(w, r); !ok {
		return
	}
	key, ok := netConsoleKey(w, r)
	if !ok {
		return
	}
	titleId := strings.ToUpper(mux.Vars(r)["titleId"])
	web.netPrefs.Lock()
	store := web.readNetPrefs()
	web.netPrefs.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, netPrefsAnswer(netPrefsOf(store.Users[strings.ToLower(key.Name)][titleId], key.KeyID)))
}

// netGamePrefs is what a console chose for a game, for its page: the language (an Atmosphère code,
// "" as the console has it) and the cheats turned on, each when it set it.
type netGamePrefs struct {
	Language *string  `json:"language,omitempty"`
	Region   *string  `json:"region,omitempty"`
	Cheats   []string `json:"cheats,omitempty"`
	// it chose its cheats, maybe none
	CheatsSet bool `json:"cheatsSet,omitempty"`
}

// netUserGamePrefs are the choices of each console of a user for a game, by the id of its key;
// only its own.
func (web *Web) netUserGamePrefs(user string, titleId string) map[string]*netGamePrefs {
	web.netPrefs.Lock()
	store := web.readNetPrefs()
	web.netPrefs.Unlock()
	byConsole := map[string]*netGamePrefs{}
	for keyId, values := range store.Users[strings.ToLower(user)][strings.ToUpper(titleId)] {
		prefs := &netGamePrefs{}
		if value, ok := values[netPrefLanguage]; ok {
			language := value.Value
			prefs.Language = &language
		}
		if value, ok := values[netPrefRegion]; ok {
			region := value.Value
			prefs.Region = &region
		}
		if value, ok := values[netPrefCheats]; ok {
			prefs.Cheats, prefs.CheatsSet = netPrefCheatNames(value.Value), true
		}
		byConsole[keyId] = prefs
	}
	return byConsole
}
