package jukebox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// The statuses of a game in the jukebox.
const (
	StatusReady   = "ready"   // its track is in the cache
	StatusWorking = "working" // its music is being looked for or made
	StatusNone    = "none"    // it has no music the jukebox can read
	StatusError   = "error"   // the game could not be read
	StatusOff     = "off"     // vgmstream is not installed, or there is no prod.keys
	StatusIdle    = "idle"    // not looked at yet
)

// Info is what the cache keeps of a game: its tracks, the one the user chose, and why it has none.
type Info struct {
	TitleID string    `json:"titleId"`
	Tracks  []Track   `json:"tracks"`
	Chosen  int       `json:"chosen"` // the ID of the track chosen by the user; -1: the first
	Error   string    `json:"error,omitempty"`
	Scanned time.Time `json:"scanned"`
	Format  int       `json:"format"`
	// More: there are sources still to look at; Probed: how many were looked at; Copied: the
	// bytes written for vgmstream
	More   bool   `json:"more,omitempty"`
	Probed int    `json:"probed,omitempty"`
	Copied uint64 `json:"copied,omitempty"`
	// Unread: the biggest files of a game whose music was not found
	Unread []Unread `json:"unread,omitempty"`
}

// the format of info.json and sources.json: a new one makes the games be looked at again
const infoFormat = 3

// Current is the track played: the chosen one, or the best.
func (i *Info) Current() *Track {
	if i == nil || len(i.Tracks) == 0 {
		return nil
	}
	for k := range i.Tracks {
		if i.Tracks[k].ID == i.Chosen {
			return &i.Tracks[k]
		}
	}
	return &i.Tracks[0]
}

// Track is the track of an ID, if the game has it.
func (i *Info) Track(id int) *Track {
	if i == nil {
		return nil
	}
	if id < 0 {
		return i.Current()
	}
	for k := range i.Tracks {
		if i.Tracks[k].ID == id {
			return &i.Tracks[k]
		}
	}
	return nil
}

// Songs are the tracks to listen to, in the order they play: the main one first, then the others
// from the best. A game whose music is all short plays its main track alone.
func (i *Info) Songs() []Track {
	cur := i.Current()
	if cur == nil {
		return nil
	}
	songs := []Track{*cur}
	for _, t := range i.Tracks {
		if t.ID != cur.ID && t.IsSong() {
			songs = append(songs, t)
		}
	}
	return songs
}

// Sounds are the tracks that are not songs: short sounds, voices, jingles.
func (i *Info) Sounds() []Track {
	cur := i.Current()
	var sounds []Track
	for _, t := range i.Tracks {
		if (cur == nil || t.ID != cur.ID) && !t.IsSong() {
			sounds = append(sounds, t)
		}
	}
	return sounds
}

// State is what the jukebox tells of a game and of one of its tracks.
type State struct {
	Status string `json:"status"`
	Info   *Info  `json:"info,omitempty"`
	Track  *Track `json:"track,omitempty"`
	Audio  string `json:"-"` // the file of the track, when ready
	Error  string `json:"error,omitempty"`
	// Ready are the IDs of the tracks of the game that are in the cache
	Ready map[int]bool `json:"-"`
	// More: the game is still being looked at for more tracks
	More bool `json:"-"`
}

// Opener opens the RomFS of the base game of a title ID in the library.
type Opener func(ctx context.Context, titleID string) (*switchfs.GameRomfs, error)

// Manager finds and makes the tracks of the games, one game at a time, and keeps them in a cache
// of a given size: the oldest played tracks go first; the list of tracks and the choice of each
// game stay.
type Manager struct {
	dir   string
	limit int64
	open  Opener
	tools func() Tools
	// Busy tells whether heavier work is running (a compression): then the jukebox waits
	Busy func() bool

	mu   sync.Mutex
	jobs map[string]context.CancelFunc
	sem  chan struct{}
	// waiting counts the jobs waiting for their turn: the longer look of a game gives them way
	waiting atomic.Int32
	// looking: the look at the games not looked at yet (LookAll)
	looking Looking
}

