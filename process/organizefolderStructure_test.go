package process

import (
	"go.uber.org/zap"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

const (
	baseID    = "0100e95004039000"
	updateID  = "0100e95004039800"
	dlcOneID  = "0100e9500403a001"
	dlcTwoID  = "0100e9500403a002"
	groupID   = "0100e95004039"
	gameTitle = "Test Game"
)

func metadataForID(id string, version int) *switchfs.ContentMetaAttributes {
	return &switchfs.ContentMetaAttributes{TitleId: id, Version: version}
}

func writeFixture(t *testing.T, path string, contents string) db.ExtendedFileInfo {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0644); err != nil {
		t.Fatal(err)
	}
	return db.ExtendedFileInfo{BaseFolder: filepath.Dir(path), FileName: filepath.Base(path), Size: int64(len(contents))}
}

func assertExists(t *testing.T, path string, want bool) {
	t.Helper()
	_, err := os.Stat(path)
	if want && err != nil {
		t.Errorf("expected %s to exist: %v", path, err)
	}
	if !want && err == nil {
		t.Errorf("expected %s not to exist", path)
	}
}

func fixtureLibrary(t *testing.T, source string) (*db.LocalSwitchFilesDB, *db.SwitchTitlesDB) {
	t.Helper()
	local := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{
		groupID: {
			File:      db.SwitchFileInfo{ExtendedInfo: writeFixture(t, filepath.Join(source, "base.nsp"), "base"), Metadata: metadataForID(baseID, 0)},
			BaseExist: true,
			Updates: map[int]db.SwitchFileInfo{
				65536: {ExtendedInfo: writeFixture(t, filepath.Join(source, "update.nsp"), "update"), Metadata: metadataForID(updateID, 65536)},
			},
			Dlc: map[string]db.SwitchFileInfo{
				dlcOneID: {ExtendedInfo: writeFixture(t, filepath.Join(source, "dlc-one.nsp"), "one"), Metadata: metadataForID(dlcOneID, 0)},
				dlcTwoID: {ExtendedInfo: writeFixture(t, filepath.Join(source, "dlc-two.nsp"), "two"), Metadata: metadataForID(dlcTwoID, 0)},
			},
		},
	}, Skipped: map[db.ExtendedFileInfo]db.SkippedFile{}}
	remote := &db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{
		groupID: {Attributes: db.TitleAttributes{Id: "0100E95004039000", Name: gameTitle, Region: "US"}, Dlc: map[string]db.TitleAttributes{
			dlcOneID: {Id: dlcOneID, Name: gameTitle + " - Expansion"},
			dlcTwoID: {Id: dlcTwoID, Name: gameTitle + " - Expansion"},
		}},
	}}
	return local, remote
}

func organizeOptions() settings.OrganizeOptions {
	return settings.OrganizeOptions{
		CreateFolderPerGame: true,
		FolderNameTemplate:  "{TITLE_NAME}",
		RenameFiles:         true,
		FileNameTemplate:    "{TITLE_NAME} ({DLC_NAME})[{TITLE_ID}][{TYPE}][v{VERSION}]",
		UpdatesFolder:       "Updates",
		DlcFolder:           "DLC",
		SwitchSafeFileNames: true,
	}
}

func countKind(ops []Operation, kind string) int {
	n := 0
	for _, op := range ops {
		if op.Kind == kind && op.Error == "" {
			n++
		}
	}
	return n
}

func failedOps(ops []Operation) []Operation {
	failed := []Operation{}
	for _, op := range ops {
		if op.Error != "" {
			failed = append(failed, op)
		}
	}
	return failed
}

