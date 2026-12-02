package web

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/dtrunk90/switch-library-manager-web/internal/jukebox"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"github.com/gorilla/mux"
)

// the room the tracks of the jukebox may take in the data folder
const jukeboxCacheLimit = 500 << 20

// at most this many games go to the full-screen jukebox
const jukeboxMaxGames = 2000

// jukeboxChoosePath is where a track of a game is chosen: editors may choose too
const jukeboxChoosePath = "/api/jukebox/choose"

// JukeboxPageData is the full-screen jukebox: the games of a list of the Library, with their covers.
type JukeboxPageData struct {
	GlobalPageData
	Filter  *TitleItemFilter
	BackUrl string
	Games   []jukeboxGame
	// the filters of the list, as words, to tell where the games come from
	Parts []string
}

type jukeboxGame struct {
	Id    string `json:"id"`
	Name  string `json:"name"`
	Cover string `json:"cover,omitempty"`
}

// jukeboxState is what the page of a game and the jukebox learn of a game.
type jukeboxState struct {
	Status string         `json:"status"`
	Track  *jukeboxTrack  `json:"track,omitempty"`
	Tracks []jukeboxTrack `json:"tracks,omitempty"`
	Chosen int            `json:"chosen"`
	// the track was chosen by the user, not picked by the jukebox
	Picked bool           `json:"picked"`
	Error  string         `json:"error,omitempty"`
	Audio  string         `json:"audio,omitempty"`
	Format *jukeboxFormat `json:"format,omitempty"`
}

type jukeboxTrack struct {
	Id        int     `json:"id"`
	Name      string  `json:"name"`
	Seconds   float64 `json:"seconds"`
	Loop      bool    `json:"loop"`
	LoopStart float64 `json:"loopStart,omitempty"`
	LoopEnd   float64 `json:"loopEnd,omitempty"`
	Score     float64 `json:"score"`
	// the file of the game it comes from, without its folders
	File string `json:"file"`
}

type jukeboxFormat struct {
	Kind     string `json:"kind"`
	Codec    string `json:"codec"`
	Channels int    `json:"channels"`
}

// jukebox is the jukebox of the library: the tracks it makes stay in the data folder.
func (web *Web) jukebox() *jukebox.Manager {
	web.jukeboxOnce.Do(func() {
		var tools jukebox.Tools
		var toolsOnce sync.Once
		web.jukeboxManager = jukebox.NewManager(filepath.Join(web.dataFolder, "jukebox"), jukeboxCacheLimit, web.openJukeboxGame, func() jukebox.Tools {
			toolsOnce.Do(func() { tools = jukebox.FindTools() })
			return tools
		})
		web.jukeboxManager.Busy = web.filesBusy
		web.jukeboxManager.Clean()
	})
	return web.jukeboxManager
}

// openJukeboxGame opens the RomFS of a game of the library, with its newest update.
func (web *Web) openJukeboxGame(ctx context.Context, titleID string) (*switchfs.GameRomfs, error) {
	if !settings.IsKeysFileAvailable() {
		return nil, errors.New("there is no prod.keys")
	}
	_, localDB := web.state.get()
	game := findLocalTitle(localDB, titleID)
	if game == nil || !game.BaseExist {
		return nil, errors.New("the game is not in the library")
	}
	base := compressedSinceScan(game.File.ExtendedInfo)
	basePath := filepath.Join(base.BaseFolder, base.FileName)
	if web.linksIntoData(basePath) {
		return nil, errors.New("the game is not in the library")
	}
	update := ""
	if u, ok := game.Updates[game.LatestUpdate]; ok && game.LatestUpdate > 0 {
		info := compressedSinceScan(u.ExtendedInfo)
		if p := filepath.Join(info.BaseFolder, info.FileName); !web.linksIntoData(p) {
			if _, err := os.Stat(p); err == nil {
				update = p
			}
		}
	}
	id, err := strconv.ParseUint(titleID, 16, 64)
	if err != nil {
		return nil, err
	}
	return jukebox.OpenGame(ctx, basePath, update, id)
}

func jukeboxStateOf(s jukebox.State, titleID string) jukeboxState {
	out := jukeboxState{Status: s.Status, Chosen: -1, Error: s.Error}
	if s.Info != nil {
		out.Chosen = s.Info.Chosen
		out.Picked = s.Info.Chosen >= 0
		for _, t := range s.Info.Tracks {
			out.Tracks = append(out.Tracks, jukeboxTrackOf(t))
		}
	}
	if s.Track != nil {
		t := jukeboxTrackOf(*s.Track)
		out.Track = &t
		out.Format = &jukeboxFormat{Kind: s.Track.Source.Kind, Codec: s.Track.Codec, Channels: s.Track.Channels}
		if out.Chosen < 0 {
			out.Chosen = s.Track.ID
		}
	} else if s.Info != nil {
		if cur := s.Info.Current(); cur != nil && out.Chosen < 0 {
			out.Chosen = cur.ID
		}
	}
	if s.Status == jukebox.StatusReady {
		out.Audio = "/api/jukebox/" + titleID + "/audio?t=" + strconv.Itoa(s.Track.ID)
	}
	return out
}

