package web

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"github.com/gorilla/mux"
)

// The cheats of a game for the console: GET /install/cheats/{titleId}?version=N, or ?build= with
// the build ID the console reads from the game running. It answers the build ID, the names of the
// cheats and their text file, as Atmosphère reads it (contents/<title ID>/cheats/<build ID>.txt),
// or 404 {"error": "no cheats"}. Without a version or a build, the version the library has.

const netInstallCheats = NET_INSTALL_PREFIX + "cheats/"

// How many cheats the games of a console have, all asked at once: POST /install/cheats with each
// game and the version installed. Only the games with cheats are answered: with how many for that
// version, or, without any, with the versions there are cheats for.

const (
	netInstallCheatsList = NET_INSTALL_PREFIX + "cheats"
	netCheatsListMax     = 5000
	netCheatsListMaxBody = 1 << 20
)

// netCheatsAsked is a game of the console and the version installed there.
type netCheatsAsked struct {
	TitleId string `json:"titleId"`
	Version int    `json:"version"`
}

// netCheatsCount is what the list of games of the console says of one.
type netCheatsCount struct {
	TitleId string `json:"titleId"`
	// the switches the console shows for the version installed
	Cheats int `json:"cheats"`
	// without any, the versions with cheats, oldest first
	Others []int `json:"others,omitempty"`
}

var netBuildIdPattern = regexp.MustCompile(`^[0-9A-F]{16}$`)

// netCheats is the answer of the cheats of a game.
type netCheats struct {
	TitleId string `json:"title_id"`
	// the version of the build, null when the database does not know it
	Version *int     `json:"version"`
	BuildId string   `json:"build_id"`
	Names   []string `json:"names"`
	Text    string   `json:"text"`
}

// netCheatsGame is the title ID the cheats are kept under: the one of the game, also for its update.
func netCheatsGame(titleId string) string {
	titleId = strings.ToUpper(titleId)
	if strings.HasSuffix(titleId, "800") {
		return titleId[:13] + "000"
	}
	return titleId
}

// netCheatsVersion is the version of a build of a game, if the database knows it.
func netCheatsVersion(cheats *cheatsDB, titleId string, build string) *int {
	for _, known := range []map[string]map[int]string{cheats.builds, cheats.read} {
		for version, other := range known[titleId] {
			if strings.EqualFold(other, build) {
				found := version
				return &found
			}
		}
	}
	return nil
}

// handleNetCheats gives the cheats of a version, or of a build, of a game.
func (web *Web) handleNetCheats(w http.ResponseWriter, r *http.Request) {
	if _, ok := web.netInstallGate(w, r); !ok {
		return
	}
	titleId := netCheatsGame(mux.Vars(r)["titleId"])
	query := r.URL.Query()
	answer := netCheats{TitleId: titleId, Names: []string{}}
	cheats := web.cheats()
	switch {
	case query.Get("build") != "":
		answer.BuildId = strings.ToUpper(strings.TrimSpace(query.Get("build")))
		if !netBuildIdPattern.MatchString(answer.BuildId) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the build ID is 16 hexadecimal digits"})
			return
		}
		if cheats != nil {
			answer.Version = netCheatsVersion(cheats, titleId, answer.BuildId)
		}
	default:
		version := 0
		if value := strings.TrimSpace(query.Get("version")); value != "" {
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the version is a number"})
				return
			}
			version = parsed
		} else {
			// the version the library has, as its page shows the cheats
			_, localDB := web.state.get()
			if local := findLocalTitle(localDB, titleId); local != nil {
				version = local.LatestUpdate
			}
		}
		answer.Version = &version
		answer.BuildId = cheats.buildID(titleId, version)
		if answer.BuildId == "" {
			// not in the database: read from the file the library has of that version
			answer.BuildId = web.netBuildFromFile(titleId, version)
		}
	}
	text := ""
	if answer.BuildId != "" {
		text, _ = cheats.text(titleId, answer.BuildId)
	}
	w.Header().Set("Cache-Control", "no-store")
	if text == "" {
		// the build ID goes also without cheats: the console compares it with the cheats and mods
		// it has before an update (19A)
		missing := map[string]any{"error": "no cheats"}
		if answer.BuildId != "" {
			missing["build_id"] = answer.BuildId
		}
		if answer.Version != nil {
			missing["version"] = *answer.Version
		}
		writeJSON(w, http.StatusNotFound, missing)
		return
	}
	answer.Text, answer.Names = text, cheatNames(text)
	writeJSON(w, http.StatusOK, answer)
}

// cheatSwitches is how many cheats of a text file are turned on and off one by one, as the console
// counts them: neither the master code nor the line that names the game is one.
func cheatSwitches(text string) int {
	count := 0
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[") {
			continue
		}
		name, _, closed := strings.Cut(line[1:], "]")
		upper := strings.ToUpper(name)
		if closed && name != "" && !strings.Contains(upper, "BID:") && !strings.Contains(upper, "TID:") {
			count++
		}
	}
	return count
}

// handleNetCheatsList tells how many cheats the games of a console have.
func (web *Web) handleNetCheatsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := web.netInstallGate(w, r); !ok {
		return
	}
	var body struct {
		Games []netCheatsAsked `json:"games"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, netCheatsListMaxBody)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "the games of the console, as JSON"})
		return
	}
	if len(body.Games) > netCheatsListMax {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "at most 5000 games"})
		return
	}
	cheats := web.cheats()
	games, seen := []netCheatsCount{}, map[string]bool{}
	for _, asked := range body.Games {
		if !netTitleIdPattern.MatchString(strings.ToUpper(asked.TitleId)) {
			continue
		}
		id := netCheatsGame(asked.TitleId)
		if seen[id] || !cheats.hasAny(id) {
			continue
		}
		seen[id] = true
		game := netCheatsCount{TitleId: id}
		if build := cheats.buildID(id, asked.Version); build != "" {
			text, _ := cheats.text(id, build)
			game.Cheats = cheatSwitches(text)
		}
		if game.Cheats == 0 {
			if game.Others = cheats.versionsWithCheats(id); len(game.Others) == 0 {
				continue
			}
		}
		games = append(games, game)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"games": games})
}

// netBuildFromFile is the build ID of a version of a game read from the file the library has of
// it (the game, or that update), when the database of versions does not know it; "" when there
// is no such file or it cannot be read (the keys are needed).
func (web *Web) netBuildFromFile(titleId string, version int) string {
	_, localDB := web.state.get()
	local := findLocalTitle(localDB, titleId)
	if local == nil {
		return ""
	}
	file, programId := local.File, titleId
	if version > 0 {
		update, ok := local.Updates[version]
		if !ok {
			return ""
		}
		file = update
		if update.Metadata != nil {
			programId = strings.ToUpper(update.Metadata.TitleId)
		}
	}
	build, err := switchfs.ReadBuildID(filepath.Join(file.ExtendedInfo.BaseFolder, file.ExtendedInfo.FileName), programId)
	if err != nil {
		return ""
	}
	return build
}

// handleNetCheatsPaths adds the paths of the cheats for the console.
func (web *Web) handleNetCheatsPaths() {
	web.router.HandleFunc(netInstallCheatsList, web.handleNetCheatsList).Methods(http.MethodPost)
	web.router.HandleFunc(netInstallCheats+"{titleId:[0-9A-Fa-f]{16}}", web.handleNetCheats).Methods(http.MethodGet)
}