func TestOrganizePreviewThenRun(t *testing.T) {
	baseFolder := t.TempDir()
	source := filepath.Join(baseFolder, "incoming")
	local, remote := fixtureLibrary(t, source)
	options := organizeOptions()

	preview, err := OrganizeByFolders(baseFolder, local, remote, options, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if countKind(preview, OP_MOVE) != 4 || len(failedOps(preview)) != 0 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	// a preview must not touch the disk
	assertExists(t, filepath.Join(source, "base.nsp"), true)
	assertExists(t, filepath.Join(baseFolder, gameTitle), false)

	result, err := OrganizeByFolders(baseFolder, local, remote, options, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(failedOps(result)) != 0 {
		t.Fatalf("unexpected errors: %+v", failedOps(result))
	}

	game := filepath.Join(baseFolder, gameTitle)
	expected := []string{
		filepath.Join(game, "Test Game [0100E95004039000][BASE][v0].nsp"),
		filepath.Join(game, "Updates", "Test Game [0100E95004039800][UPD][v65536].nsp"),
		filepath.Join(game, "DLC", "Test Game (Expansion)[0100E9500403A001][DLC][v0].nsp"),
		// same DLC name, different ID: numbered instead of overwriting the first one
		filepath.Join(game, "DLC", "Test Game (Expansion)[0100E9500403A002][DLC][v0].nsp"),
	}
	for _, path := range expected {
		assertExists(t, path, true)
	}
	assertExists(t, filepath.Join(source, "base.nsp"), false)

	// the preview listed exactly what was done
	for i, op := range preview {
		if op.Kind != result[i].Kind || op.From != result[i].From || op.To != result[i].To {
			t.Fatalf("preview %d (%+v) differs from result (%+v)", i, op, result[i])
		}
	}
}

func TestOrganizeNumbersCollidingDlcNames(t *testing.T) {
	baseFolder := t.TempDir()
	local, remote := fixtureLibrary(t, filepath.Join(baseFolder, "incoming"))
	options := organizeOptions()
	options.FileNameTemplate = "{TITLE_NAME} - {DLC_NAME} [{TYPE}]"

	ops, err := OrganizeByFolders(baseFolder, local, remote, options, false, nil)
	if err != nil || len(failedOps(ops)) != 0 {
		t.Fatalf("err=%v failed=%+v", err, failedOps(ops))
	}
	dlc := filepath.Join(baseFolder, gameTitle, "DLC")
	assertExists(t, filepath.Join(dlc, "Test Game - Expansion [DLC].nsp"), true)
	assertExists(t, filepath.Join(dlc, "Test Game - Expansion [DLC](1).nsp"), true)
}

func TestOrganizeNeverOverwritesFiles(t *testing.T) {
	baseFolder := t.TempDir()
	source := filepath.Join(baseFolder, "incoming")
	local, remote := fixtureLibrary(t, source)
	options := organizeOptions()
	options.RenameFiles = false
	options.UpdatesFolder = ""
	options.DlcFolder = ""

	existing := filepath.Join(baseFolder, gameTitle, "base.nsp")
	writeFixture(t, existing, "another game")

	ops, err := OrganizeByFolders(baseFolder, local, remote, options, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// with the same name it would have, it is left where it is, with a warning and no error
	if failed := failedOps(ops); len(failed) != 0 {
		t.Fatalf("a name taken at the destination is no error: %+v", failed)
	}
	if !hasOp(ops, OP_SKIP, REASON_NAME_TAKEN_AT_DESTINATION) {
		t.Fatalf("the name taken is told: %+v", ops)
	}
	if data, _ := os.ReadFile(existing); string(data) != "another game" {
		t.Fatal("existing file was overwritten")
	}
	assertExists(t, filepath.Join(source, "base.nsp"), true)
}

func hasOp(ops []Operation, kind string, reason string) bool {
	for _, op := range ops {
		if op.Kind == kind && op.Reason == reason && op.Error == "" {
			return true
		}
	}
	return false
}

// A file whose new name is taken where it would go gets the new name in its own folder: with a
// warning, not an error, in the preview as in the run, and nothing is overwritten.
func TestOrganizeRenamesInPlaceWhenTheNameIsTaken(t *testing.T) {
	const name = "Test Game [0100E95004039000][BASE][v0].nsp"
	for _, test := range []struct {
		existing string
		reason   string
	}{
		{"another game", REASON_RENAMED_NAME_TAKEN},
		// "base" is the content of the file organized: a copy of the same size
		{"copy", REASON_RENAMED_DUPLICATE},
	} {
		baseFolder := t.TempDir()
		source := filepath.Join(baseFolder, "incoming")
		local, remote := fixtureLibrary(t, source)
		existing := filepath.Join(baseFolder, gameTitle, name)
		writeFixture(t, existing, test.existing)

		for _, dryRun := range []bool{true, false} {
			ops, err := OrganizeByFolders(baseFolder, local, remote, organizeOptions(), dryRun, nil)
			if err != nil {
				t.Fatal(err)
			}
			if failed := failedOps(ops); len(failed) != 0 {
				t.Fatalf("no error: %+v", failed)
			}
			renamed := false
			for _, op := range ops {
				if op.Kind == OP_MOVE && op.From == filepath.Join(source, "base.nsp") {
					renamed = op.To == filepath.Join(source, name) && op.Reason == test.reason
				}
			}
			if !renamed {
				t.Fatalf("renamed in its folder (dry run %v): %+v", dryRun, ops)
			}
		}
		assertExists(t, filepath.Join(source, name), true)
		assertExists(t, filepath.Join(source, "base.nsp"), false)
		if data, _ := os.ReadFile(existing); string(data) != test.existing {
			t.Fatal("existing file was overwritten")
		}
	}
}

// When the new name is taken in its own folder too, the file is left as it is.
func TestOrganizeLeavesAFileWhenItsNameIsTakenEverywhere(t *testing.T) {
	const name = "Test Game [0100E95004039000][BASE][v0].nsp"
	baseFolder := t.TempDir()
	source := filepath.Join(baseFolder, "incoming")
	local, remote := fixtureLibrary(t, source)
	writeFixture(t, filepath.Join(baseFolder, gameTitle, name), "another game")
	writeFixture(t, filepath.Join(source, name), "a third one")

	ops, err := OrganizeByFolders(baseFolder, local, remote, organizeOptions(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if failed := failedOps(ops); len(failed) != 0 || !hasOp(ops, OP_SKIP, REASON_NAME_TAKEN_AT_DESTINATION) {
		t.Fatalf("left as it is, with a warning: %+v", ops)
	}
	assertExists(t, filepath.Join(source, "base.nsp"), true)
	if data, _ := os.ReadFile(filepath.Join(source, name)); string(data) != "a third one" {
		t.Fatal("the file in its folder was overwritten")
	}
}

// A copy of the same size where a file would go is a duplicate: the file is left where it
// is, without an error, and nothing is overwritten.
func TestOrganizeLeavesDuplicatesWhereTheyAre(t *testing.T) {
	baseFolder := t.TempDir()
	source := filepath.Join(baseFolder, "incoming")
	local, remote := fixtureLibrary(t, source)
	options := organizeOptions()
	options.RenameFiles = false
	options.UpdatesFolder = ""
	options.DlcFolder = ""

	original, _ := os.ReadFile(filepath.Join(source, "base.nsp"))
	existing := filepath.Join(baseFolder, gameTitle, "base.nsp")
	writeFixture(t, existing, strings.Repeat("x", len(original)))

	ops, err := OrganizeByFolders(baseFolder, local, remote, options, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if failed := failedOps(ops); len(failed) != 0 {
		t.Fatalf("a duplicate is no error: %+v", failed)
	}
	skipped := false
	for _, op := range ops {
		if op.Kind == OP_SKIP && op.Reason == REASON_DUPLICATE_AT_DESTINATION {
			skipped = true
		}
	}
	if !skipped {
		t.Fatalf("the duplicate is told: %+v", ops)
	}
	assertExists(t, filepath.Join(source, "base.nsp"), true)
}

// A game without an English name in the titles database or in itself is named by its name in
// another language before the name of its file; a placeholder name does not count.
func TestNameInAnotherLanguage(t *testing.T) {
	nacp := func(names map[string]string) *db.SwitchGameFiles {
		titles := map[string]switchfs.NacpTitle{}
		for language, name := range names {
			titles[language] = switchfs.NacpTitle{Title: name}
		}
		return &db.SwitchGameFiles{File: db.SwitchFileInfo{
			ExtendedInfo: db.ExtendedFileInfo{FileName: "d4r1k dun6630n 8453.nsp"},
			Metadata:     &switchfs.ContentMetaAttributes{Ncap: &switchfs.Nacp{TitleName: titles}}}}
	}
	if name := getTitleName(nil, nacp(map[string]string{"Spanish": "Mazmorra Oscura", "Japanese": "暗いダンジョン"})); name != "Mazmorra Oscura" {
		t.Fatalf("a Latin name first: %q", name)
	}
	if name := getTitleName(nil, nacp(map[string]string{"Japanese": "暗いダンジョン"})); name != "暗いダンジョン" {
		t.Fatalf("the Japanese name before the file name: %q", name)
	}
	placeholder := &db.SwitchTitle{Attributes: db.TitleAttributes{Name: "-"}}
	if name := getTitleName(placeholder, nacp(map[string]string{})); name != "d4r1k dun6630n 8453" {
		t.Fatalf("a placeholder name does not count: %q", name)
	}
}

// A file without a title ID in its name names its folder without its extension.
func TestNameFromAFileWithoutTitleId(t *testing.T) {
	files := &db.SwitchGameFiles{File: db.SwitchFileInfo{ExtendedInfo: db.ExtendedFileInfo{FileName: "h0t0t g4m3 8453.nsp"}}}
	if name := getTitleName(nil, files); name != "h0t0t g4m3 8453" {
		t.Fatalf("name: %q", name)
	}
	files.File.ExtendedInfo.FileName = "Game [0100000000010000][v0].nsp"
	if name := getTitleName(nil, files); name != "Game" {
		t.Fatalf("name: %q", name)
	}
}

// A name with no letter left by the names for the Switch (Chinese, Korean) takes the one of
// its file, or Unknown Title, instead of a folder called "_".
func TestAsciiFallbackName(t *testing.T) {
	if name := safeName("暗黑地牢"); name != "" {
		t.Fatalf("safe name: %q", name)
	}
	files := &db.SwitchGameFiles{File: db.SwitchFileInfo{ExtendedInfo: db.ExtendedFileInfo{FileName: "Unknown Title [0100CF6011A2C000][v0].nsz"}}}
	if name := asciiFallbackName(files); name != "Unknown Title" {
		t.Fatalf("from the file: %q", name)
	}
	files.File.ExtendedInfo.FileName = "暗黑地牢 [0100CF6011A2C000][v0].nsz"
	if name := asciiFallbackName(files); name != "Unknown Title" {
		t.Fatalf("no letter in the file either: %q", name)
	}
	// the numbers of a name are not a name: 符文工房4 特别版 is not "4"
	files.File.ExtendedInfo.FileName = "符文工房4 特别版 [0100E21011446000][v0].nsp"
	if name := asciiFallbackName(files); name != "Unknown Title" {
		t.Fatalf("numbers only: %q", name)
	}
	if hasLetter(safeName("符文工房4 特别版")) || !hasLetter(safeName("Pokémon 剣")) {
		t.Fatal("letters of the safe names")
	}
}

func TestOrganizeSubfoldersWithoutGameFolders(t *testing.T) {
	baseFolder := t.TempDir()
	source := filepath.Join(baseFolder, "incoming")
	local, remote := fixtureLibrary(t, source)
	options := organizeOptions()
	options.CreateFolderPerGame = false
	options.RenameFiles = false

	ops, err := OrganizeByFolders(baseFolder, local, remote, options, false, nil)
	if err != nil || len(failedOps(ops)) != 0 {
		t.Fatalf("err=%v failed=%+v", err, failedOps(ops))
	}
	// relative subfolders are resolved against the library folder, not the working directory
	assertExists(t, filepath.Join(source, "base.nsp"), true)
	assertExists(t, filepath.Join(baseFolder, "Updates", "update.nsp"), true)
	assertExists(t, filepath.Join(baseFolder, "DLC", "dlc-one.nsp"), true)
}

func TestOrganizeSkipsSplitFilesAndMissingBase(t *testing.T) {
	baseFolder := t.TempDir()
	split := writeFixture(t, filepath.Join(baseFolder, "Split.nsp", "00"), "part")
	orphan := writeFixture(t, filepath.Join(baseFolder, "orphan-update.nsp"), "upd")
	local := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{
		"0100000000010": {BaseExist: true, IsSplit: true, File: db.SwitchFileInfo{ExtendedInfo: split, Metadata: metadataForID("0100000000010000", 0)}},
		"0100000000020": {Updates: map[int]db.SwitchFileInfo{65536: {ExtendedInfo: orphan, Metadata: metadataForID("0100000000020800", 65536)}}},
	}}
	options := organizeOptions()

	// no titles database available
	ops, err := OrganizeByFolders(baseFolder, local, nil, options, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// the split file and the update without its game are left where they are, both told
	if countKind(ops, OP_SKIP) != 2 || countKind(ops, OP_MOVE) != 0 {
		t.Fatalf("expected the split file and the orphan update to be skipped: %+v", ops)
	}
	for _, op := range ops {
		if op.From == filepath.Join(orphan.BaseFolder, orphan.FileName) && op.Reason != REASON_NO_BASE {
			t.Fatalf("the orphan update without its reason: %+v", op)
		}
	}
	assertExists(t, filepath.Join(baseFolder, "Split.nsp", "00"), true)

	options.ProcessWhenMissingBaseGame = true
	ops, err = OrganizeByFolders(baseFolder, local, nil, options, false, nil)
	if err != nil || countKind(ops, OP_MOVE) != 1 {
		t.Fatalf("orphan update should be organized: err=%v ops=%+v", err, ops)
	}
	assertExists(t, filepath.Join(baseFolder, "orphan-update.nsp"), false)
}

func TestOrganizeRejectsInvalidOptions(t *testing.T) {
	local := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{}}
	options := organizeOptions()
	options.FileNameTemplate = "{VERSION}"
	if _, err := OrganizeByFolders(t.TempDir(), local, nil, options, true, nil); err == nil {
		t.Fatal("expected template validation error")
	}
	if _, err := OrganizeByFolders("", local, nil, organizeOptions(), true, nil); err == nil {
		t.Fatal("expected an error without library folder")
	}
}

func TestDeleteOldUpdates(t *testing.T) {
	baseFolder := t.TempDir()
	oldUpdate := writeFixture(t, filepath.Join(baseFolder, "Game", "old.nsp"), "old")
	duplicate := writeFixture(t, filepath.Join(baseFolder, "Other", "duplicate.nsp"), "dup")
	changed := writeFixture(t, filepath.Join(baseFolder, "changed.nsp"), "changed")
	unsupported := writeFixture(t, filepath.Join(baseFolder, "readme.txt"), "txt")
	changedInDB := changed
	changedInDB.Size = 1

	local := &db.LocalSwitchFilesDB{Skipped: map[db.ExtendedFileInfo]db.SkippedFile{
		oldUpdate:   {ReasonCode: db.REASON_OLD_UPDATE},
		duplicate:   {ReasonCode: db.REASON_DUPLICATE},
		changedInDB: {ReasonCode: db.REASON_OLD_UPDATE},
		unsupported: {ReasonCode: db.REASON_UNSUPPORTED_TYPE},
	}}
	options := settings.OrganizeOptions{DeleteEmptyFolders: true}

	preview := DeleteOldUpdates(baseFolder, local, options, true, nil)
	if countKind(preview, OP_DELETE) != 1 || len(failedOps(preview)) != 1 {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	assertExists(t, filepath.Join(baseFolder, "Game", "old.nsp"), true)

	ops := DeleteOldUpdates(baseFolder, local, options, false, nil)
	if len(failedOps(ops)) != 1 || !strings.Contains(failedOps(ops)[0].Error, "changed") {
		t.Fatalf("a file changed since the scan must not be deleted: %+v", ops)
	}
	assertExists(t, filepath.Join(baseFolder, "Game", "old.nsp"), false)
	assertExists(t, filepath.Join(baseFolder, "Game"), false)
	assertExists(t, filepath.Join(baseFolder, "changed.nsp"), true)
	assertExists(t, filepath.Join(baseFolder, "readme.txt"), true)
	// duplicates are only deleted on request
	assertExists(t, filepath.Join(baseFolder, "Other", "duplicate.nsp"), true)
	assertExists(t, baseFolder, true)

	options.DeleteDuplicateFiles = true
	DeleteOldUpdates(baseFolder, local, options, false, nil)
	assertExists(t, filepath.Join(baseFolder, "Other", "duplicate.nsp"), false)
}

func TestApplyTemplate(t *testing.T) {
	data := map[string]string{
		settings.TEMPLATE_TITLE_NAME: "Pokémon™: Let’s Go, Eevee!",
		settings.TEMPLATE_TITLE_ID:   "0100187003a36000",
		settings.TEMPLATE_VERSION:    "0",
		settings.TEMPLATE_DLC_NAME:   "",
	}
	got := applyTemplate(data, nameStyle{safe: true}, "{TITLE_NAME} ({DLC_NAME})[{TITLE_ID}][v{VERSION}]", 0)
	// unsafe characters (™ ! :) are dropped, ’ is ' and the empty "()" is removed
	if got != "Pokémon Let's Go, Eevee [0100187003A36000][v0]" {
		t.Fatalf("unexpected safe name %q", got)
	}
	if strings.ContainsAny(got, `/\?%*:;=|"<>`) || strings.Contains(got, "  ") {
		t.Fatalf("name contains illegal characters: %q", got)
	}
	if got := applyTemplate(data, nameStyle{}, "{TITLE_NAME}", 2); !strings.HasSuffix(got, "(2)") {
		t.Fatalf("name try suffix missing: %q", got)
	}
}

// The kanji the names for the Switch drop leave no space inside the brackets, nor brackets with
// nothing inside, and the kana after a small kana is kept: "( serekusho 1)" and "( se.hold )"
// were the names of these DLC.
func TestSafeNamesAfterDroppedKanji(t *testing.T) {
	template := "{TITLE_NAME} ({DLC_NAME})[{TITLE_ID}][v{VERSION}]"
	for _, c := range []struct{ title, dlc, want string }{
		{"カゼノリフレ -SAMPLE-", "カゼノリフレ -SAMPLE- 追加セレクション1", "kazenorifure -SAMPLE- (serekushon 1)[010003900350D00F][v0]"},
		{"森の物語 for Nintendo Switch", "森の物語 for Nintendo Switch 特典セット券", "no for Nintendo Switch (setto)[010003900350D00F][v0]"},
		{"Game", "追加楽曲", "Game [010003900350D00F][v0]"},
		{"Game", "[追加] 楽曲 <特典>", "Game [010003900350D00F][v0]"},
	} {
		data := map[string]string{
			settings.TEMPLATE_TITLE_NAME: c.title,
			settings.TEMPLATE_DLC_NAME:   c.dlc,
			settings.TEMPLATE_TITLE_ID:   "010003900350d00f",
			settings.TEMPLATE_VERSION:    "0",
		}
		if got := applyTemplate(data, nameStyle{safe: true}, template, 0); got != c.want {
			t.Errorf("%s: %q, want %q", c.dlc, got, c.want)
		}
	}
	if got := safeName("追加 (楽曲セレクション1) [特典]"); got != " (serekushon 1) " {
		t.Errorf("safe name: %q", got)
	}
}

func TestRomajiKeepsTheKanaAfterASmallKana(t *testing.T) {
	for text, want := range map[string]string{
		"セレクション1": "serekushon 1",
		"セレクション":  "serekushon",
		"しょうねん":   "shounen",
		"キャラ":     "kyara",
		"トウキョウ":   "toukyou",
		"ジャンプ":    "janpu",
		"チョコ":     "choko",
		"セット":     "setto",
		"セッ":      "se",
		"ファイナル":   "fainaru",
		"ウィ":      "wi",
		"ほん1":     "hon 1",
		"Pokémon": "Pokémon",
	} {
		if got := romaji(text); got != want {
			t.Errorf("%s: %q, want %q", text, got, want)
		}
	}
}

// The folders the run took files from go when they are left empty, or with nothing but files
// Windows or macOS leave, deepest first with the parents they leave empty; a folder with a file,
// a hidden one of its own too, stays with its parents, and a folder the run did not touch and
// the scan did not find empty is not looked at.
func TestDeleteEmptyFolders(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"a/b/c", "d", "e/f", "g", "h", "untouched"} {
		os.MkdirAll(filepath.Join(root, dir), 0755)
	}
	os.WriteFile(filepath.Join(root, "e", "f", "game.nsp"), []byte("x"), 0644)
	os.WriteFile(filepath.Join(root, "g", ".DS_Store"), []byte("x"), 0644)
	os.WriteFile(filepath.Join(root, "h", ".hidden"), []byte("x"), 0644)
	ops := &fileOperations{logger: zap.NewNop().Sugar()}
	// files moved out of these folders
	for _, dir := range []string{"a/b/c", "d", "e/f", "g", "h"} {
		ops.record(Operation{Kind: OP_MOVE, From: filepath.Join(root, dir, "x.nsp"), To: filepath.Join(root, "x.nsp")}, nil)
	}
	moves := len(ops.operations)
	ops.deleteEmptyFolders(root, []string{root}, nil)
	for _, gone := range []string{"a", "d", "g"} {
		if _, err := os.Stat(filepath.Join(root, gone)); !os.IsNotExist(err) {
			t.Errorf("%s stays", gone)
		}
	}
	for _, kept := range []string{"e/f", "h", "untouched"} {
		if _, err := os.Stat(filepath.Join(root, kept)); err != nil {
			t.Errorf("%s was deleted", kept)
		}
	}
	if len(ops.operations)-moves != 5 {
		t.Fatalf("operations: %+v", ops.operations[moves:])
	}
}

// The folders left empty go with the parents they leave empty, up to the library folder, which
// stays; a folder with a hidden file stays, and nothing outside the library is touched.
func TestRemoveEmptyFolders(t *testing.T) {
	library := t.TempDir()
	outside := t.TempDir()
	for _, dir := range []string{"Game/Updates", "Game/DLC", "Other/DLC", "Kept"} {
		os.MkdirAll(filepath.Join(library, dir), 0o755)
	}
	os.WriteFile(filepath.Join(library, "Kept", ".DS_Store"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(outside, "empty"), 0o755)
	removed := RemoveEmptyFolders([]string{
		filepath.Join(library, "Game", "Updates"), filepath.Join(library, "Game", "DLC"),
		filepath.Join(library, "Kept"), filepath.Join(outside, "empty"), library,
	}, []string{library})
	if len(removed) != 3 {
		t.Fatalf("Game/Updates, Game/DLC and Game: %v", removed)
	}
	for _, kept := range []string{"", "Other/DLC", "Kept"} {
		if _, err := os.Stat(filepath.Join(library, kept)); err != nil {
			t.Errorf("%q stays", kept)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "empty")); err != nil {
		t.Error("nothing outside the library is deleted")
	}
}

// A cartridge with several games is named after all of them, once, in a folder of its own,
// and not moved again as the update of one of them.
func TestOrganizeNamesACartridgeWithSeveralGames(t *testing.T) {
	baseFolder := t.TempDir()
	card := writeFixture(t, filepath.Join(baseFolder, "Second", "Updates", "Second [0100000000020800][v65536].xcz"), "card")
	game := func(id string) *db.SwitchGameFiles {
		return &db.SwitchGameFiles{BaseExist: true, MultiContent: true, File: db.SwitchFileInfo{ExtendedInfo: card, Metadata: metadataForID(id, 0)},
			Updates: map[int]db.SwitchFileInfo{65536: {ExtendedInfo: card, Metadata: metadataForID(id[:13]+"800", 65536)}}, Dlc: map[string]db.SwitchFileInfo{}}
	}
	local := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{
		"0100000000010": game("0100000000010000"),
		"0100000000020": game("0100000000020000"),
	}}
	remote := &db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{
		"0100000000010": {Attributes: db.TitleAttributes{Id: "0100000000010000", Name: "First Game"}},
		"0100000000020": {Attributes: db.TitleAttributes{Id: "0100000000020000", Name: "Second Game"}},
	}}
	result, err := OrganizeByFolders(baseFolder, local, remote, organizeOptions(), false, nil)
	if err != nil || len(failedOps(result)) != 0 {
		t.Fatalf("organize: %v %+v", err, failedOps(result))
	}
	if countKind(result, OP_MOVE) != 1 {
		t.Fatalf("the card is moved once: %+v", result)
	}
	assertExists(t, filepath.Join(baseFolder, "First Game + Second Game", "First Game + Second Game [0100000000010000][2 games].xcz"), true)
	assertExists(t, filepath.Join(card.BaseFolder, card.FileName), false)

	if got := collectionName([]string{"Alphadia Genesis 2", "Asdivine Cross", "Chroma Quaternion", "Ruinverse"}, 0); got != "Alphadia Genesis 2 + Asdivine Cross + Chroma Quaternion + Ruinverse" {
		t.Fatalf("four short names fit: %s", got)
	}
	long := []string{strings.Repeat("A", 50), strings.Repeat("B", 50), strings.Repeat("C", 50), strings.Repeat("D", 50)}
	if got := collectionName(long, 0); got != long[0]+" + "+long[1]+" + 2 more" {
		t.Fatalf("long names: %s", got)
	}
	// the two volumes of a collection fit
	if got := collectionName([]string{"Mega Man Battle Network Legacy Collection Vol. 1", "Mega Man Battle Network Legacy Collection Vol. 2"}, 0); strings.Contains(got, "more") {
		t.Fatalf("two volumes: %s", got)
	}
	// a game without a name that can be written counts in the more, and none at all is a Collection
	if got := collectionName([]string{"Mom Hid My Game 2"}, 1); got != "Mom Hid My Game 2 + 1 more" {
		t.Fatalf("unnamed: %s", got)
	}
	if got := collectionName(nil, 2); got != "Collection" {
		t.Fatalf("no names: %s", got)
	}
	// a Japanese name that loses its letters is not used, unless the English one is known
	japanese := &db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{"0100e8b01eb54": {Attributes: db.TitleAttributes{Name: "ファミコン探偵倶楽部"}}},
		Localized: map[string]map[string]db.LocalizedTitle{}}
	safe := settings.OrganizeOptions{SwitchSafeFileNames: true}
	if got := collectionGameName(japanese, "0100e8b01eb54", nil, safe); got != "" {
		t.Fatalf("a name that loses its letters: %q", got)
	}
	japanese.Localized["en"] = map[string]db.LocalizedTitle{"0100E8B01EB54000": {Name: "Famicom Detective Club"}}
	if got := collectionGameName(japanese, "0100e8b01eb54", nil, safe); got != "Famicom Detective Club" {
		t.Fatalf("the English name: %q", got)
	}
}

// With folders by ID, the game folder has its ID, the update goes to a folder with the ID of
// the update and each DLC to its own folder with its ID, inside the DLC folder.
func TestOrganizeFoldersWithIds(t *testing.T) {
	for _, named := range []bool{true, false} {
		baseFolder := t.TempDir()
		local, remote := fixtureLibrary(t, filepath.Join(baseFolder, "incoming"))
		options := organizeOptions()
		options.FoldersWithIds = true
		updates, dlc := "Updates [0100E95004039800]", "DLC"
		if !named {
			options.UpdatesFolder, options.DlcFolder = "", ""
			updates = "Update [0100E95004039800]"
		}
		ops, err := OrganizeByFolders(baseFolder, local, remote, options, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		game := filepath.Join(baseFolder, "Test Game [0100E95004039000]")
		want := map[string]bool{
			game:                         true,
			filepath.Join(game, updates): true,
			filepath.Join(game, dlc, "Expansion [0100E9500403A001]"): true,
			filepath.Join(game, dlc, "Expansion [0100E9500403A002]"): true,
		}
		for _, op := range ops {
			if op.Kind != OP_MOVE {
				continue
			}
			if !want[filepath.Dir(op.To)] {
				t.Errorf("named %v: %s goes to %s", named, filepath.Base(op.From), filepath.Dir(op.To))
			}
			delete(want, filepath.Dir(op.To))
		}
		if len(want) != 0 {
			t.Errorf("named %v: folders without a file: %v", named, want)
		}
	}
	// a template with the ID already is left as it is
	options := organizeOptions()
	options.FoldersWithIds, options.FolderNameTemplate = true, "[{TITLE_ID}] {TITLE_NAME}"
	if name := getFolderName(options, map[string]string{settings.TEMPLATE_TITLE_NAME: "Game", settings.TEMPLATE_TITLE_ID: baseID}); name != "[0100E95004039000] Game" {
		t.Fatalf("the template with the ID: %s", name)
	}
}

// The folder of a DLC takes away the name of its game when the DLC starts with it, written in
// any case and with any signs, or with two of its words and a dash or a colon; a DLC without a
// name gets "DLC".
func TestDlcFolderName(t *testing.T) {
	for _, test := range []struct{ dlc, game, want string }{
		{"KonoSuba God's Blessing on this Wonderful World Love For These Clothes Of Desire - Darkness Special Swimsuit",
			"KONOSUBA - God's Blessing on this Wonderful World Love For These Clothes Of Desire", "Darkness Special Swimsuit"},
		{"WRC Generations - Porsche 911 GT3 RS RGT Extra liveries", "WRC Generations The Official Game", "Porsche 911 GT3 RS RGT Extra liveries"},
		{"Dead Cells: Rise of the Giant", "Dead Cells", "Rise of the Giant"},
		{"Test Game - Expansion", "Test Game", "Expansion"},
		// a few words in common without a dash: another name, left whole
		{"TT Isle of Man 2 Ducati 900SS TT - Mike Hailwood 1978", "TT Isle of Man Ride on the Edge 2", "TT Isle of Man 2 Ducati 900SS TT - Mike Hailwood 1978"},
		{"Super Mario Bros. Wonder", "Super Mario Odyssey", "Super Mario Bros. Wonder"},
		{"Special Soul Pact Quest", "Labyrinth of Galleria The Moon Society", "Special Soul Pact Quest"},
		// nothing left once the game is taken away: the name stays
		{"Dead Cells", "Dead Cells", "Dead Cells"},
		{"", "Unknown Title", "DLC"},
		{"  ", "Unknown Title", "DLC"},
	} {
		if got := dlcFolderName(test.dlc, test.game); got != test.want {
			t.Errorf("%q of %q: %q, want %q", test.dlc, test.game, got, test.want)
		}
	}
}

// With folders by ID, a DLC the titles database does not name goes to a folder "DLC [ID]",
// not to one named by its ID only.
func TestOrganizeFoldersWithIdsNamesADlcWithoutName(t *testing.T) {
	baseFolder := t.TempDir()
	local, remote := fixtureLibrary(t, filepath.Join(baseFolder, "incoming"))
	delete(remote.TitlesMap[groupID].Dlc, dlcTwoID)
	options := organizeOptions()
	options.FoldersWithIds = true
	ops, err := OrganizeByFolders(baseFolder, local, remote, options, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(baseFolder, "Test Game [0100E95004039000]", "DLC", "DLC [0100E9500403A002]")
	for _, op := range ops {
		if op.Kind == OP_MOVE && filepath.Base(op.From) == "dlc-two.nsp" {
			if filepath.Dir(op.To) != want {
				t.Fatalf("the DLC without a name goes to %s, want %s", filepath.Dir(op.To), want)
			}
			return
		}
	}
	t.Fatalf("the DLC without a name is not moved: %+v", ops)
}

// With folders by ID but every DLC in the DLC folder, the game and its update get their ID and
// the DLC go to the DLC folder without a folder each, which keeps the paths shorter.
func TestOrganizeFoldersWithIdsAndDlcInOneFolder(t *testing.T) {
	baseFolder := t.TempDir()
	local, remote := fixtureLibrary(t, filepath.Join(baseFolder, "incoming"))
	options := organizeOptions()
	options.FoldersWithIds, options.DlcInOneFolder = true, true
	ops, err := OrganizeByFolders(baseFolder, local, remote, options, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	game := filepath.Join(baseFolder, "Test Game [0100E95004039000]")
	want := map[string]string{
		"base.nsp":    game,
		"update.nsp":  filepath.Join(game, "Updates [0100E95004039800]"),
		"dlc-one.nsp": filepath.Join(game, "DLC"),
		"dlc-two.nsp": filepath.Join(game, "DLC"),
	}
	for _, op := range ops {
		if op.Kind != OP_MOVE {
			continue
		}
		if folder := want[filepath.Base(op.From)]; filepath.Dir(op.To) != folder {
			t.Errorf("%s goes to %s, want %s", filepath.Base(op.From), filepath.Dir(op.To), folder)
		}
		delete(want, filepath.Base(op.From))
	}
	if len(want) != 0 {
		t.Errorf("not moved: %v", want)
	}
}

// The cleanup deletes the folders the scan found empty, also the ones with nothing but files
// Windows or macOS leave, which go with them, and the parents they leave empty; a folder with a
// hidden file of its own stays. The preview lists them.
func TestDeleteFoldersFoundEmpty(t *testing.T) {
	root := t.TempDir()
	for _, folder := range []string{"Empty", "Thumbs", "Parent/Child", "Kept"} {
		os.MkdirAll(filepath.Join(root, folder), 0o755)
	}
	writeFixture(t, filepath.Join(root, "Thumbs", "Thumbs.db"), "x")
	writeFixture(t, filepath.Join(root, "Thumbs", "._Game.nsp"), "x")
	writeFixture(t, filepath.Join(root, "Kept", ".keep"), "x")
	known := []string{filepath.Join(root, "Empty"), filepath.Join(root, "Thumbs"), filepath.Join(root, "Parent", "Child")}

	preview := newFileOperations(true)
	preview.deleteEmptyFolders(root, []string{root}, known)
	if countKind(preview.operations, OP_DELETE) != 3 {
		t.Fatalf("the preview lists the folders found empty: %+v", preview.operations)
	}
	assertExists(t, filepath.Join(root, "Empty"), true)

	ops := newFileOperations(false)
	ops.deleteEmptyFolders(root, []string{root}, known)
	for _, folder := range []string{"Empty", "Thumbs", "Parent/Child", "Parent"} {
		assertExists(t, filepath.Join(root, folder), false)
	}
	assertExists(t, filepath.Join(root, "Kept", ".keep"), true)
	if len(failedOps(ops.operations)) != 0 {
		t.Fatalf("no error: %+v", failedOps(ops.operations))
	}
}

// A preview that takes no file out of a folder, with no folder found empty, tells of no empty
// folder: the note that the folders left empty are deleted was listed as one empty folder,
// without a name, that could not be deleted (#202). One that moves a file out of its folder
// tells it.
func TestEmptyFoldersNoteOnlyWhenAFolderCanEmpty(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "Game"), 0o755)
	writeFixture(t, filepath.Join(root, "Game", "game.nsp"), "x")

	preview := newFileOperations(true)
	preview.deleteEmptyFolders(root, []string{root}, nil)
	if len(preview.operations) != 0 {
		t.Fatalf("nothing changes, no empty folder is told: %+v", preview.operations)
	}

	// a file renamed in its folder leaves it as full as it was
	preview = newFileOperations(true)
	preview.record(Operation{Kind: OP_MOVE, From: filepath.Join(root, "Game", "game.nsp"), To: filepath.Join(root, "Game", "Game.nsp")}, nil)
	preview.deleteEmptyFolders(root, []string{root}, nil)
	if countKind(preview.operations, OP_CLEANUP) != 0 {
		t.Fatalf("a rename empties no folder: %+v", preview.operations)
	}

	preview = newFileOperations(true)
	preview.record(Operation{Kind: OP_MOVE, From: filepath.Join(root, "Game", "game.nsp"), To: filepath.Join(root, "Other", "game.nsp")}, nil)
	preview.deleteEmptyFolders(root, []string{root}, nil)
	if countKind(preview.operations, OP_CLEANUP) != 1 {
		t.Fatalf("a file moved out of its folder can leave it empty: %+v", preview.operations)
	}
}

// Two DLC with the same file name, kept as they are (renaming off): the second can take no
// other name, so it stays where it is, told, instead of trying names for ever.
func TestOrganizeKeepsTwoDlcWithTheSameNameWhenNotRenaming(t *testing.T) {
	baseFolder := t.TempDir()
	source := filepath.Join(baseFolder, "incoming")
	local, remote := fixtureLibrary(t, source)
	for _, game := range local.TitlesMap {
		two := game.Dlc[dlcTwoID]
		two.ExtendedInfo = writeFixture(t, filepath.Join(source, "other", "dlc-one.nsp"), "two")
		game.Dlc[dlcTwoID] = two
	}
	options := organizeOptions()
	options.RenameFiles = false

	done := make(chan []Operation, 1)
	go func() {
		ops, err := OrganizeByFolders(baseFolder, local, remote, options, false, nil)
		if err != nil {
			t.Error(err)
		}
		done <- ops
	}()
	select {
	case ops := <-done:
		if failed := failedOps(ops); len(failed) != 0 {
			t.Fatalf("a name taken is no error: %+v", failed)
		}
		dlc := filepath.Join(baseFolder, gameTitle, "DLC", "dlc-one.nsp")
		if data, _ := os.ReadFile(dlc); string(data) != "one" && string(data) != "two" {
			t.Fatal("one of the DLC goes to its folder")
		}
		assertExists(t, filepath.Join(source, "dlc-one.nsp"), false)
		assertExists(t, filepath.Join(source, "other", "dlc-one.nsp"), true)
	case <-time.After(10 * time.Second):
		t.Fatal("organizing never ended")
	}
}

// A file with several DLC of a game is placed once: its second DLC is not another file with its
// name, even when the files keep their names (#266).
func TestOrganizeFileWithSeveralDlcIsNotItsOwnDuplicate(t *testing.T) {
	for _, folder := range []string{"incoming", gameTitle} {
		baseFolder := t.TempDir()
		source := filepath.Join(baseFolder, folder)
		local, remote := fixtureLibrary(t, source)
		pack := writeFixture(t, filepath.Join(source, "dlc-pack.nsp"), "pack")
		local.TitlesMap[groupID].Dlc = map[string]db.SwitchFileInfo{
			dlcOneID: {ExtendedInfo: pack, Metadata: metadataForID(dlcOneID, 0)},
			dlcTwoID: {ExtendedInfo: pack, Metadata: metadataForID(dlcTwoID, 0)},
		}
		options := organizeOptions()
		options.RenameFiles = false
		options.UpdatesFolder = ""
		options.DlcFolder = ""

		for _, dryRun := range []bool{true, false} {
			ops, err := OrganizeByFolders(baseFolder, local, remote, options, dryRun, nil)
			if err != nil {
				t.Fatal(err)
			}
			if failed := failedOps(ops); len(failed) != 0 || countKind(ops, OP_SKIP) != 0 {
				t.Fatalf("no warning in %s (dry run %v): %+v", folder, dryRun, ops)
			}
		}
		assertExists(t, filepath.Join(baseFolder, gameTitle, "dlc-pack.nsp"), true)
	}
}