// NewManager keeps its cache in dir, up to limit bytes of tracks.
func NewManager(dir string, limit int64, open Opener, tools func() Tools) *Manager {
	return &Manager{dir: dir, limit: limit, open: open, tools: tools, jobs: map[string]context.CancelFunc{}, sem: make(chan struct{}, 1)}
}

var titleIDPattern = regexp.MustCompile(`^[0-9A-F]{16}$`)

// ValidTitleID tells whether s is a title ID in the form the cache uses.
func ValidTitleID(s string) bool { return titleIDPattern.MatchString(s) }

func (m *Manager) gameDir(titleID string) string { return filepath.Join(m.dir, titleID) }

func (m *Manager) readInfo(titleID string) *Info {
	// the title ID comes from the address of a request: only one in the form of the cache
	if !ValidTitleID(titleID) || strings.Contains(titleID, "..") {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(m.gameDir(titleID), "info.json"))
	if err != nil {
		return nil
	}
	var i Info
	if json.Unmarshal(b, &i) != nil || i.Format != infoFormat {
		return nil
	}
	return &i
}

func (m *Manager) writeInfo(i *Info) error {
	if err := os.MkdirAll(m.gameDir(i.TitleID), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(i, "", " ")
	tmp := filepath.Join(m.gameDir(i.TitleID), "info.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(m.gameDir(i.TitleID), "info.json"))
}

// the sources of a game, kept for the longer look
type sourceList struct {
	Format  int      `json:"format"`
	Sources []Source `json:"sources"`
}

func (m *Manager) readSources(titleID string) []Source {
	b, err := os.ReadFile(filepath.Join(m.gameDir(titleID), "sources.json"))
	if err != nil {
		return nil
	}
	var l sourceList
	if json.Unmarshal(b, &l) != nil || l.Format != infoFormat {
		return nil
	}
	return l.Sources
}

func (m *Manager) writeSources(titleID string, sources []Source) error {
	if err := os.MkdirAll(m.gameDir(titleID), 0o755); err != nil {
		return err
	}
	b, _ := json.Marshal(sourceList{Format: infoFormat, Sources: sources})
	tmp := filepath.Join(m.gameDir(titleID), "sources.json.tmp")
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(m.gameDir(titleID), "sources.json"))
}

// audioFile is the file of a track in the cache, if it is there.
func (m *Manager) audioFile(titleID string, t *Track) string {
	for _, ext := range []string{".opus", ".wav"} {
		p := filepath.Join(m.gameDir(titleID), trackBase(t)+ext)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func trackBase(t *Track) string { return "track-" + strconv.Itoa(t.ID) }

// ready are the tracks of a game that are in the cache.
func (m *Manager) ready(titleID string, info *Info) map[int]bool {
	ready := map[int]bool{}
	if info == nil {
		return ready
	}
	for k := range info.Tracks {
		if m.audioFile(titleID, &info.Tracks[k]) != "" {
			ready[info.Tracks[k].ID] = true
		}
	}
	return ready
}

func jobKey(titleID string, trackID int) string { return titleID + "/" + strconv.Itoa(trackID) }

// Get tells the state of a track of a game (-1: the one it plays first); start begins the work
// when the track is not ready.
func (m *Manager) Get(titleID string, trackID int, start bool) State {
	if !m.tools().Ready() {
		return State{Status: StatusOff}
	}
	info := m.readInfo(titleID)
	if info != nil && info.More && start {
		// the longer look stopped with the program: it goes on
		m.startMore(titleID)
	}
	if info != nil {
		if info.Error != "" {
			return State{Status: StatusError, Info: info, Error: info.Error}
		}
		if info.Current() == nil {
			if info.More {
				return State{Status: StatusWorking, Info: info, More: true}
			}
			return State{Status: StatusNone, Info: info}
		}
		t := info.Track(trackID)
		if t == nil {
			return State{Status: StatusError, Info: info, Error: "no such track", Ready: m.ready(titleID, info)}
		}
		trackID = t.ID
		if p := m.audioFile(titleID, t); p != "" {
			now := time.Now()
			os.Chtimes(p, now, now) // played: the last to go
			return State{Status: StatusReady, Info: info, Track: t, Audio: p, Ready: m.ready(titleID, info), More: info.More}
		}
	}
	key := jobKey(titleID, trackID)
	m.mu.Lock()
	_, running := m.jobs[key]
	// the game is being looked at: its list comes first
	_, scanning := m.jobs[jobKey(titleID, -1)]
	scanning = scanning && info == nil
	m.mu.Unlock()
	if !running && start {
		m.startJob(titleID, trackID)
	}
	state := State{Status: StatusIdle, Info: info, Ready: m.ready(titleID, info)}
	if info != nil {
		state.Track = info.Track(trackID)
		state.More = info.More
	}
	if running || scanning || start {
		state.Status = StatusWorking
	}
	return state
}

// Info is what the cache knows of a game, if it was looked at.
func (m *Manager) Info(titleID string) *Info { return m.readInfo(titleID) }

// Forget removes what the cache keeps of a game: its music is looked for again.
func (m *Manager) Forget(titleID string) error {
	return os.RemoveAll(m.gameDir(titleID))
}

func (m *Manager) startJob(titleID string, trackID int) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	key := jobKey(titleID, trackID)
	m.mu.Lock()
	if _, ok := m.jobs[key]; ok {
		m.mu.Unlock()
		cancel()
		return
	}
	m.jobs[key] = cancel
	m.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			m.mu.Lock()
			delete(m.jobs, key)
			m.mu.Unlock()
		}()
		m.waiting.Add(1)
		select {
		case m.sem <- struct{}{}:
			m.waiting.Add(-1)
		case <-ctx.Done():
			m.waiting.Add(-1)
			return
		}
		defer func() { <-m.sem }()
		for m.Busy != nil && m.Busy() {
			select {
			case <-time.After(5 * time.Second):
			case <-ctx.Done():
				return
			}
		}
		m.work(ctx, titleID, trackID)
	}()
}

