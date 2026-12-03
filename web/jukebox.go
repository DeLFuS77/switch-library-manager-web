package web

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/dtrunk90/switch-library-manager-web/internal/jukebox"
	"github.com/dtrunk90/switch-library-manager-web/internal/userdata"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"github.com/gorilla/mux"
)

// the room the tracks of the jukebox may take in the data folder
const jukeboxCacheLimit = 500 << 20

// at most this many games go to the full-screen jukebox
const jukeboxMaxGames = 2000

// jukeboxFavoritePath is where a user likes a song or not: viewers too, as with the states of their games
const jukeboxFavoritePath = "/api/jukebox/favorite"

// JukeboxPageData is the full-screen jukebox: the games of a list of the Library, with their covers,
// and the songs the user likes among them.
type JukeboxPageData struct {
	GlobalPageData
	Filter  *TitleItemFilter
	BackUrl string
	Games   []jukeboxGame
	Songs   []jukeboxSong
	// the filters of the list, as words, to tell where the games come from
	Parts []string
}

// JukeboxStartPageData is the page of the jukebox in the menu: what to listen to.
type JukeboxStartPageData struct {
	GlobalPageData
	// games of the library whose base game is in the folders, and those known to have music
	Games     int
	WithMusic int
	// the songs the user likes
	Songs int
	// the collections that have games of the folders, with how many
	Collections []jukeboxCollection
	// the games looked at whose music the jukebox cannot read, by cause; how many are not looked
	// at yet (or still being looked at), and how far the look at them has gone
	NoMusic []jukeboxCause
	// the same games in the order of their names
	NoMusicGames []jukeboxNoMusic
	Unlooked     int
	Looking      jukebox.Looking
}

// jukeboxCause is a reason the jukebox cannot read the music of some games, with those games.
type jukeboxCause struct {
	// Cause is jukebox.CauseUnknown, jukebox.CauseNoFiles or the kind of package
	Cause string
	Games []jukeboxNoMusic
}

type jukeboxNoMusic struct {
	Cause string
	Id    string
	Name  string
	Cover string
	Files []jukeboxFile
}

type jukeboxFile struct {
	Ext  string
	Size int64
	Note string
}

type jukeboxCollection struct {
	Name  string
	Games int
}

type jukeboxGame struct {
	Id    string `json:"id"`
	Name  string `json:"name"`
	Cover string `json:"cover,omitempty"`
}

// jukeboxSong is a song a user likes, for the jukebox.
type jukeboxSong struct {
	Game  string `json:"game"`
	Track int    `json:"track"`
	Name  string `json:"name"`
}

// jukeboxState is what the page of a game and the jukebox learn of a game and of one of its tracks.
type jukeboxState struct {
	Status string        `json:"status"`
	Track  *jukeboxTrack `json:"track,omitempty"`
	// the songs, in the order they play, and the short sounds
	Songs  []jukeboxTrack `json:"songs,omitempty"`
	Sounds []jukeboxTrack `json:"sounds,omitempty"`
	Error  string         `json:"error,omitempty"`
	Audio  string         `json:"audio,omitempty"`
	Format *jukeboxFormat `json:"format,omitempty"`
	// More: more songs are still being looked for; Unread: the biggest files of a game whose
	// music was not found
	More   bool             `json:"more,omitempty"`
	Unread []jukebox.Unread `json:"unread,omitempty"`
}

