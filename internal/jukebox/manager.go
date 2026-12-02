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
}

// the format of info.json: a new one makes the games be looked at again
const infoFormat = 1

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

// State is what the jukebox tells of a game.
type State struct {
	Status string `json:"status"`
	Info   *Info  `json:"info,omitempty"`
	Track  *Track `json:"track,omitempty"`
	Audio  string `json:"-"` // the file of the track, when ready
	Error  string `json:"error,omitempty"`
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

// Get tells the state of a game; start begins the work when the track is not ready.
func (m *Manager) Get(titleID string, start bool) State {
	if !m.tools().Ready() {
		return State{Status: StatusOff}
	}
	info := m.readInfo(titleID)
	if info != nil {
		if info.Error != "" {
			return State{Status: StatusError, Info: info, Error: info.Error}
		}
		cur := info.Current()
		if cur == nil {
			return State{Status: StatusNone, Info: info}
		}
		if p := m.audioFile(titleID, cur); p != "" {
			now := time.Now()
			os.Chtimes(p, now, now) // played: the last to go
			return State{Status: StatusReady, Info: info, Track: cur, Audio: p}
		}
	}
	m.mu.Lock()
	_, running := m.jobs[titleID]
	m.mu.Unlock()
	if !running && start {
		m.startJob(titleID)
	}
	if running || start {
		return State{Status: StatusWorking, Info: info}
	}
	return State{Status: StatusIdle, Info: info}
}

// Choose makes a track of a game the one it plays.
func (m *Manager) Choose(titleID string, id int) (State, error) {
	info := m.readInfo(titleID)
	if info == nil {
		return State{}, errors.New("the game was not looked at yet")
	}
	found := false
	for _, t := range info.Tracks {
		found = found || t.ID == id
	}
	if !found {
		return State{}, errors.New("no such track")
	}
	info.Chosen = id
	if err := m.writeInfo(info); err != nil {
		return State{}, err
	}
	return m.Get(titleID, true), nil
}

// Forget removes what the cache keeps of a game: its music is looked for again.
func (m *Manager) Forget(titleID string) error {
	return os.RemoveAll(m.gameDir(titleID))
}

func (m *Manager) startJob(titleID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	m.mu.Lock()
	if _, ok := m.jobs[titleID]; ok {
		m.mu.Unlock()
		cancel()
		return
	}
	m.jobs[titleID] = cancel
	m.mu.Unlock()
	go func() {
		defer func() {
			cancel()
			m.mu.Lock()
			delete(m.jobs, titleID)
			m.mu.Unlock()
		}()
		select {
		case m.sem <- struct{}{}:
		case <-ctx.Done():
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
		m.work(ctx, titleID)
	}()
}

// work looks for the music of a game (once) and makes its track.
func (m *Manager) work(ctx context.Context, titleID string) {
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
		tracks, err := Scan(ctx, g, tools, work)
		if err != nil {
			return
		}
		info = &Info{TitleID: titleID, Tracks: tracks, Chosen: -1, Scanned: time.Now(), Format: infoFormat}
		if err := m.writeInfo(info); err != nil {
			return
		}
	}
	cur := info.Current()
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
