package process

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The template of the one who asked for it.
const bracketsTemplate = "[{MODIFIED}] {TITLE_NAME} [{DLC_NAME}][{TITLE_ID}][{REGION}][v{VERSION}]"

// dlcFileFixture organizes a game with a DLC called dlc in the titles database, in a file with the
// name file, and gives the name and the folder the file of the DLC would have.
func dlcFileFixture(t *testing.T, game string, dlc string, file string, options settings.OrganizeOptions) (string, string) {
	t.Helper()
	source := t.TempDir()
	local, remote := fixtureLibrary(t, source)
	if file != "" {
		local.TitlesMap[groupID].Dlc[dlcOneID] = db.SwitchFileInfo{ExtendedInfo: writeFixture(t, filepath.Join(source, file), "one"), Metadata: metadataForID(dlcOneID, 0)}
	}
	delete(local.TitlesMap[groupID].Dlc, dlcTwoID)
	remote.TitlesMap[groupID].Attributes.Name = game
	remote.TitlesMap[groupID].Dlc[dlcOneID] = db.TitleAttributes{Id: dlcOneID, Name: dlc}
	if dlc == "" {
		delete(remote.TitlesMap[groupID].Dlc, dlcOneID)
	}
	ops, err := OrganizeByFolders(t.TempDir(), local, remote, options, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range ops {
		if op.Kind == OP_MOVE && hasTitleId(filepath.Base(op.To), dlcOneID) {
			return filepath.Base(op.To), filepath.Base(filepath.Dir(op.To))
		}
	}
	t.Fatalf("the DLC is not organized: %+v", ops)
	return "", ""
}

// With the whole names, the file of a DLC has its name as the titles database writes it (#279).
func TestWholeDlcNames(t *testing.T) {
	id := "[" + strings.ToUpper(dlcOneID) + "]"
	for _, c := range []struct{ name, template, game, dlc, short, whole string }{
		{"the game in front", bracketsTemplate, "Sky Garden", "Sky Garden - Bees", "Sky Garden [Bees]", "Sky Garden [Sky Garden - Bees]"},
		{"the game in capitals", bracketsTemplate, "Sky Garden", "SKY GARDEN Bees", "Sky Garden [Bees]", "Sky Garden [SKY GARDEN Bees]"},
		{"with the word DLC", bracketsTemplate, "Sky Garden", "Sky Garden DLC Pack", "Sky Garden [DLC Pack]", "Sky Garden [Sky Garden DLC Pack]"},
		{"the word DLC in the template too", "{TITLE_NAME} DLC [{DLC_NAME}][{TITLE_ID}][{REGION}][v{VERSION}]", "Sky Garden", "Sky Garden Bees DLC", "Sky Garden DLC [Bees]", "Sky Garden DLC [Sky Garden Bees DLC]"},
		{"another name", bracketsTemplate, "Sky Garden", "Bees", "Sky Garden [Bees]", "Sky Garden [Bees]"},
		{"named as its game", bracketsTemplate, "Sky Garden", "SKY GARDEN™", "Sky Garden [SKY GARDEN™]", "Sky Garden [SKY GARDEN™]"},
	} {
		for _, whole := range []bool{false, true} {
			options := organizeOptions()
			options.SwitchSafeFileNames, options.FileNameTemplate, options.WholeDlcNames = false, c.template, whole
			want := c.short
			if whole {
				want = c.whole
			}
			want += id + "[US][v0].nsp"
			got, _ := dlcFileFixture(t, c.game, c.dlc, "", options)
			if got != want {
				t.Errorf("%s, whole %v: %q, want %q", c.name, whole, got, want)
			}
			// a file with that name already keeps it
			if again, _ := dlcFileFixture(t, c.game, c.dlc, got, options); again != got {
				t.Errorf("%s, whole %v, again: %q, want %q", c.name, whole, again, got)
			}
		}
	}
	// the folder of the DLC stays short
	options := organizeOptions()
	options.WholeDlcNames, options.FoldersWithIds = true, true
	if name, folder := dlcFileFixture(t, "Sky Garden", "Sky Garden - Bees", "", options); folder != "Bees "+id || !strings.HasPrefix(name, "Sky Garden (Sky Garden - Bees)") {
		t.Errorf("with folders by ID: %q in %q", name, folder)
	}
}

// A DLC with no name in the titles database, or one the names for the Switch cannot write, keeps the
// one its file has (#279).
func TestDlcKeepsTheNameOfItsFile(t *testing.T) {
	id := "[" + strings.ToUpper(dlcOneID) + "]"
	end := id + "[US][v0]"
	for _, c := range []struct {
		name, template, dlc, file, want string
		safe                            bool
	}{
		{"no name in the database", bracketsTemplate, "", "Sky Garden [Bees]" + end, "Sky Garden [Bees]" + end, false},
		{"a placeholder in the database", bracketsTemplate, " ", "Sky Garden [Bees]" + end, "Sky Garden [Bees]" + end, false},
		{"it was modified", bracketsTemplate, "", "[Modified] Sky Garden [Bees]" + end, "Sky Garden [Bees]" + end, false},
		{"the game had another name", bracketsTemplate, "", "The Garden [Bees]" + end, "Sky Garden [Bees]" + end, false},
		{"it was a copy", bracketsTemplate, "", "Sky Garden [Bees]" + end + "(2)", "Sky Garden [Bees]" + end, false},
		{"in Korean, for the Switch", bracketsTemplate, "큐브", "Sky Garden [Bees]" + end, "Sky Garden [Bees]" + end, true},
		{"in Korean", bracketsTemplate, "큐브", "Sky Garden [Bees]" + end, "Sky Garden [큐브]" + end, false},
		{"the database has one", bracketsTemplate, "Honey", "Sky Garden [Bees]" + end, "Sky Garden [Honey]" + end, false},
		{"brackets inside", "{TITLE_NAME} ({DLC_NAME})[{TITLE_ID}]", "", "Sky Garden (Bees (Deluxe))" + id, "Sky Garden (Bees (Deluxe))" + id, false},
		{"without brackets", "{TITLE_NAME} - {DLC_NAME} [{TITLE_ID}]", "", "Sky Garden - Bees " + id, "Sky Garden - Bees " + id, false},
		{"the region changed with its name", bracketsTemplate, "큐브", "Sky Garden [Bees]" + id + "[JP][v0]", "Sky Garden [Bees]" + end, true},
		{"it had no region", bracketsTemplate, "", "Sky Garden [Bees]" + id + "[v0]", "Sky Garden [Bees]" + end, false},
		{"other fields at the end", "{TITLE_NAME} [{DLC_NAME}] [{TITLE_ID}] [{REGION}] [{MODIFIED}] ({SIZE_MB})", "", "Sky Garden [Bees] " + id + " [Modified] (12MB)", "Sky Garden [Bees] " + id + " [US] (0MB)", false},
		{"the region without brackets", "{TITLE_NAME} [{DLC_NAME}][{TITLE_ID}] {REGION}", "", "Sky Garden [Bees]" + id + " JP", "Sky Garden [Bees]" + id + " US", false},
		// nothing to keep: no name is made up from the rest of the file name
		{"no name in the file, the region after it", "{TITLE_NAME} [{DLC_NAME}][{REGION}][{TITLE_ID}]", "", "Sky Garden [JP]" + id, "Sky Garden [US]" + id, false},
		{"no name in the file", bracketsTemplate, "", "Sky Garden " + end, "Sky Garden " + end, false},
		{"no name in the file, modified", bracketsTemplate, "", "[Modified] Sky Garden " + end, "Sky Garden " + end, false},
		{"no name in the file, the game had another", "{TITLE_NAME} ({DLC_NAME})[{TITLE_ID}]", "", "The Garden (2020) " + id, "Sky Garden " + id, false},
		{"another region in its place", bracketsTemplate, "", "Sky Garden [EU]" + id + "[v0]", "Sky Garden " + end, false},
		{"its region in its place", bracketsTemplate, "", "The Garden [US]" + id + "[v0]", "Sky Garden " + end, false},
		{"its type in its place", bracketsTemplate, "", "Sky Garden [DLC]" + id + "[v0]", "Sky Garden " + end, false},
		{"its version in its place", bracketsTemplate, "", "Sky Garden [v65536]" + id, "Sky Garden " + end, false},
		{"its languages in its place", bracketsTemplate, "", "Sky Garden [En,Ja,Fr]" + id + "[v0]", "Sky Garden " + end, false},
		{"its size in its place", bracketsTemplate, "", "Sky Garden [1.2 GB]" + id + "[v0]", "Sky Garden " + end, false},
		{"it was modified, in its place", bracketsTemplate, "", "Sky Garden [Modified]" + id + "[v0]", "Sky Garden " + end, false},
		{"only a number", bracketsTemplate, "", "Sky Garden [2]" + end, "Sky Garden " + end, false},
		{"another template", bracketsTemplate, "", "Sky Garden Bees " + id, "Sky Garden " + end, false},
		{"the region next to it", "{TITLE_NAME} [{REGION}][{DLC_NAME}][{TITLE_ID}]", "", "The Garden [US]" + id, "Sky Garden [US]" + id, false},
		{"a template without the name", "{TITLE_NAME} [{TITLE_ID}]", "", "Sky Garden [Bees]" + end, "Sky Garden " + id, false},
	} {
		options := organizeOptions()
		options.SwitchSafeFileNames, options.FileNameTemplate = c.safe, c.template
		got, _ := dlcFileFixture(t, "Sky Garden", c.dlc, c.file+".nsp", options)
		if got != c.want+".nsp" {
			t.Errorf("%s: %q, want %q", c.name, got, c.want+".nsp")
		}
		if again, _ := dlcFileFixture(t, "Sky Garden", c.dlc, got, options); again != got {
			t.Errorf("%s, again: %q, want %q", c.name, again, got)
		}
	}
	// the brackets of the name of the game are not the name of its DLC
	spaced := organizeOptions()
	spaced.SwitchSafeFileNames, spaced.FileNameTemplate = false, "{TITLE_NAME} ({DLC_NAME}) [{TITLE_ID}]"
	for file, want := range map[string]string{
		"Sky Garden (Deluxe) " + id:        "Sky Garden (Deluxe) " + id,
		"SKY GARDEN (Deluxe) " + id:        "Sky Garden (Deluxe) " + id,
		"Sky Garden (Deluxe) (Bees) " + id: "Sky Garden (Deluxe) (Bees) " + id,
	} {
		if got, _ := dlcFileFixture(t, "Sky Garden (Deluxe)", "", file+".nsp", spaced); got != want+".nsp" {
			t.Errorf("a game with brackets, %q: %q, want %q", file, got, want+".nsp")
		}
	}
	// its folder has that name too, and "DLC" with none
	options := organizeOptions()
	options.FoldersWithIds, options.FileNameTemplate = true, bracketsTemplate
	if _, folder := dlcFileFixture(t, "Sky Garden", "", "Sky Garden [Bees]"+end+".nsp", options); folder != "Bees "+id {
		t.Errorf("the folder: %q", folder)
	}
	if _, folder := dlcFileFixture(t, "Sky Garden", "", "", options); folder != "DLC "+id {
		t.Errorf("the folder without a name: %q", folder)
	}
}

// A name of the game that fills the file name gives room to the one of its DLC, in place of leaving
// it out; one that fits, or fits cut, stays as it was (#279).
func TestLongGameGivesRoomToItsDlc(t *testing.T) {
	game := strings.Repeat("하늘 정원 이야기 ", 4) + "끝"
	for _, whole := range []bool{false, true} {
		options := organizeOptions()
		options.SwitchSafeFileNames, options.FileNameTemplate, options.WholeDlcNames = false, bracketsTemplate, whole
		seen := map[string]bool{}
		for _, dlc := range []string{"꿀벌 세트", "나비 세트", strings.Repeat("고양이 옷 ", 20)} {
			name, _ := dlcFileFixture(t, game, dlc, "", options)
			start, rest, _ := strings.Cut(name, " [")
			if NameBytes(name) > maxNameBytes || !strings.HasPrefix(start, "하늘 정원 이야기") || !strings.HasPrefix(rest, string([]rune(dlc)[:5])) ||
				!strings.HasSuffix(name, "["+strings.ToUpper(dlcOneID)+"][US][v0].nsp") || seen[name] {
				t.Errorf("whole %v: %d bytes: %q", whole, NameBytes(name), name)
			}
			seen[name] = true
			if again, _ := dlcFileFixture(t, game, dlc, name, options); again != name {
				t.Errorf("whole %v, again: %q, want %q", whole, again, name)
			}
		}
	}
	// a name that is only cut leaves the one of the game whole
	options := organizeOptions()
	options.SwitchSafeFileNames, options.FileNameTemplate = false, bracketsTemplate
	if name, _ := dlcFileFixture(t, "Sky Garden", "Sky Garden - "+strings.Repeat("Bees and honey ", 30), "", options); !strings.HasPrefix(name, "Sky Garden [Bees and honey Bees") || NameBytes(name) > maxNameBytes {
		t.Errorf("only cut: %q", name)
	}
}