type jukeboxTrack struct {
	Id        int     `json:"id"`
	Name      string  `json:"name"`
	Seconds   float64 `json:"seconds"`
	Loop      bool    `json:"loop"`
	LoopStart float64 `json:"loopStart,omitempty"`
	LoopEnd   float64 `json:"loopEnd,omitempty"`
	// the file of the game it comes from, without its folders
	File string `json:"file"`
	// in the cache, liked by the user, the one the game plays first
	Ready    bool `json:"ready,omitempty"`
	Favorite bool `json:"favorite,omitempty"`
	Main     bool `json:"main,omitempty"`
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

// songs are the songs users like in the jukebox.
func (web *Web) songs() *userdata.SongStore {
	web.songOnce.Do(func() {
		web.songStore = userdata.LoadSongs(filepath.Join(web.dataFolder, userdata.SONGS_FILENAME))
	})
	return web.songStore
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

func jukeboxStateOf(s jukebox.State, titleID string, favorites map[string]bool) jukeboxState {
	out := jukeboxState{Status: s.Status, Error: s.Error, More: s.More}
	if s.Info != nil && s.Status == jukebox.StatusNone {
		out.Unread = s.Info.Unread
	}
	main := -1
	if cur := s.Info.Current(); cur != nil {
		main = cur.ID
	}
	track := func(t jukebox.Track) jukeboxTrack {
		v := jukeboxTrackOf(t)
		v.Ready, v.Favorite, v.Main = s.Ready[t.ID], favorites[t.Key()], t.ID == main
		return v
	}
	if s.Info != nil {
		for _, t := range s.Info.Songs() {
			out.Songs = append(out.Songs, track(t))
		}
		for _, t := range s.Info.Sounds() {
			out.Sounds = append(out.Sounds, track(t))
		}
	}
	if s.Track != nil {
		t := track(*s.Track)
		out.Track = &t
		out.Format = &jukeboxFormat{Kind: s.Track.Source.Kind, Codec: s.Track.Codec, Channels: s.Track.Channels}
	}
	if s.Status == jukebox.StatusReady {
		out.Audio = "/api/jukebox/" + titleID + "/audio?t=" + strconv.Itoa(s.Track.ID)
	}
	return out
}

func jukeboxTrackOf(t jukebox.Track) jukeboxTrack {
	file := t.Source.File()
	if i := strings.LastIndex(file, "/"); i >= 0 {
		file = file[i+1:]
	}
	return jukeboxTrack{Id: t.ID, Name: t.Name, Seconds: math.Round(t.Seconds*100) / 100, Loop: t.Loop,
		LoopStart: math.Round(t.LoopStart*1000) / 1000, LoopEnd: math.Round(t.LoopEnd*1000) / 1000, File: file}
}

// jukeboxTrackParam is the track a request asks for (?t=): -1, the one the game plays first.
func jukeboxTrackParam(r *http.Request) int {
	if n, err := strconv.Atoi(r.URL.Query().Get("t")); err == nil && n >= 0 {
		return n
	}
	return -1
}

// jukeboxTitleID is the title ID of a request in the form of the cache, if it is one.
func jukeboxTitleID(s string) (string, bool) {
	s = strings.ToUpper(s)
	return s, jukebox.ValidTitleID(s)
}

func (web *Web) HandleJukebox() {
	// what the jukebox knows of a game and of one of its tracks; it begins to make the track
	// unless ?start=0
	web.router.HandleFunc("/api/jukebox/{titleId}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := jukeboxTitleID(mux.Vars(r)["titleId"])
		if !ok {
			http.NotFound(w, r)
			return
		}
		state := web.jukebox().Get(id, jukeboxTrackParam(r), r.URL.Query().Get("start") != "0")
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, jukeboxStateOf(state, id, web.songs().Of(playUser(r), id)))
	}).Methods("GET")

	// a track of a game, once it is made
	web.router.HandleFunc("/api/jukebox/{titleId}/audio", func(w http.ResponseWriter, r *http.Request) {
		id, ok := jukeboxTitleID(mux.Vars(r)["titleId"])
		if !ok {
			http.NotFound(w, r)
			return
		}
		state := web.jukebox().Get(id, jukeboxTrackParam(r), false)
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

	// a song a user likes, or not any more
	web.router.HandleFunc(jukeboxFavoritePath, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TitleId string `json:"titleId"`
			Track   int    `json:"track"`
			On      bool   `json:"on"`
		}
		lang := web.requestLanguage(r)
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			writeGlobalError(w, http.StatusBadRequest, lang, "Invalid request")
			return
		}
		id, ok := jukeboxTitleID(body.TitleId)
		if !ok || body.Track < 0 {
			writeGlobalError(w, http.StatusBadRequest, lang, "Invalid request")
			return
		}
		track := web.jukebox().Info(id).Track(body.Track)
		if track == nil || !userdata.ValidSong(track.Key(), track.Name) {
			writeGlobalError(w, http.StatusBadRequest, lang, "Invalid request")
			return
		}
		user := playUser(r)
		if err := web.songs().Set(user, id, track.Key(), track.Name, body.On); err != nil {
			writeGlobalError(w, http.StatusInternalServerError, lang, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"favorite": body.On, "count": len(web.songs().All(user))})
	}).Methods("POST")

	// the jukebox: without a list, what to listen to; with one, its music full screen
	player := web.filteredHandler("/jukebox.html", func(filter *TitleItemFilter, lang string) any {
		return web.jukeboxPage(filter, lang)
	}, web.embedFS, "resources/layout.html", "resources/pages/jukebox.html")
	start := web.mustParseTemplates(web.embedFS, "resources/layout.html", "resources/pages/jukebox-start.html")
	web.router.HandleFunc("/jukebox.html", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" {
			player.ServeHTTP(w, r)
			return
		}
		web.render(w, r, start, web.jukeboxStartPage(playUser(r), web.requestLanguage(r)))
	}).Methods("GET")

	// the look at the games not looked at yet, to know which have no music: how far it has gone,
	// and to start it
	web.router.HandleFunc("/api/jukebox-look", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var ids []string
			for id := range web.jukeboxBases() {
				ids = append(ids, id)
			}
			sort.Strings(ids)
			web.jukebox().LookAll(ids)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, web.jukebox().Looking())
	}).Methods("GET", "POST")
}

// jukeboxBases are the title IDs of the games whose base game is in the folders: the music is read
// from it.
func (web *Web) jukeboxBases() map[string]bool {
	bases := map[string]bool{}
	if _, localDB := web.state.get(); localDB != nil {
		for _, g := range localDB.TitlesMap {
			if g.BaseExist && g.File.Metadata != nil {
				bases[strings.ToUpper(g.File.Metadata.TitleId)] = true
			}
		}
	}
	return bases
}