// work looks for the music of a game (once) and makes one of its tracks (-1: the one it plays first).
func (m *Manager) work(ctx context.Context, titleID string, trackID int) {
	tools := m.tools()
	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return
	}
	work, err := os.MkdirTemp(m.dir, ".work-")
	if err != nil {
		return
	}
	defer os.RemoveAll(work)
	info := m.readInfo(titleID)
	g, err := m.open(ctx, titleID)
	if err != nil {
		if info == nil {
			msg := err.Error()
			if errors.Is(err, switchfs.ErrNoRomfsFiles) {
				msg = ""
			}
			m.writeInfo(&Info{TitleID: titleID, Chosen: -1, Error: msg, Scanned: time.Now(), Format: infoFormat})
		}
		return
	}
	defer g.Close()
	if info == nil {
		sources := gameSources(g)
		start := time.Now()
		var copied uint64
		// a short look first, so the music plays soon; the longer one comes after
		tracks, next, err := probe(ctx, g, tools, work, sources, 0, &copied, maxProbeBytes, func(next, songs int) bool {
			spent := time.Since(start)
			return spent > quickMaxTime || songs > 0 && (next >= quickProbes || spent > quickTime)
		})
		if err != nil {
			return
		}
		// the tracks made from an older list may have other numbers now
		old, _ := filepath.Glob(filepath.Join(m.gameDir(titleID), "track-*"))
		for _, p := range old {
			os.Remove(p)
		}
		info = &Info{TitleID: titleID, Tracks: addTracks(nil, tracks), Chosen: -1, Scanned: time.Now(), Format: infoFormat,
			Probed: next, Copied: copied, More: next < len(sources) && next < maxProbed}
		// the track it plays first stays the same while more are found
		if cur := info.Current(); cur != nil {
			info.Chosen = cur.ID
		}
		if !info.More && len(info.Tracks) == 0 {
			info.Unread = unreadFiles(g.Files(), g)
		}
		if info.More {
			if err := m.writeSources(titleID, sources); err != nil {
				info.More = false
			}
		}
		if err := m.writeInfo(info); err != nil {
			return
		}
		if info.More {
			m.startMore(titleID)
		}
	}
	if trackID == lookOnly {
		return
	}
	cur := info.Track(trackID)
	if cur == nil || m.audioFile(titleID, cur) != "" {
		return
	}
	file, cleanup, err := writeSource(g, cur.Source, work)
	if err != nil {
		return
	}
	defer cleanup()
	wav := filepath.Join(work, "track.wav")
	if err := tools.Render(ctx, file, Stream{Subsong: cur.Subsong, Channels: cur.Channels}, wav); err != nil {
		return
	}
	base := filepath.Join(work, "out")
	ext, err := tools.Encode(ctx, wav, base)
	if err != nil {
		return
	}
	if err := os.Rename(base+ext, filepath.Join(m.gameDir(titleID), trackBase(cur)+ext)); err != nil {
		return
	}
	m.trim()
}

