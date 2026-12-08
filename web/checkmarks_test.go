package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// the content IDs of the titles of the made-up games of these tests
const (
	checkBaseNca   = "0000000000000000000000000000b45e"
	checkUpdateNca = "000000000000000000000000000ab0de"
	checkDlc1Nca   = "00000000000000000000000000000d11"
	checkDlc2Nca   = "00000000000000000000000000000d12"
	checkCnmtNca   = "00000000000000000000000000000c00"
)

// multiTitleGame is a game whose file holds the game, its update and two DLC, each title with the
// content IDs its metadata lists; the file is written in folder.
func multiTitleGame(t *testing.T, folder string, name string, contents bool) *db.SwitchGameFiles {
	t.Helper()
	if err := os.WriteFile(filepath.Join(folder, name), []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	file := db.ExtendedFileInfo{FileName: name, BaseFolder: folder, Size: 4}
	title := func(id string, version int, nca string) db.SwitchFileInfo {
		metadata := &switchfs.ContentMetaAttributes{TitleId: id, Version: version}
		if contents {
			metadata.Contents = map[string]switchfs.Content{"Program": {ID: nca}}
		}
		return db.SwitchFileInfo{ExtendedInfo: file, Metadata: metadata}
	}
	return &db.SwitchGameFiles{BaseExist: true, MultiContent: true, LatestUpdate: 65536,
		File:    title("0100000000050000", 0, checkBaseNca),
		Updates: map[int]db.SwitchFileInfo{65536: title("0100000000050800", 65536, checkUpdateNca)},
		Dlc: map[string]db.SwitchFileInfo{
			"0100000000051001": title("0100000000051001", 0, checkDlc1Nca),
			"0100000000051002": title("0100000000051002", 0, checkDlc2Nca),
		}}
}

// checksOf are the marks of the titles of a game: the game, its update and its two DLC.
func checksOf(c *fileChecks, game *db.SwitchGameFiles) []TitleCheck {
	return []TitleCheck{c.title(game.File), c.title(game.Updates[65536]), c.title(game.Dlc["0100000000051001"]), c.title(game.Dlc["0100000000051002"])}
}

// What the checks found of a file goes to the title whose metadata lists the NCA; what cannot be
// told of one title marks all the titles of the file, as found in the file.
func TestCheckMarksByTitle(t *testing.T) {
	folder := t.TempDir()
	game := multiTitleGame(t, folder, "Game [1G+1U+2D].nsz", true)
	nup := multiTitleGame(t, folder, "Game.nup", false)
	single := &db.SwitchGameFiles{BaseExist: true, File: db.SwitchFileInfo{ExtendedInfo: db.ExtendedFileInfo{FileName: "Other.nsp", BaseFolder: folder, Size: 4},
		Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000060000", Contents: map[string]switchfs.Content{"Program": {ID: checkBaseNca}}}}}
	localDB := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{"0100000000050": game, "0100000000070": nup, "0100000000060": single}}
	multi := checkPath(game.File.ExtendedInfo)
	marks := func(damaged map[string]string, unsigned map[string][]string, of *db.SwitchGameFiles) []TitleCheck {
		c := &fileChecks{damaged: damaged, unsigned: unsigned}
		c.index(localDB)
		return checksOf(c, of)
	}
	none, modified, corrupted := TitleCheck{}, TitleCheck{State: CHECK_MODIFIED}, TitleCheck{State: CHECK_CORRUPTED}
	inFile := func(check TitleCheck) TitleCheck {
		check.InFile = true
		return check
	}
	for _, test := range []struct {
		name     string
		damaged  map[string]string
		unsigned map[string][]string
		of       *db.SwitchGameFiles
		want     []TitleCheck
	}{
		{"an NCA of the update not signed", nil, map[string][]string{multi: {checkUpdateNca + ".ncz"}}, game, []TitleCheck{none, modified, none, none}},
		{"the metadata NCA of a title not signed", nil, map[string][]string{multi: {strings.ToUpper(checkCnmtNca) + ".cnmt.nca"}}, game,
			[]TitleCheck{inFile(modified), inFile(modified), inFile(modified), inFile(modified)}},
		{"a DLC damaged and the update modified", map[string]string{multi: "damaged file: " + checkDlc1Nca + ".ncz does not match its content ID: the file is damaged or was modified (section 1 does not match its hash)"},
			map[string][]string{multi: {checkUpdateNca + ".nca"}}, game, []TitleCheck{none, modified, corrupted, none}},
		{"damaged without the name of an NCA", map[string]string{multi: "damaged file: the file ends before its contents do"}, nil, game,
			[]TitleCheck{inFile(corrupted), inFile(corrupted), inFile(corrupted), inFile(corrupted)}},
		{"the damaged metadata NCA of a title", map[string]string{multi: "damaged file: " + checkCnmtNca + ".cnmt.nca: hash"}, nil, game,
			[]TitleCheck{inFile(corrupted), inFile(corrupted), inFile(corrupted), inFile(corrupted)}},
		{"a NUP damaged", map[string]string{checkPath(nup.File.ExtendedInfo): "damaged file: romfs/data.arc does not match its SHA-256"}, nil, nup,
			[]TitleCheck{inFile(corrupted), inFile(corrupted), inFile(corrupted), inFile(corrupted)}},
		{"another file", map[string]string{checkPath(nup.File.ExtendedInfo): "damaged file"}, map[string][]string{checkPath(single.File.ExtendedInfo): {"a.nca"}}, game,
			[]TitleCheck{none, none, none, none}},
	} {
		got := marks(test.damaged, test.unsigned, test.of)
		for i := range got {
			if got[i] != test.want[i] {
				t.Errorf("%s: title %d is %+v, want %+v", test.name, i, got[i], test.want[i])
			}
		}
	}

	// the metadata NCA of a DLC noted when the file was read: the DLC alone (#238)
	noted := multiTitleGame(t, folder, "Noted [1G+1U+2D].nsz", true)
	noted.Dlc["0100000000051001"].Metadata.MetaId = strings.ToUpper(checkCnmtNca)
	localDB.TitlesMap["0100000000080"] = noted
	c := &fileChecks{unsigned: map[string][]string{checkPath(noted.File.ExtendedInfo): {checkDlc1Nca + ".ncz", checkCnmtNca + ".cnmt.nca"}}}
	c.index(localDB)
	if got := checksOf(c, noted); got[0] != none || got[1] != none || got[2] != modified || got[3] != none {
		t.Errorf("a DLC with its metadata NCA modified: %+v", got)
	}
	delete(localDB.TitlesMap, "0100000000080")

	// a file of one title has nothing to tell apart: its metadata NCA is its own
	c = &fileChecks{unsigned: map[string][]string{checkPath(single.File.ExtendedInfo): {checkCnmtNca + ".cnmt.nca"}}}
	c.index(localDB)
	if got := c.title(single.File); got != modified {
		t.Errorf("one title: %+v", got)
	}

	// the game is marked by any of its titles, and a file without a result of its size is not checked
	c = &fileChecks{damaged: map[string]string{multi: "damaged file: " + checkDlc1Nca + ".ncz: hash"}, hashed: map[string]int64{multi: 4}}
	c.index(localDB)
	if m, d, u := c.game(game); m || !d || u {
		t.Errorf("game: modified %v, corrupted %v, unchecked %v", m, d, u)
	}
	c.hashed[multi] = 5
	if _, _, u := c.game(game); !u {
		t.Error("a result of another size does not count")
	}
	// the checks do not read the parts of a split NSP: nothing left to check; the first part of a
	// split NUP keeps the result of the whole file
	if !c.checked(db.ExtendedFileInfo{FileName: "00", BaseFolder: filepath.Join(folder, "Split.nsp"), Size: 4}) {
		t.Error("a part of a split NSP is not for the checks")
	}
	part := db.ExtendedFileInfo{FileName: "00", BaseFolder: filepath.Join(folder, "Split.nup"), Size: 4}
	if c.checked(part) {
		t.Error("a split NUP without a result")
	}
	c.hashed[checkPath(part)] = 1 << 32
	if !c.checked(part) {
		t.Error("a split NUP with the result of its whole file")
	}
	if damagedContent("damaged file: "+strings.ToUpper(checkDlc1Nca)+".NCZ: x") != checkDlc1Nca || damagedContent("damaged file: short.nca") != "" {
		t.Error("the NCA of a reason")
	}
}

// The filter File check of the Library takes the games with a title modified or corrupted, or a
// file not checked, counts them, goes with the other filters and is kept by smart collections.
func TestLibraryCheckFilter(t *testing.T) {
	web := newTestWeb(t)
	switchDB, localDB := testDatabases(t)
	withSwitch2Game(t, localDB)
	web.state.set(switchDB, localDB)
	store := web.verifications()
	known := localDB.TitlesMap["0100000000010"]
	signed := func(file db.ExtendedFileInfo, unsigned ...string) {
		path := filepath.Join(file.BaseFolder, file.FileName)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		store.setSignatures(path, info, unsigned)
	}
	signed(known.File.ExtendedInfo)
	signed(known.Updates[65536].ExtendedInfo, "a.nca")
	signed(known.Dlc["0100000000011001"].ExtendedInfo)
	split := localDB.TitlesMap["0100000000030"].File.ExtendedInfo
	path := filepath.Join(split.BaseFolder, split.FileName)
	info, _ := os.Stat(path)
	store.set(path, verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), Reason: "damaged file: the file ends too soon", Checked: time.Now(), Checker: verifyChecker})

	// a check of the signatures alone does not read the data: the files are not checked yet
	_, _, facets := web.getLibraryWithFacets(defaultFilter(), "en")
	if facets.CheckUnchecked != 2 {
		t.Fatalf("checked by their signatures alone: not checked %d", facets.CheckUnchecked)
	}
	hashed := func(file db.ExtendedFileInfo) {
		path := filepath.Join(file.BaseFolder, file.FileName)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		store.set(path, verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), OK: true, Checked: time.Now(), Checker: verifyChecker})
	}
	hashed(known.File.ExtendedInfo)
	hashed(known.Updates[65536].ExtendedInfo)
	hashed(known.Dlc["0100000000011001"].ExtendedInfo)
	web.invalidateDerived()

	_, _, facets = web.getLibraryWithFacets(defaultFilter(), "en")
	if facets.CheckModified != 1 || facets.CheckCorrupted != 1 || facets.CheckUnchecked != 1 {
		t.Fatalf("counts: modified %d, corrupted %d, not checked %d", facets.CheckModified, facets.CheckCorrupted, facets.CheckUnchecked)
	}
	for _, test := range []struct {
		check, keyword, want string
	}{
		{CHECK_MODIFIED, "", "0100000000010000"},
		{CHECK_CORRUPTED, "", "0100000000030000"},
		{CHECK_UNCHECKED, "", "0400486024DEC000"},
		{CHECK_MODIFIED, "Known", "0100000000010000"},
		{CHECK_CORRUPTED, "Known", ""},
	} {
		filter := defaultFilter()
		filter.Check, filter.Keyword = test.check, test.keyword
		filter.Normalize()
		items, _, _ := web.getLibraryWithFacets(filter, "en")
		got := ""
		for _, item := range items {
			got += item.Id
		}
		if got != test.want {
			t.Errorf("%s %q: %q, want %q", test.check, test.keyword, got, test.want)
		}
	}

	// the group in the filters of the Library, and the filter chosen above the games
	web.embedFS = os.DirFS("..")
	web.HandleIndex()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/index.html?check=modified", nil)
	request = request.WithContext(context.WithValue(request.Context(), principalKey{}, &Principal{Name: "bob", Role: ROLE_ADMIN}))
	web.router.ServeHTTP(recorder, request)
	body := recorder.Body.String()
	// a choice adds its check to the one chosen, which a click takes away (#242)
	if recorder.Code != http.StatusOK || !strings.Contains(body, "File check") || !strings.Contains(body, "check=modified%7Ccorrupted") ||
		!regexp.MustCompile(`<a class="filter-choice active" href="\?[^"]*" aria-current="true"><span class="bi bi-patch-exclamation`).MatchString(body) || !strings.Contains(body, "Not checked") {
		t.Fatalf("the group of the filter: %d\n%s", recorder.Code, body)
	}

	filter := &TitleItemFilter{Check: " Corrupted "}
	filter.Normalize()
	if filter.Check != CHECK_CORRUPTED || !filter.Active() || filter.SecondaryCount() != 1 || filter.query().Get("check") != CHECK_CORRUPTED {
		t.Errorf("a choice: %+v", filter)
	}
	filter = &TitleItemFilter{Check: "broken"}
	filter.Normalize()
	if filter.Check != "" {
		t.Errorf("not a choice: %q", filter.Check)
	}
	if got := cleanSmartQuery("check=modified&page=3"); !strings.Contains(got, "check=modified") || strings.Contains(got, "page") {
		t.Errorf("smart collection: %q", got)
	}
}

