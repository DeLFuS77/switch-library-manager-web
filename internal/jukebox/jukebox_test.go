package jukebox

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

func TestSniff(t *testing.T) {
	wave := func(format uint16) []byte {
		b := make([]byte, 24)
		copy(b, "RIFF")
		copy(b[8:], "WAVE")
		binary.LittleEndian.PutUint16(b[20:], format)
		return b
	}
	cases := []struct {
		head       []byte
		ext        string
		kind, ext2 string
	}{
		{[]byte("BWAV...."), ".bwav", "bwav", ".bwav"},
		{[]byte("FSTM...."), ".bfstm", "bfstm", ".bfstm"},
		{[]byte("OggS...."), ".ogg", "ogg", ".ogg"},
		{[]byte("FSB5...."), ".fsb", "fsb5", ".fsb"},
		{[]byte("AFS2...."), ".awb", "cri awb", ".awb"},
		{wave(1), ".wav", "wav", ".wav"},
		{wave(0xFFFF), "", "wwise", ".wem"},
		{wave(1), ".at9", "atrac9", ".at9"},
		{[]byte("AKPK...."), ".pck", "wwise pck", ""},
		{[]byte("FORM...."), ".win", "gamemaker", ""},
		{[]byte("FORM...."), ".bin", "", ""},
		{[]byte("whatever"), ".ress", "unity ress", ""},
		{[]byte("PNG....."), ".dat", "", ""},
	}
	for _, c := range cases {
		kind, ext := sniff(c.head, c.ext)
		if kind != c.kind || ext != c.ext2 {
			t.Errorf("sniff(%q, %q) = %q, %q; want %q, %q", c.head[:4], c.ext, kind, ext, c.kind, c.ext2)
		}
	}
}

func TestScoreRanksMusicFirst(t *testing.T) {
	title := Track{Name: "BGM_Title", Seconds: 128, Loop: true}
	field := Track{Name: "BGM_Field", Seconds: 180, Loop: true}
	noName := Track{Name: "sharedassets1 #3", Seconds: 200}
	jingle := Track{Name: "Jingle_StageClear", Seconds: 6}
	voice := Track{Name: "vo_hero_01", Seconds: 90}
	order := []Track{title, field, noName, voice, jingle}
	for i := 1; i < len(order); i++ {
		if score(order[i-1]) <= score(order[i]) {
			t.Errorf("%s (%v) should rank over %s (%v)", order[i-1].Name, score(order[i-1]), order[i].Name, score(order[i]))
		}
	}
}

func TestCleanName(t *testing.T) {
	if got := cleanName("music_title {0a1b2c3d-0000-1111-2222-333344445555}"); got != "music_title" {
		t.Errorf("cleanName = %q", got)
	}
	if got := safeName("bgm/ä title"); got != "bgm___title" {
		t.Errorf("safeName = %q", got)
	}
}