// startMore looks at the rest of the sources of a game, a little at a time, giving way to the other
// jobs.
func (m *Manager) startMore(titleID string) {
	key := jobKey(titleID, -2)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	m.mu.Lock()
	if _, ok := m.jobs[key]; ok {
		m.mu.Unlock()
		cancel()
		return
	}
	m.jobs[key] = cancel
	m.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			m.mu.Lock()
			delete(m.jobs, key)
			m.mu.Unlock()
		}()
		for {
			select {
			case m.sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			for m.Busy != nil && m.Busy() && ctx.Err() == nil {
				select {
				case <-time.After(5 * time.Second):
				case <-ctx.Done():
				}
			}
			done := ctx.Err() != nil || m.more(ctx, titleID)
			<-m.sem
			if done {
				return
			}
			// the others first
			select {
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
				return
			}
		}
	}()
}

// more looks at more sources of a game, for a while or until another job waits; it tells whether
// the game is done.
func (m *Manager) more(ctx context.Context, titleID string) bool {
	info := m.readInfo(titleID)
	if info == nil || !info.More || info.Error != "" {
		return true
	}
	sources := m.readSources(titleID)
	if sources == nil {
		return true
	}
	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return true
	}
	work, err := os.MkdirTemp(m.dir, ".work-")
	if err != nil {
		return true
	}
	defer os.RemoveAll(work)
	g, err := m.open(ctx, titleID)
	if err != nil {
		return true
	}
	defer g.Close()
	start := time.Now()
	copied := info.Copied
	tracks, next, err := probe(ctx, g, m.tools(), work, sources, info.Probed, &copied, deepBytes, func(next, _ int) bool {
		return next >= maxProbed || m.waiting.Load() > 0 || time.Since(start) > 20*time.Second
	})
	if err != nil {
		return true
	}
	// read again: the game may have been forgotten meanwhile
	info = m.readInfo(titleID)
	if info == nil {
		return true
	}
	info.Tracks = addTracks(info.Tracks, tracks)
	if info.Chosen < 0 {
		if cur := info.Current(); cur != nil {
			info.Chosen = cur.ID
		}
	}
	info.Probed, info.Copied = next, copied
	info.More = next < len(sources) && next < maxProbed && copied < deepBytes
	if !info.More && len(info.Tracks) == 0 {
		info.Unread = unreadFiles(g.Files(), g)
	}
	if m.writeInfo(info) != nil {
		return true
	}
	if !info.More {
		os.Remove(filepath.Join(m.gameDir(titleID), "sources.json"))
	}
	return !info.More
}

// trim removes the oldest played tracks while the cache is over its limit.
func (m *Manager) trim() {
	type audio struct {
		path string
		size int64
		at   time.Time
	}
	var all []audio
	var total int64
	filepath.Walk(m.dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		if ext := strings.ToLower(filepath.Ext(p)); ext == ".opus" || ext == ".wav" {
			if strings.Contains(filepath.ToSlash(p), "/.work-") {
				return nil
			}
			all = append(all, audio{p, fi.Size(), fi.ModTime()})
			total += fi.Size()
		}
		return nil
	})
	sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	for _, a := range all {
		if total <= m.limit {
			break
		}
		if os.Remove(a.path) == nil {
			total -= a.size
		}
	}
}

// Size is the room the tracks of the cache take.
func (m *Manager) Size() int64 {
	var total int64
	filepath.Walk(m.dir, func(p string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			total += fi.Size()
		}
		return nil
	})
	return total
}

// Clean removes the temporary folders a stopped program left.
func (m *Manager) Clean() {
	dirs, _ := filepath.Glob(filepath.Join(m.dir, ".work-*"))
	for _, d := range dirs {
		os.RemoveAll(d)
	}
}
