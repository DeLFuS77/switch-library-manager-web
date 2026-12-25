package db

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

type stepRecorder struct{ steps [][2]int }

func (r *stepRecorder) UpdateProgress(current int, total int, _ string) {
	r.steps = append(r.steps, [2]int{current, total})
}

// Walking the folders, the progress goes up to the number of files of the last scan, and is
// never full before the walk ends, even with more files than last time.
func TestWalkingTheFoldersShowsProgress(t *testing.T) {
	folder := t.TempDir()
	for _, name := range []string{"a.nsp", "b.nsp", "c.nsp", "d.nsp"} {
		os.WriteFile(filepath.Join(folder, name), []byte("x"), 0o644)
	}
	recorder := &stepRecorder{}
	files := []ExtendedFileInfo{}
	if err := scanFolder(folder, true, nil, &files, nil, nil, nil, recorder, 3); err != nil {
		t.Fatal(err)
	}
	if len(recorder.steps) != 4 || recorder.steps[0] != [2]int{1, 3} {
		t.Fatalf("steps: %v", recorder.steps)
	}
	for _, step := range recorder.steps {
		if step[0] >= step[1] {
			t.Fatalf("full before the end: %v", recorder.steps)
		}
	}
	unknown := &stepRecorder{}
	scanFolder(folder, true, nil, &[]ExtendedFileInfo{}, nil, nil, nil, unknown, 0)
	if unknown.steps[0] != [2]int{-1, -1} {
		t.Fatalf("without a last scan the progress is unknown: %v", unknown.steps)
	}
}

// Cached data of a game the titles database does not know is read again once, to learn
// whether the game says it is a demo and its publisher; known games and data with the
// attributes are kept.
func TestUnknownGamesAreReadAgainForTheirAttributes(t *testing.T) {
	ldb := &LocalSwitchDBManager{titles: &SwitchTitlesDB{TitlesMap: map[string]*SwitchTitle{"0100000000010": {}}}}
	meta := func(id string, read bool) map[string]*switchfs.ContentMetaAttributes {
		return map[string]*switchfs.ContentMetaAttributes{id: {TitleId: id, Ncap: &switchfs.Nacp{AttributesRead: read, NamesRead: read, PublishersRead: read, TitleName: map[string]switchfs.NacpTitle{"AmericanEnglish": {Title: "Game"}}}}}
	}
	if !ldb.needsAttributes(meta("0100000000020000", false)) {
		t.Fatal("an unknown game without attributes is read again")
	}
	if ldb.needsAttributes(meta("0100000000010000", false)) {
		t.Fatal("a known game is not read again")
	}
	if ldb.needsAttributes(meta("0100000000020000", true)) {
		t.Fatal("data with the attributes is kept")
	}
	// data read before the publishers were read: an unknown game is read again for its publisher
	withoutPublisher := meta("0100000000020000", true)
	withoutPublisher["0100000000020000"].Ncap.PublishersRead = false
	if !ldb.needsAttributes(withoutPublisher) {
		t.Fatal("an unknown game read without its publisher is read again")
	}
	// data read before the names were read apart is read again too
	older := meta("0100000000020000", true)
	older["0100000000020000"].Ncap.NamesRead = false
	if !ldb.needsAttributes(older) {
		t.Fatal("an unknown game read with the names mixed up is read again")
	}
	// a known game left without any name is read again too; one with a name is kept
	known := meta("0100000000010000", true)
	known["0100000000010000"].Ncap.NamesRead = false
	known["0100000000010000"].Ncap.TitleName = map[string]switchfs.NacpTitle{"BrazilianPortuguese": {Title: ""}}
	if !ldb.needsAttributes(known) {
		t.Fatal("a known game without a name is read again")
	}
	known["0100000000010000"].Ncap.TitleName = map[string]switchfs.NacpTitle{"AmericanEnglish": {Title: "Known Game"}}
	if ldb.needsAttributes(known) {
		t.Fatal("a known game with a name is kept")
	}
}

// A game or an update cached without its NACP is read again once with keys of a newer generation,
// and once if it was cached before that was noted, or before it was looked for with the title key
// of its ticket; DLC, which have none, are kept.
func TestGamesWithoutNacpAreReadAgainWithNewerKeys(t *testing.T) {
	game := map[string]*switchfs.ContentMetaAttributes{"0100000000020000": {TitleId: "0100000000020000", Type: "BASE"}}
	if !needsNacp(game, 21) {
		t.Fatal("data cached before the keys were noted is read again")
	}
	noteNacpTried(game, 21)
	if game["0100000000020000"].NacpTriedKeys != 22 || needsNacp(game, 21) {
		t.Fatalf("read again with the same keys: %+v", game["0100000000020000"])
	}
	if !needsNacp(game, 22) {
		t.Fatal("keys of a newer generation read it again")
	}
	update := map[string]*switchfs.ContentMetaAttributes{"0100000000020800": {TitleId: "0100000000020800", Type: "UPD"}}
	dlc := map[string]*switchfs.ContentMetaAttributes{"0100000000021001": {TitleId: "0100000000021001", Type: "DLC"}}
	named := map[string]*switchfs.ContentMetaAttributes{"0100000000030000": {TitleId: "0100000000030000", Type: "BASE", Ncap: &switchfs.Nacp{}}}
	if !needsNacp(update, 21) || needsNacp(dlc, 21) || needsNacp(named, 21) {
		t.Fatal("updates are read again; DLC and games with their NACP are kept")
	}
	noteNacpTried(named, 21)
	if named["0100000000030000"].NacpTriedKeys != 0 {
		t.Fatal("a game with its NACP notes nothing")
	}
	// cached before the NACP was looked for with the title key of its ticket: read again, once
	update["0100000000020800"].NacpTriedKeys = 22
	if !needsNacp(update, 21) {
		t.Fatal("an update read without the title keys of its tickets is read again")
	}
	noteNacpTried(update, 21)
	if !update["0100000000020800"].NacpTitleKeys || needsNacp(update, 21) {
		t.Fatalf("read again with the title keys: %+v", update["0100000000020800"])
	}
}