// The page of a game marks each title of a file with several: the game in its head, an update in
// the history of versions and a DLC in its row; what is not known of one title marks all of them,
// with a help that says so.
func TestGamePageCheckMarks(t *testing.T) {
	web := newTestWeb(t)
	folder := t.TempDir()
	game := multiTitleGame(t, folder, "Game [1G+1U+2D].nsz", true)
	switchDB := &db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{"0100000000050": {
		Attributes: db.TitleAttributes{Id: "0100000000050000", Name: "Packed Game"},
		Updates:    map[int]string{65536: "2020-01-01"},
		Dlc: map[string]db.TitleAttributes{
			"0100000000051001": {Id: "0100000000051001", Name: "First DLC"},
			"0100000000051002": {Id: "0100000000051002", Name: "Second DLC"},
		}}}}
	localDB := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{"0100000000050": game}}
	web.state.set(switchDB, localDB)
	web.embedFS = os.DirFS("..")
	web.HandleTitle()
	path := filepath.Join(folder, game.File.ExtendedInfo.FileName)
	info, _ := os.Stat(path)
	store := web.verifications()
	store.setSignatures(path, info, []string{checkUpdateNca + ".ncz"})
	store.set(path, verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), Reason: "damaged file: " + checkDlc1Nca + ".ncz: hash", Checked: time.Now(), Checker: verifyChecker})

	detail, _ := web.getTitleDetail("0100000000050000", "en")
	dlc := map[string]TitleCheck{}
	for _, entry := range detail.Dlc {
		dlc[entry.Id] = entry.File.Check
	}
	if detail.Base.Check.State != "" || len(detail.Versions) != 1 || detail.Versions[0].Check.State != CHECK_MODIFIED ||
		dlc["0100000000051001"].State != CHECK_CORRUPTED || dlc["0100000000051002"].State != "" {
		t.Fatalf("marks: game %+v, versions %+v, DLC %+v", detail.Base.Check, detail.Versions, dlc)
	}
	page := func() string {
		recorder := httptest.NewRecorder()
		web.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/title/0100000000050000.html", nil))
		return recorder.Body.String()
	}
	body := page()
	if strings.Count(body, `<span class="check-mark" data-hover-help>`) != 2 || !strings.Contains(body, `<span class="chip chip-warning"><span class="bi bi-patch-exclamation" aria-hidden="true"></span>Modified</span>`) ||
		!strings.Contains(body, `<span class="chip chip-danger"><span class="bi bi-x-circle" aria-hidden="true"></span>Corrupted</span>`) || strings.Contains(body, "without knowing in which") {
		t.Fatalf("one mark for the update and one for the DLC:\n%s", body)
	}

	// damaged without the name of an NCA: every title, with the help
	store.set(path, verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), Reason: "damaged file: the file ends too soon", Checked: time.Now(), Checker: verifyChecker})
	body = page()
	if strings.Count(body, `<span class="chip chip-danger help-name">`) != 4 || strings.Count(body, "Found in the file this title is in, without knowing in which of its titles.") != 4 {
		t.Fatalf("every title of the file:\n%s", body)
	}
}