func jukeboxTrackOf(t jukebox.Track) jukeboxTrack {
	file := t.Source.Path
	if i := strings.LastIndex(file, "/"); i >= 0 {
		file = file[i+1:]
	}
	return jukeboxTrack{Id: t.ID, Name: t.Name, Seconds: math.Round(t.Seconds*100) / 100, Loop: t.Loop,
		LoopStart: math.Round(t.LoopStart*1000) / 1000, LoopEnd: math.Round(t.LoopEnd*1000) / 1000, Score: t.Score, File: file}
}

// jukeboxTitleID is the title ID of a request in the form of the cache, if it is one.
func jukeboxTitleID(s string) (string, bool) {
	s = strings.ToUpper(s)
	return s, jukebox.ValidTitleID(s)
}

func (web *Web) HandleJukebox() {
	// what the jukebox knows of a game; it begins to make its track unless ?start=0
	web.router.HandleFunc("/api/jukebox/{titleId}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := jukeboxTitleID(mux.Vars(r)["titleId"])
		if !ok {
			http.NotFound(w, r)
			return
		}
		state := web.jukebox().Get(id, r.URL.Query().Get("start") != "0")
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, jukeboxStateOf(state, id))
	}).Methods("GET")

	// the track of a game, once it is made
	web.router.HandleFunc("/api/jukebox/{titleId}/audio", func(w http.ResponseWriter, r *http.Request) {
		id, ok := jukeboxTitleID(mux.Vars(r)["titleId"])
		if !ok {
			http.NotFound(w, r)
			return
		}
		state := web.jukebox().Get(id, false)
		if state.Status != jukebox.StatusReady || state.Audio == "" {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(state.Audio)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(state.Audio, ".opus") {
			w.Header().Set("Content-Type", "audio/ogg; codecs=opus")
		} else {
			w.Header().Set("Content-Type", "audio/wav")
		}
		w.Header().Set("Cache-Control", "private, max-age=3600")
		http.ServeContent(w, r, filepath.Base(state.Audio), st.ModTime(), f)
	}).Methods("GET", "HEAD")

	// the track a game plays from now on
	web.router.HandleFunc(jukeboxChoosePath, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TitleId string `json:"titleId"`
			Track   int    `json:"track"`
		}
		lang := web.requestLanguage(r)
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			writeGlobalError(w, http.StatusBadRequest, lang, "Invalid request")
			return
		}
		id, ok := jukeboxTitleID(body.TitleId)
		if !ok {
			writeGlobalError(w, http.StatusBadRequest, lang, "Invalid request")
			return
		}
		state, err := web.jukebox().Choose(id, body.Track)
		if err != nil {
			writeGlobalError(w, http.StatusBadRequest, lang, "Invalid request")
			return
		}
		writeJSON(w, http.StatusOK, jukeboxStateOf(state, id))
	}).Methods("POST")

	web.HandleFiltered("/jukebox.html", func(filter *TitleItemFilter, lang string) any {
		return web.jukeboxPage(filter, lang)
	}, web.embedFS, "resources/layout.html", "resources/pages/jukebox.html")
}

// jukeboxPage lists the games of a list of the Library that are in it, in its order.
func (web *Web) jukeboxPage(filter *TitleItemFilter, lang string) JukeboxPageData {
	chosen := *filter
	all := *filter
	all.Page, all.PerPage = 1, math.MaxInt32
	data := JukeboxPageData{GlobalPageData: web.globalPageData("jukebox"), Filter: &chosen}
	items, _, _ := web.getLibraryWithFacets(&all, lang)
	data.BackUrl = "/index.html?" + chosen.query().Encode()
	// the games whose base game is in the folders: the music is read from it
	bases := map[string]bool{}
	if _, localDB := web.state.get(); localDB != nil {
		for _, g := range localDB.TitlesMap {
			if g.BaseExist && g.File.Metadata != nil {
				bases[strings.ToUpper(g.File.Metadata.TitleId)] = true
			}
		}
	}
	data.Games = make([]jukeboxGame, 0, len(items))
	for _, item := range items {
		if item.Missing || len(data.Games) >= jukeboxMaxGames || !bases[strings.ToUpper(item.Id)] {
			continue
		}
		game := jukeboxGame{Id: strings.ToUpper(item.Id), Name: item.Name}
		if item.ImageUrl != "" {
			game.Cover = item.ImageUrl
		}
		data.Games = append(data.Games, game)
	}
	if chosen.Keyword != "" {
		data.Parts = append(data.Parts, "“"+chosen.Keyword+"”")
	}
	if chosen.Collection != "" {
		data.Parts = append(data.Parts, chosen.Collection)
	}
	return data
}
