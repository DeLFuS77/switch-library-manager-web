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
	return fmt.Sprintf("%s@%d#%d", t.Source.Path, t.Source.Offset, t.Subsong)
}

// songSeconds is the shortest a song may be; shorter tracks are sounds.
const songSeconds = 45

// IsSong tells whether a track is music to listen to and not a short sound.
func (t Track) IsSong() bool { return t.Seconds >= songSeconds && t.Score > 0 }

// at most this many sources are given to vgmstream, and this many tracks kept
const (
	maxProbed = 24
	maxTracks = 60
	// at most this many bytes are copied for vgmstream to look at
	maxProbeBytes = 1 << 30
)

var (
	goodName = regexp.MustCompile(`(?i)(title|main[_ -]?theme|maintheme|opening|menu|theme)`)
	someName = regexp.MustCompile(`(?i)(bgm|music|mus_|song|stream|strm|track|ost|field|stage|world|town|battle)`)
	badName  = regexp.MustCompile(`(?i)(^|[^a-z])(se|sfx|voice|vo|amb|ambience|ambient|jingle|fanfare|vox|foley|ui)([^a-z]|$)`)
)

// preScore ranks a source before vgmstream reads it: by its name and its size.
func preScore(s Source) float64 {
	p := strings.ToLower(s.Path)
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
	name := strings.ToLower(t.Name + " " + path.Base(t.Source.Path))
	switch {
	case goodName.MatchString(name):
		v += 40
	case someName.MatchString(strings.ToLower(t.Name + " " + t.Source.Path)):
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

// Scan finds the tracks of a game: it lists the pieces of its RomFS vgmstream can read, gives the
// most promising to vgmstream and ranks the tracks it finds, the best first.
func Scan(ctx context.Context, g *switchfs.GameRomfs, tools Tools, work string) ([]Track, error) {
	sources := findSources(g.Files(), g)
	if len(sources) == 0 {
		return nil, nil
	}
	sort.SliceStable(sources, func(i, j int) bool { return preScore(sources[i]) > preScore(sources[j]) })
	var tracks []Track
	var copied uint64
	for i, s := range sources {
		if i >= maxProbed {
			break
		}
		// big packages of voices are left when bigger ones were copied already
		if copied > 0 && copied+s.Size > maxProbeBytes {
			continue
		}
		copied += s.Size
		if err := ctx.Err(); err != nil {
			return nil, err
		}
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
				name = strings.TrimSuffix(path.Base(s.Path), path.Ext(s.Path))
				if s.Offset > 0 || len(streams) > 1 {
					name = fmt.Sprintf("%s #%d", name, len(tracks)+1)
				}
			}
			t := Track{Name: name, Source: s, Subsong: st.Subsong, Seconds: st.Seconds, Loop: st.Loop,
				LoopStart: st.LoopStart, LoopEnd: st.LoopEnd, Channels: st.Channels, Codec: st.Codec}
			t.Score = score(t)
			tracks = append(tracks, t)
		}
	}
	sort.SliceStable(tracks, func(i, j int) bool {
		if tracks[i].Score != tracks[j].Score {
			return tracks[i].Score > tracks[j].Score
		}
		return tracks[i].Seconds > tracks[j].Seconds
	})
	if len(tracks) > maxTracks {
		tracks = tracks[:maxTracks]
	}
	for i := range tracks {
		tracks[i].ID = i
	}
	return tracks, nil
}

// writeSource writes a source (and the file read next to it) to a folder of its own in work, for
// vgmstream.
func writeSource(g *switchfs.GameRomfs, s Source, work string) (string, func(), error) {
	dir, err := os.MkdirTemp(work, "src-")
	if err != nil {
		return "", func() {}, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	base := strings.TrimSuffix(path.Base(s.Path), path.Ext(s.Path))
	base = safeName(base)
	file := filepath.Join(dir, base+s.Ext)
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
