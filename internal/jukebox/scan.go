package jukebox

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// Track is one track of a game the jukebox can play.
type Track struct {
	ID        int     `json:"id"`
	Name      string  `json:"name"`
	Source    Source  `json:"source"`
	Subsong   int     `json:"subsong,omitempty"`
	Seconds   float64 `json:"seconds"`
	Loop      bool    `json:"loop"`
	LoopStart float64 `json:"loopStart,omitempty"`
	LoopEnd   float64 `json:"loopEnd,omitempty"`
	Channels  int     `json:"channels"`
	Codec     string  `json:"codec"`
	Score     float64 `json:"score"`
}

// Key names a track for good: the place of its sound in the game, not its rank in the list.
func (t Track) Key() string {
	if t.Source.Inner > 0 {
		return fmt.Sprintf("%s@%d+%d#%d", t.Source.Path, t.Source.Offset, t.Source.Inner, t.Subsong)
	}
	return fmt.Sprintf("%s@%d#%d", t.Source.Path, t.Source.Offset, t.Subsong)
}

// songSeconds is the shortest a song may be; shorter tracks are sounds.
const songSeconds = 45

// IsSong tells whether a track is music to listen to and not a short sound.
func (t Track) IsSong() bool { return t.Seconds >= songSeconds && t.Score > 0 }

// How much of a game is looked at. The first look is short, so its music plays soon: it stops
// once it found a song and looked at quickProbes sources or for quickTime. The rest is looked at
// afterwards, a little at a time (Manager.more), up to maxProbed sources and deepBytes copied.
const (
	quickProbes  = 24
	quickTime    = 10 * time.Second
	quickMaxTime = 45 * time.Second
	maxProbed    = 1500
	// at most this many bytes are copied for vgmstream in the first look, and in all
	maxProbeBytes = 1 << 30
	deepBytes     = 8 << 30
	// at most this many songs and short sounds are kept of a game
	maxSongs  = 400
	maxSounds = 150
)

var (
	goodName = regexp.MustCompile(`(?i)(title|main[_ -]?theme|maintheme|opening|menu|theme)`)
	someName = regexp.MustCompile(`(?i)(bgm|music|mus_|song|stream|strm|track|ost|field|stage|world|town|battle)`)
	badName  = regexp.MustCompile(`(?i)(^|[^a-z])(se|sfx|voice|vo|amb|ambience|ambient|jingle|fanfare|vox|foley|ui)([^a-z]|$)`)
)

// preScore ranks a source before vgmstream reads it: by its name and its size.
func preScore(s Source) float64 {
	p := strings.ToLower(s.File())
	v := float64(s.Size) / (1 << 20) // a megabyte a point
	if v > 40 {
		v = 40
	}
	if goodName.MatchString(path.Base(p)) {
		v += 40
	} else if someName.MatchString(p) {
		v += 20
	}
	if badName.MatchString(path.Base(p)) {
		v -= 30
	}
	return v
}

// score ranks a track: a title or main theme first, music before sounds, a loop, a length of a
// song (one to five minutes).
func score(t Track) float64 {
	v := 0.0
	name := strings.ToLower(t.Name + " " + path.Base(t.Source.File()))
	switch {
	case goodName.MatchString(name):
		v += 40
	case someName.MatchString(strings.ToLower(t.Name + " " + t.Source.File())):
		v += 15
	}
	if badName.MatchString(name) {
		v -= 35
	}
	if t.Loop {
		v += 15
	}
	switch s := t.Seconds; {
	case s < 20:
		v -= 60
	case s < 45:
		v -= 20
	case s <= 300:
		v += 25
	case s <= 480:
		v += 15
	default:
		v += 5
	}
	return v
}

// gameSources lists the pieces of a game vgmstream can read, the most promising first.
func gameSources(g *switchfs.GameRomfs) []Source {
	sources := findSources(g.Files(), g)
	sort.SliceStable(sources, func(i, j int) bool { return preScore(sources[i]) > preScore(sources[j]) })
	return sources
}