// The walk notes the temporary files of the app, and only those.
func TestScanFindsLeftovers(t *testing.T) {
	folder := t.TempDir()
	for _, name := range []string{".Game [0100000000010000][v0].nsz.tmp", ".slm-measure-123.tmp", ".hidden.tmp", "Game.nsp", ".DS_Store"} {
		os.WriteFile(filepath.Join(folder, name), []byte("x"), 0644)
	}
	leftovers := []LeftoverFile{}
	if err := scanFolder(folder, true, nil, &[]ExtendedFileInfo{}, &leftovers, nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 2 {
		t.Fatalf("leftovers: %+v", leftovers)
	}
}

// The walk of a scan finds the folders with nothing in them but files Windows or macOS leave;
// a folder with a game, with another folder, with a file that cannot be read, or with a hidden
// file of its own holds something.
func TestScanFindsEmptyFolders(t *testing.T) {
	folder := t.TempDir()
	for _, sub := range []string{"Empty", "Thumbs", "Parent/Child", "Game", "Kept"} {
		os.MkdirAll(filepath.Join(folder, sub), 0o755)
	}
	os.WriteFile(filepath.Join(folder, "Thumbs", "Thumbs.db"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(folder, "Thumbs", ".DS_Store"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(folder, "Game", "Game [0100000000010000][v0].nsp"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(folder, "Kept", ".keep"), []byte("x"), 0o644)

	empty := []string{}
	if err := scanFolder(folder, true, nil, &[]ExtendedFileInfo{}, nil, &empty, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	sort.Strings(empty)
	want := []string{filepath.Join(folder, "Empty"), filepath.Join(folder, "Parent", "Child"), filepath.Join(folder, "Thumbs")}
	if strings.Join(empty, "|") != strings.Join(want, "|") {
		t.Fatalf("empty folders: %v, want %v", empty, want)
	}
}

// A game whose name starts with a dot is a game; the "._" files of macOS, the temporary files
// of the app and the other hidden files are not.
func TestScanFindsGamesWhoseNameStartsWithADot(t *testing.T) {
	folder := t.TempDir()
	for _, name := range []string{".cat [0100000000010000][v0].nsz", "._.cat [0100000000010000][v0].nsz", ".keep", ".Game.nsp.tmp", "Game [0100000000020000][v0].nsp"} {
		os.WriteFile(filepath.Join(folder, name), []byte("x"), 0o644)
	}
	files := []ExtendedFileInfo{}
	leftovers := []LeftoverFile{}
	if err := scanFolder(folder, true, nil, &files, &leftovers, nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, file := range files {
		names = append(names, file.FileName)
	}
	sort.Strings(names)
	if strings.Join(names, "|") != ".cat [0100000000010000][v0].nsz|Game [0100000000020000][v0].nsp" || len(leftovers) != 1 {
		t.Fatalf("files: %v, leftovers: %v", names, leftovers)
	}
}

// A folder whose name starts with a dot is one of the library as any other (#266).
func TestScanReadsFoldersWithADot(t *testing.T) {
	folder := t.TempDir()
	os.MkdirAll(filepath.Join(folder, ".new", "Game"), 0o755)
	os.WriteFile(filepath.Join(folder, ".new", "Game", "Game [0100000000020000][v0].nsp"), []byte("x"), 0o644)
	files := []ExtendedFileInfo{}
	if err := scanFolder(folder, true, nil, &files, nil, nil, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || filepath.Clean(files[0].BaseFolder) != filepath.Join(folder, ".new", "Game") {
		t.Fatalf("the files: %+v", files)
	}
}

// the files deleted that wait in the quarantine are never part of the library
func TestScanSkipsTheQuarantine(t *testing.T) {
	folder := t.TempDir()
	kept := filepath.Join(folder, QUARANTINE_FOLDER, "1", "Zelda [01007EF00011E000][v0].nsp")
	if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kept, []byte("game"), 0o644); err != nil {
		t.Fatal(err)
	}
	files := []ExtendedFileInfo{}
	empty := []string{}
	if err := scanFolder(folder, true, nil, &files, nil, &empty, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	if len(files) != 0 {
		t.Fatalf("the scan must not find the files of the quarantine: %+v", files)
	}
}
