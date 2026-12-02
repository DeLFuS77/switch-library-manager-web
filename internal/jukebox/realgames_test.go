package jukebox

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"sort"
)

// TestRealGames finds and makes the track of real games, when given: SLM_JUKEBOX_GAMES lists base
// games (NSP, NSZ, XCI) separated by "|", SLM_KEYS the prod.keys (default ~/.switch/prod.keys).
// vgmstream-cli must be found (FindTools). The track of each is logged.
func TestRealGames(t *testing.T) {
	games := os.Getenv("SLM_JUKEBOX_GAMES")
	if games == "" {
		t.Skip("no real games given (SLM_JUKEBOX_GAMES)")
	}
	keys := os.Getenv("SLM_KEYS")
	if keys == "" {
		home, _ := os.UserHomeDir()
		keys = filepath.Join(home, ".switch", "prod.keys")
	}
	if err := settings.UseSwitchKeys(keys); err != nil {
		t.Fatalf("keys: %v", err)
	}
	tools := FindTools()
	if !tools.Ready() {
		t.Skip("vgmstream-cli not found")
	}
	id := regexp.MustCompile(`\[([0-9A-Fa-f]{16})\]`)
	cache := t.TempDir()
	for _, base := range strings.Split(games, "|") {
		m := id.FindStringSubmatch(filepath.Base(base))
		if m == nil {
			continue
		}
		titleID := strings.ToUpper(m[1])
		tid, _ := strconv.ParseUint(titleID, 16, 64)
		mgr := NewManager(cache, 500<<20, func(ctx context.Context, _ string) (*switchfs.GameRomfs, error) {
			return OpenGame(ctx, base, newestUpdate(base), tid)
		}, func() Tools { return tools })
		start := time.Now()
		st := mgr.Get(titleID, -1, true)
		for st.Status == StatusWorking {
			time.Sleep(200 * time.Millisecond)
			st = mgr.Get(titleID, -1, false)
		}
		tracks := 0
		if st.Info != nil {
			tracks = len(st.Info.Tracks)
		}
		line := ""
		if st.Track != nil {
			fi, _ := os.Stat(st.Audio)
			line = st.Track.Name + " " + strconv.Itoa(int(st.Track.Seconds)) + " s, loop " + strconv.FormatBool(st.Track.Loop) + ", " + st.Track.Source.Kind + ", " + strconv.Itoa(int(fi.Size()/1024)) + " KB"
		}
		t.Logf("%s %-7s %2d tracks %5.1f s %s %s", titleID, st.Status, tracks, time.Since(start).Seconds(), line, st.Error)
		// a second time: from the cache, at once
		start = time.Now()
		if again := mgr.Get(titleID, -1, true); again.Status != st.Status || time.Since(start) > time.Second {
			t.Errorf("%s: not from the cache the second time (%s)", titleID, again.Status)
		}
	}
}

// newestUpdate is the newest NSP of the folder "Updates" next to a base game, if any.
func newestUpdate(base string) string {
	found, _ := filepath.Glob(filepath.Join(filepath.Dir(base), "Updates", "*.nsp"))
	version := regexp.MustCompile(`\[v(\d+)\]`)
	sort.Slice(found, func(i, j int) bool {
		a, _ := strconv.Atoi(version.FindStringSubmatch(found[i] + "[v0]")[1])
		b, _ := strconv.Atoi(version.FindStringSubmatch(found[j] + "[v0]")[1])
		return a < b
	})
	if len(found) == 0 {
		return ""
	}
	return found[len(found)-1]
}