// probe gives sources[from:] to vgmstream, one after the other, until stop says so (it is told how
// far it got and how many songs it found) or the sources end. It returns the tracks found and where
// it stopped; copied counts the bytes written for vgmstream, up to limit.
func probe(ctx context.Context, g *switchfs.GameRomfs, tools Tools, work string, sources []Source, from int,
	copied *uint64, limit uint64, stop func(next, songs int) bool) ([]Track, int, error) {
	var tracks []Track
	songs := 0
	i := from
	for ; i < len(sources); i++ {
		if stop(i, songs) {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, i, err
		}
		s := sources[i]
		// big packages of voices are left when bigger ones were copied already
		if *copied > 0 && *copied+s.Size > limit {
			continue
		}
		*copied += s.Size
		file, cleanup, err := writeSource(g, s, work)
		if err != nil {
			continue
		}
		streams, err := tools.Probe(ctx, file)
		cleanup()
		if err != nil {
			continue
		}
		for _, st := range streams {
			name := st.Name
			if name == "" {
				name = strings.TrimSuffix(path.Base(s.File()), path.Ext(s.File()))
				switch {
				case len(streams) > 1:
					name = fmt.Sprintf("%s #%d", name, st.Subsong)
				case s.Offset > 0 && s.Name == "":
					name = fmt.Sprintf("%s #%d", name, i+1)
				}
			}
			t := Track{Name: name, Source: s, Subsong: st.Subsong, Seconds: st.Seconds, Loop: st.Loop,
				LoopStart: st.LoopStart, LoopEnd: st.LoopEnd, Channels: st.Channels, Codec: st.Codec}
			t.Score = score(t)
			if t.IsSong() {
				songs++
			}
			tracks = append(tracks, t)
		}
	}
	return tracks, i, nil
}

// rank puts the tracks in the order they are listed: the best first.
func rank(tracks []Track) {
	sort.SliceStable(tracks, func(i, j int) bool {
		if tracks[i].Score != tracks[j].Score {
			return tracks[i].Score > tracks[j].Score
		}
		return tracks[i].Seconds > tracks[j].Seconds
	})
}

// addTracks adds the tracks found to those of a game: new IDs, up to maxSongs songs and maxSounds
// sounds; the tracks it had keep their IDs.
func addTracks(have, found []Track) []Track {
	next, songs, sounds := 0, 0, 0
	keys := map[string]bool{}
	for _, t := range have {
		if t.ID >= next {
			next = t.ID + 1
		}
		if t.IsSong() {
			songs++
		} else {
			sounds++
		}
		keys[t.Key()] = true
	}
	rank(found)
	for _, t := range found {
		if keys[t.Key()] {
			continue
		}
		if t.IsSong() {
			if songs >= maxSongs {
				continue
			}
			songs++
		} else {
			if sounds >= maxSounds {
				continue
			}
			sounds++
		}
		keys[t.Key()] = true
		t.ID = next
		next++
		have = append(have, t)
	}
	rank(have)
	return have
}

// writeSource writes a source (and the file read next to it) to a folder of its own in work, for
// vgmstream.
func writeSource(g *switchfs.GameRomfs, s Source, work string) (string, func(), error) {
	dir, err := os.MkdirTemp(work, "src-")
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	base := strings.TrimSuffix(path.Base(s.File()), path.Ext(s.File()))
	base = safeName(base)
	file := filepath.Join(dir, base+s.Ext)
	if s.Pack != "" {
		data, err := unpackSource(g.Files(), g, s)
		if err == nil {
			err = os.WriteFile(file, data, 0o644)
		}
		if err != nil {
			cleanup()
			return "", func() {}, err
		}
		return file, cleanup, nil
	}
	if err := copyPiece(g, file, s.Offset, s.Size, s.Path); err != nil {
		cleanup()
		return "", func() {}, err
	}
	if s.Companion != "" {
		for _, f := range g.Files() {
			if f.Path == s.Companion {
				copyPiece(g, filepath.Join(dir, base+strings.ToLower(path.Ext(f.Path))), 0, f.Size, f.Path)
			}
		}
	}
	return file, cleanup, nil
}

func copyPiece(g *switchfs.GameRomfs, to string, off, size uint64, from string) error {
	var file *switchfs.RomfsFile
	for i, f := range g.Files() {
		if f.Path == from {
			file = &g.Files()[i]
			break
		}
	}
	if file == nil || off+size > file.Size {
		return fmt.Errorf("%s is not in the game", from)
	}
	w, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, io.NewSectionReader(g, int64(file.Offset+off), int64(size)))
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	return err
}

func safeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "track"
	}
	return b.String()
}