// jukeboxStartPage counts what there is to listen to.
func (web *Web) jukeboxStartPage(user, lang string) JukeboxStartPageData {
	data := JukeboxStartPageData{GlobalPageData: web.globalPageData("jukebox"), Looking: web.jukebox().Looking()}
	bases := web.jukeboxBases()
	data.Games = len(bases)
	causes := map[string]string{}
	for id := range bases {
		info := web.jukebox().Info(id)
		switch {
		case info != nil && info.Current() != nil:
			data.WithMusic++
		case info == nil || info.More:
			data.Unlooked++
		default:
			if cause := jukebox.NoMusicCause(info); cause != "" {
				causes[id] = cause
			}
		}
	}
	data.NoMusic, data.NoMusicGames = web.jukeboxNoMusic(causes, lang)
	for _, song := range web.songs().All(user) {
		if bases[song.TitleID] {
			data.Songs++
		}
	}
	counts := map[string]int{}
	for id, names := range web.collections().Snapshot() {
		if bases[strings.ToUpper(id)] {
			for _, name := range names {
				counts[name]++
			}
		}
	}
	for _, name := range web.collections().Names() {
		if counts[name] > 0 {
			data.Collections = append(data.Collections, jukeboxCollection{Name: name, Games: counts[name]})
		}
	}
	return data
}

// jukeboxNoMusic groups the games without music by cause, the most common first, each in the order
// of their names.
func (web *Web) jukeboxNoMusic(causes map[string]string, lang string) ([]jukeboxCause, []jukeboxNoMusic) {
	if len(causes) == 0 {
		return nil, nil
	}
	all := TitleItemFilter{WithMissing: "0"}
	all.Normalize()
	all.Page, all.PerPage = 1, math.MaxInt32
	items, _, _ := web.getLibraryWithFacets(&all, lang)
	byCause := map[string]*jukeboxCause{}
	var out []*jukeboxCause
	var games []jukeboxNoMusic
	for _, item := range items {
		id := strings.ToUpper(item.Id)
		cause, ok := causes[id]
		if !ok {
			continue
		}
		delete(causes, id)
		group := byCause[cause]
		if group == nil {
			group = &jukeboxCause{Cause: cause}
			byCause[cause] = group
			out = append(out, group)
		}
		game := jukeboxNoMusic{Cause: cause, Id: id, Name: item.Name, Cover: item.ImageUrl}
		if info := web.jukebox().Info(id); info != nil {
			for _, u := range info.Unread {
				game.Files = append(game.Files, jukeboxFile{Ext: u.Ext, Size: int64(u.Size), Note: u.Note})
			}
		}
		group.Games = append(group.Games, game)
		games = append(games, game)
	}
	sort.SliceStable(out, func(i, j int) bool { return len(out[i].Games) > len(out[j].Games) })
	groups := make([]jukeboxCause, len(out))
	for i, g := range out {
		groups[i] = *g
		sort.SliceStable(groups[i].Games, func(a, b int) bool {
			return strings.ToLower(groups[i].Games[a].Name) < strings.ToLower(groups[i].Games[b].Name)
		})
	}
	sort.SliceStable(games, func(a, b int) bool { return strings.ToLower(games[a].Name) < strings.ToLower(games[b].Name) })
	return groups, games
}

// jukeboxPage lists the games of a list of the Library that are in it, in its order, and the songs
// the user likes among them.
func (web *Web) jukeboxPage(filter *TitleItemFilter, lang string) JukeboxPageData {
	chosen := *filter
	all := *filter
	all.Page, all.PerPage = 1, math.MaxInt32
	data := JukeboxPageData{GlobalPageData: web.globalPageData("jukebox"), Filter: &chosen, BackUrl: "/jukebox.html"}
	items, _, _ := web.getLibraryWithFacets(&all, lang)
	bases := web.jukeboxBases()
	data.Games = make([]jukeboxGame, 0, len(items))
	in := map[string]bool{}
	for _, item := range items {
		id := strings.ToUpper(item.Id)
		if item.Missing || len(data.Games) >= jukeboxMaxGames || !bases[id] {
			continue
		}
		game := jukeboxGame{Id: id, Name: item.Name}
		if item.ImageUrl != "" {
			game.Cover = item.ImageUrl
		}
		data.Games = append(data.Games, game)
		in[id] = true
	}
	infos := map[string]*jukebox.Info{}
	for _, song := range web.songs().All(chosen.player) {
		if !in[song.TitleID] {
			continue
		}
		info, ok := infos[song.TitleID]
		if !ok {
			info = web.jukebox().Info(song.TitleID)
			infos[song.TitleID] = info
		}
		if info == nil {
			continue
		}
		for _, t := range info.Tracks {
			if t.Key() == song.Key {
				data.Songs = append(data.Songs, jukeboxSong{Game: song.TitleID, Track: t.ID, Name: t.Name})
				break
			}
		}
	}
	if chosen.Keyword != "" {
		data.Parts = append(data.Parts, "“"+chosen.Keyword+"”")
	}
	if chosen.Collection != "" {
		data.Parts = append(data.Parts, chosen.Collection)
	}
	return data
}