// A copy the library keeps aside of a file (a duplicate, the same title in the other format)
// marks the titles of that file, in the filter and on the page of the game; an older version
// of an update is another title and does not.
func TestCheckMarksOfTheCopiesKeptAside(t *testing.T) {
	folder := t.TempDir()
	game := multiTitleGame(t, folder, "Game [1G+1U+2D].nsz", true)
	write := func(name string) db.ExtendedFileInfo {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		return db.ExtendedFileInfo{FileName: name, BaseFolder: folder, Size: 4}
	}
	// an update of one title kept as a .nx, with a NUP of it and an older update aside
	update := db.SwitchFileInfo{ExtendedInfo: write("Other [0100000000060800][v65536].nx"), Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000060800", Version: 65536}}
	other := &db.SwitchGameFiles{BaseExist: true, LatestUpdate: 65536,
		File:    db.SwitchFileInfo{ExtendedInfo: write("Other [0100000000060000][v0].nsp"), Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000060000"}},
		Updates: map[int]db.SwitchFileInfo{65536: update}}
	nupCopy := write("Other [0100000000060800][v65536].nup")
	older := write("Other [0100000000060800][v0].nsp")
	gameCopy := write("Game [1G+1U+2D] (1).nsz")
	localDB := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{"0100000000050": game, "0100000000060": other},
		Skipped: map[db.ExtendedFileInfo]db.SkippedFile{
			nupCopy:  {ReasonCode: db.REASON_OTHER_FORMAT, ReasonText: "same game in the other format, a NUP for emulators and an NSP or XCI to install: both kept (" + checkPath(update.ExtendedInfo) + ")"},
			older:    {ReasonCode: db.REASON_OLD_UPDATE, ReasonText: "old update file, newer update exist locally (" + checkPath(update.ExtendedInfo) + ")"},
			gameCopy: {ReasonCode: db.REASON_DUPLICATE, ReasonText: "duplicate base file (" + checkPath(game.File.ExtendedInfo) + ")"},
		}}

	// the marks of the titles, from the results alone
	c := &fileChecks{damaged: map[string]string{checkPath(nupCopy): "damaged file: romfs/data.arc does not match its SHA-256", checkPath(older): "damaged file: x"},
		unsigned: map[string][]string{checkPath(gameCopy): {checkDlc2Nca + ".ncz"}}}
	c.index(localDB)
	if got := c.title(update); got != (TitleCheck{State: CHECK_CORRUPTED}) {
		t.Errorf("the update with a damaged NUP aside: %+v", got)
	}
	if got := c.title(other.File); got != (TitleCheck{}) {
		t.Errorf("the game of that update: %+v", got)
	}
	modified := TitleCheck{State: CHECK_MODIFIED}
	if got := checksOf(c, game); got[0] != (TitleCheck{}) || got[1] != (TitleCheck{}) || got[2] != (TitleCheck{}) || got[3] != modified {
		t.Errorf("the titles of a modified duplicate: %+v", got)
	}
	// a damage the copy does not tell of one title marks every title of the file it copies
	c = &fileChecks{damaged: map[string]string{checkPath(gameCopy): "damaged file: the file ends too soon"}}
	c.index(localDB)
	if got := checksOf(c, game); got[0] != (TitleCheck{State: CHECK_CORRUPTED, InFile: true}) || got[3] != got[0] {
		t.Errorf("a duplicate damaged without the name of an NCA: %+v", got)
	}
	// the copy and the file both flagged: the worst, the title's own first
	c = &fileChecks{damaged: map[string]string{checkPath(gameCopy): "damaged file: the file ends too soon"},
		unsigned: map[string][]string{checkPath(game.File.ExtendedInfo): {checkBaseNca + ".ncz"}}}
	c.index(localDB)
	if got := c.title(game.File); got != (TitleCheck{State: CHECK_CORRUPTED, InFile: true}) {
		t.Errorf("modified and a damaged copy: %+v", got)
	}
	c = &fileChecks{damaged: map[string]string{checkPath(older): "damaged file: x"}}
	c.index(localDB)
	if got := c.title(update); got != (TitleCheck{}) {
		t.Errorf("an older update damaged: %+v", got)
	}

	// the filter of the Library and the page of the game, from verify.json
	web := newTestWeb(t)
	switchDB := &db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{
		"0100000000060": {Attributes: db.TitleAttributes{Id: "0100000000060000", Name: "Other Game"}, Updates: map[int]string{65536: "2020-01-01"}}}}
	web.state.set(switchDB, localDB)
	store := web.verifications()
	path := checkPath(nupCopy)
	info, _ := os.Stat(path)
	store.set(path, verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), Reason: "damaged file: romfs/data.arc does not match its SHA-256", Checked: time.Now(), Checker: verifyChecker})
	filter := defaultFilter()
	filter.Check = CHECK_CORRUPTED
	filter.Normalize()
	items, _, facets := web.getLibraryWithFacets(filter, "en")
	if facets.CheckCorrupted != 1 || len(items) != 1 || items[0].Id != "0100000000060000" {
		t.Fatalf("the filter: %d %+v", facets.CheckCorrupted, items)
	}
	detail, _ := web.getTitleDetail("0100000000060000", "en")
	if detail.Base.Check.State != "" || len(detail.Versions) != 1 || detail.Versions[0].Check != (TitleCheck{State: CHECK_CORRUPTED}) {
		t.Fatalf("the page of the game: game %+v, versions %+v", detail.Base.Check, detail.Versions)
	}
}