// a RomFS of two files, one in a folder, as the header and tables of the format have it
func testRomfs(t *testing.T) []byte {
	t.Helper()
	name := func(s string) []byte {
		b := []byte(s)
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	const none = 0xFFFFFFFF
	le := binary.LittleEndian
	// directories: root (0) with child "bgm" (at 0x18) and file 0
	var dirs bytes.Buffer
	dir := func(parent, sibling, child, file uint32, n string) {
		h := make([]byte, 0x18)
		le.PutUint32(h[0:], parent)
		le.PutUint32(h[4:], sibling)
		le.PutUint32(h[8:], child)
		le.PutUint32(h[0xC:], file)
		le.PutUint32(h[0x10:], none)
		le.PutUint32(h[0x14:], uint32(len(n)))
		dirs.Write(h)
		dirs.Write(name(n))
	}
	dir(0, none, 0x18, 0, "")
	dir(0, none, none, 0x20+8, "bgm")
	var files bytes.Buffer
	file := func(parent, sibling uint32, off, size uint64, n string) {
		h := make([]byte, 0x20)
		le.PutUint32(h[0:], parent)
		le.PutUint32(h[4:], sibling)
		le.PutUint64(h[8:], off)
		le.PutUint64(h[0x10:], size)
		le.PutUint32(h[0x18:], none)
		le.PutUint32(h[0x1C:], uint32(len(n)))
		files.Write(h)
		files.Write(name(n))
	}
	file(0, none, 0, 4, "a.txt")
	file(0x18, none, 4, 8, "title.bwav")
	data := []byte("textBWAVdata")
	header := make([]byte, 0x50)
	le.PutUint64(header[0:], 0x50)
	dirOff := uint64(0x50)
	fileOff := dirOff + uint64(dirs.Len())
	dataOff := fileOff + uint64(files.Len())
	le.PutUint64(header[0x18:], dirOff)
	le.PutUint64(header[0x20:], uint64(dirs.Len()))
	le.PutUint64(header[0x38:], fileOff)
	le.PutUint64(header[0x40:], uint64(files.Len()))
	le.PutUint64(header[0x48:], dataOff)
	out := append(header, dirs.Bytes()...)
	out = append(out, files.Bytes()...)
	return append(out, data...)
}

func TestGameRomfsLists(t *testing.T) {
	b := testRomfs(t)
	g, err := switchfs.NewGameRomfs(bytes.NewReader(b), uint64(len(b)), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	files := g.Files()
	if len(files) != 2 {
		t.Fatalf("got %d files: %+v", len(files), files)
	}
	var found bool
	for _, f := range files {
		if f.Path == "/bgm/title.bwav" {
			found = true
			head := make([]byte, 4)
			g.Open(f).ReadAt(head, 0)
			if string(head) != "BWAV" {
				t.Errorf("read %q", head)
			}
		}
	}
	if !found {
		t.Errorf("/bgm/title.bwav not listed: %+v", files)
	}
}

func TestTrimRemovesOldestTracks(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(dir, 250, nil, func() Tools { return Tools{} })
	now := time.Now()
	for i, name := range []string{"old", "mid", "new"} {
		p := filepath.Join(dir, "0100000000010000", "track-"+name+".opus")
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, make([]byte, 100), 0o644)
		at := now.Add(time.Duration(i-3) * time.Hour)
		os.Chtimes(p, at, at)
	}
	os.WriteFile(filepath.Join(dir, "0100000000010000", "info.json"), []byte("{}"), 0o644)
	m.trim()
	left, _ := filepath.Glob(filepath.Join(dir, "0100000000010000", "*"))
	if len(left) != 3 {
		t.Fatalf("left %v", left)
	}
	if _, err := os.Stat(filepath.Join(dir, "0100000000010000", "track-old.opus")); !os.IsNotExist(err) {
		t.Errorf("the oldest track is still there")
	}
}

func TestManagerStates(t *testing.T) {
	tools := Tools{Vgmstream: "vgmstream-cli"}
	m := NewManager(t.TempDir(), 1<<20, func(ctx context.Context, id string) (*switchfs.GameRomfs, error) {
		if id == "0100000000020000" {
			return nil, errors.New("cannot read it")
		}
		return nil, switchfs.ErrNoRomfsFiles
	}, func() Tools { return tools })
	if s := (&Manager{tools: func() Tools { return Tools{} }}).Get("0100000000010000", -1, true); s.Status != StatusOff {
		t.Errorf("without vgmstream: %s", s.Status)
	}
	if s := m.Get("0100000000010000", -1, false); s.Status != StatusIdle {
		t.Errorf("not asked: %s", s.Status)
	}
	wait := func(id string) State {
		for i := 0; i < 100; i++ {
			if s := m.Get(id, -1, true); s.Status != StatusWorking {
				return s
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("%s still working", id)
		return State{}
	}
	if s := wait("0100000000010000"); s.Status != StatusNone {
		t.Errorf("a game without a RomFS: %s", s.Status)
	}
	if s := wait("0100000000020000"); s.Status != StatusError || s.Error == "" {
		t.Errorf("a game that cannot be read: %+v", s)
	}
	if !ValidTitleID("0100000000010000") || ValidTitleID("../etc") || ValidTitleID("0100000000010000/..") {
		t.Errorf("ValidTitleID")
	}
}

func TestSongsPlayTheMainOneFirst(t *testing.T) {
	src := func(p string) Source { return Source{Path: p} }
	info := &Info{Chosen: -1, Tracks: []Track{
		{ID: 0, Name: "title", Source: src("/bgm/title.bwav"), Seconds: 120, Score: 80},
		{ID: 1, Name: "field", Source: src("/bgm/field.bwav"), Seconds: 180, Score: 55},
		{ID: 2, Name: "jingle", Source: src("/bgm/jingle.bwav"), Seconds: 6, Score: -20},
		{ID: 3, Name: "voice", Source: src("/vo/a.bwav"), Seconds: 90, Score: -5},
	}}
	ids := func(tracks []Track) (out []int) {
		for _, tr := range tracks {
			out = append(out, tr.ID)
		}
		return out
	}
	if got := ids(info.Songs()); len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Errorf("songs %v", got)
	}
	if got := ids(info.Sounds()); len(got) != 2 || got[0] != 2 || got[1] != 3 {
		t.Errorf("sounds %v", got)
	}
	// a game with only short music plays its best track
	short := &Info{Chosen: -1, Tracks: []Track{{ID: 0, Seconds: 20, Score: -10}, {ID: 1, Seconds: 8, Score: -40}}}
	if got := ids(short.Songs()); len(got) != 1 || got[0] != 0 {
		t.Errorf("short songs %v", got)
	}
	if info.Track(1).Name != "field" || info.Track(-1).ID != 0 || info.Track(9) != nil || (*Info)(nil).Track(0) != nil {
		t.Errorf("Track")
	}
	a, b := Track{Source: Source{Path: "/a.awb", Offset: 4}, Subsong: 2}, Track{Source: Source{Path: "/a.awb", Offset: 4}, Subsong: 3}
	if a.Key() == b.Key() || a.Key() != "/a.awb@4#2" {
		t.Errorf("keys %q %q", a.Key(), b.Key())
	}
}
