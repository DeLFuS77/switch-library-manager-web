package process

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// dlcNames are the names Organize gives the DLC files of the fixture, by the ID of each DLC.
func dlcNames(t *testing.T, local *db.LocalSwitchFilesDB, remote *db.SwitchTitlesDB, options settings.OrganizeOptions) map[string]string {
	t.Helper()
	ops, err := OrganizeByFolders(t.TempDir(), local, remote, options, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, op := range ops {
		for _, id := range []string{dlcOneID, dlcTwoID} {
			if op.Kind == OP_MOVE && hasTitleId(filepath.Base(op.To), id) {
				names[id] = filepath.Base(op.To)
			}
		}
	}
	return names
}

// The name of the game is written once in the name of a DLC file, also when the DLC writes it in
// another case, with other signs, or by the name the game had before it was given one by hand (#266).
func TestDlcFileNamesTellTheGameOnce(t *testing.T) {
	for _, c := range []struct{ name, game, edited, dlc, want string }{
		{"the same", "Sky Garden Story", "", "Sky Garden Story - Bees", "Sky Garden Story (Bees)"},
		{"in capitals", "Sky Garden Story", "", "SKY GARDEN STORY - Bees", "Sky Garden Story (Bees)"},
		{"with other signs", "Sky Garden: Story", "", "Sky Garden – Story Bees", "Sky Garden Story (Bees)"},
		{"without the subtitle", "Sky Garden: The Story", "", "Sky Garden - Bees", "Sky Garden The Story (Bees)"},
		{"in capitals, with nothing else", "Sky Garden Story", "", "SKY GARDEN STORY", "Sky Garden Story "},
		{"the game was given a name", "Sky Garden Story", "My Garden", "Sky Garden Story: Bees", "My Garden (Bees)"},
		{"the game was given a name, in capitals", "Sky Garden Story", "My Garden", "SKY GARDEN STORY DLC 1", "My Garden (DLC 1)"},
		{"another game", "Sky Garden Story", "", "Sky Racing Pack", "Sky Garden Story (Sky Racing Pack)"},
		{"without a name", "Sky Garden Story", "", "", "Sky Garden Story "},
	} {
		local, remote := fixtureLibrary(t, t.TempDir())
		title := remote.TitlesMap[groupID]
		title.Attributes.Name = c.game
		title.Dlc[dlcOneID] = db.TitleAttributes{Id: dlcOneID, Name: c.dlc}
		if c.edited != "" {
			remote.Edited = map[string]db.EditedTitle{strings.ToUpper(baseID): {Name: c.edited}}
		}
		want := c.want + "[" + strings.ToUpper(dlcOneID) + "][DLC][v0].nsp"
		if got := dlcNames(t, local, remote, organizeOptions())[dlcOneID]; got != want {
			t.Errorf("%s: %q, want %q", c.name, got, want)
		}
		options := organizeOptions()
		options.FoldersWithIds = true
		if got := dlcNames(t, local, remote, options)[dlcOneID]; got != want {
			t.Errorf("%s, with folders by ID: %q, want %q", c.name, got, want)
		}
	}
}

// With a language for the names, a game the titles database has no name for in it takes the one it
// gives itself, when the setting of the names of the game files is on, as its page does (#218, #266).
func TestOrganizeWithTheNameOfTheGameFile(t *testing.T) {
	names := func(titles map[string]string) *switchfs.Nacp {
		nacp := &switchfs.Nacp{TitleName: map[string]switchfs.NacpTitle{}}
		for language, name := range titles {
			nacp.TitleName[language] = switchfs.NacpTitle{Title: name}
		}
		return nacp
	}
	both := map[string]string{"AmericanEnglish": "Sky Garden Story", "French": "Histoire du jardin"}
	for _, c := range []struct {
		name, language, database, localized, edited string
		setting, inUpdate                           bool
		titles                                      map[string]string
		want                                        string
	}{
		{"no language", "", "Sky Garden Story", "", "", true, false, both, "Sky Garden Story"},
		{"the setting off", "fr", "Sky Garden Story", "", "", false, false, both, "Sky Garden Story"},
		{"the setting on", "fr", "Sky Garden Story", "", "", true, false, both, "Histoire du jardin"},
		{"the database first", "fr", "Sky Garden Story", "Le jardin", "", true, false, both, "Le jardin"},
		{"the name given by hand first", "fr", "Sky Garden Story", "", "My Garden", true, false, both, "My Garden"},
		{"no name in that language", "de", "Sky Garden Story", "", "", true, false, both, "Sky Garden Story"},
		{"in its update only", "fr", "Sky Garden Story", "", "", true, true, both, "Histoire du jardin"},
		{"Canadian French", "fr", "Sky Garden Story", "", "", true, false, map[string]string{"CanadianFrench": "Le jardin du ciel"}, "Le jardin du ciel"},
		{"a placeholder", "fr", "Sky Garden Story", "", "", true, false, map[string]string{"French": "-"}, "Sky Garden Story"},
		{"the French entry in Japanese", "fr", "Sky Garden Story", "", "", true, false, map[string]string{"French": "空の庭"}, "Sky Garden Story"},
		{"the database in Japanese, the setting off", "fr", "空の庭", "", "", false, false, both, "Histoire du jardin"},
	} {
		local, remote := fixtureLibrary(t, t.TempDir())
		files := local.TitlesMap[groupID]
		if c.inUpdate {
			update := files.Updates[65536]
			update.Metadata.Ncap = names(c.titles)
			files.Updates[65536] = update
		} else {
			files.File.Metadata.Ncap = names(c.titles)
		}
		remote.TitlesMap[groupID].Attributes.Name = c.database
		remote.TitlesMap[groupID].Dlc[dlcOneID] = db.TitleAttributes{Id: dlcOneID, Name: "SKY GARDEN STORY - Bees"}
		remote.Localized = map[string]map[string]db.LocalizedTitle{"fr": {}, "de": {}}
		if c.localized != "" {
			remote.Localized["fr"][strings.ToUpper(baseID)] = db.LocalizedTitle{Name: c.localized}
		}
		if c.edited != "" {
			remote.Edited = map[string]db.EditedTitle{strings.ToUpper(baseID): {Name: c.edited}}
		}
		options := organizeOptions()
		options.NameLanguage, options.NamesOfFiles = c.language, c.setting
		target := t.TempDir()
		ops, err := OrganizeByFolders(target, local, remote, options, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, op := range ops {
			if op.Kind != OP_MOVE {
				continue
			}
			found = true
			if !strings.HasPrefix(op.To, filepath.Join(target, c.want)+string(filepath.Separator)) || !strings.HasPrefix(filepath.Base(op.To), c.want+" ") {
				t.Errorf("%s: %s, want the name %q", c.name, op.To, c.want)
			}
			// the DLC tells the usual name of its game, whatever the one written
			if c.database == "Sky Garden Story" && hasTitleId(filepath.Base(op.To), dlcOneID) && !strings.HasPrefix(filepath.Base(op.To), c.want+" (Bees)") {
				t.Errorf("%s: %s, want the DLC without the name of its game", c.name, filepath.Base(op.To))
			}
		}
		if !found {
			t.Errorf("%s: nothing organized: %+v", c.name, ops)
		}
	}
}
