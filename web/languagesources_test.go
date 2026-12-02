package web

import (
	"reflect"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

func nacpFile(flags uint32) db.SwitchFileInfo {
	return db.SwitchFileInfo{Metadata: &switchfs.ContentMetaAttributes{Ncap: &switchfs.Nacp{SupportedLanguageFlag: flags}}}
}

// The languages of the game files come from the newest update, else from the game; a file that
// gives none (a NUP, data of older versions) leaves them to the ones of every region, else of
// the database.
func TestChooseLanguages(t *testing.T) {
	database := []string{"en", "ja"}
	regional := db.RegionalTitle{Languages: []string{"en", "ja", "zh-hans"}}
	english, chinese := uint32(1<<switchfs.AmericanEnglish|1<<switchfs.BritishEnglish), uint32(1<<switchfs.Chinese|1<<switchfs.Taiwanese)
	local := &db.SwitchGameFiles{BaseExist: true, File: nacpFile(english), LatestUpdate: 65536,
		Updates: map[int]db.SwitchFileInfo{65536: nacpFile(english | chinese | 1<<switchfs.Thai)}}

	check := func(name string, local *db.SwitchGameFiles, nacpFirst bool, merge bool, want []string, wantFrom string) {
		t.Helper()
		got, from := chooseLanguages(database, local, regional, nacpFirst, merge)
		if !reflect.DeepEqual(got, want) || from != wantFrom {
			t.Errorf("%s: got %v from %q, want %v from %q", name, got, from, want, wantFrom)
		}
	}
	check("off", local, false, false, database, "")
	check("the newest update", local, true, true, []string{"en", "th", "zh-hans", "zh-hant"}, db.LANGUAGES_FROM_UPDATE)
	noUpdate := &db.SwitchGameFiles{BaseExist: true, File: nacpFile(english)}
	check("the game", noUpdate, true, false, []string{"en"}, db.LANGUAGES_FROM_GAME)
	// an update read from a NUP gives no languages: the ones of the game
	nup := &db.SwitchGameFiles{BaseExist: true, File: nacpFile(english), LatestUpdate: 65536, Updates: map[int]db.SwitchFileInfo{65536: nacpFile(0)}}
	check("an update without languages", nup, true, false, []string{"en"}, db.LANGUAGES_FROM_GAME)
	nothing := &db.SwitchGameFiles{BaseExist: true, File: nacpFile(0)}
	check("files without languages, every region", nothing, true, true, regional.Languages, db.LANGUAGES_FROM_REGIONS)
	check("files without languages, the database", nothing, true, false, database, "")
	check("not in the library", nil, true, true, regional.Languages, db.LANGUAGES_FROM_REGIONS)
	if got, from := chooseLanguages(regional.Languages, nil, regional, false, true); from != "" || !reflect.DeepEqual(got, regional.Languages) {
		t.Errorf("the same languages as the database are the database's: %v %q", got, from)
	}
}

// Turned on, the languages of the files or of every region take the place of the ones of the
// database; turned off, those come back, also to titles made before. The database is left as
// it is.
func TestLanguageSources(t *testing.T) {
	web := newTestWeb(t)
	game := &db.SwitchTitle{Attributes: db.TitleAttributes{Id: "0100000000030000", Name: "Card Quest", Languages: []string{"en", "ja"}}}
	other := &db.SwitchTitle{Attributes: db.TitleAttributes{Id: "0100000000040000", Name: "Plain Game", Languages: []string{"en"}}}
	regions, err := db.LoadRegionalTitles(strings.NewReader(`{"0100000000040000": {"languages": ["en", "ko"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	switchDB := &db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{"0100000000030": game, "0100000000040": other}, Regions: regions}
	localDB := &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{
		"0100000000030": {BaseExist: true, File: db.SwitchFileInfo{Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000030000",
			Ncap: &switchfs.Nacp{SupportedLanguageFlag: 1<<switchfs.AmericanEnglish | 1<<switchfs.Korean,
				TitleName: map[string]switchfs.NacpTitle{"AmericanEnglish": {Title: "Card Quest"}}}}}},
	}}

	off := web.withLibraryTitles(switchDB, localDB)
	if off.TitlesMap["0100000000030"] != game || off.TitlesMap["0100000000040"] != other {
		t.Fatal("off: the titles of the database")
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.NacpLanguagesFirst, s.MergeRegionLanguages = true, true })
	on := web.withLibraryTitles(switchDB, localDB)
	if title := on.TitlesMap["0100000000030"]; !reflect.DeepEqual(title.Attributes.Languages, []string{"en", "ko"}) || title.LanguagesFrom != db.LANGUAGES_FROM_GAME {
		t.Fatalf("on: the languages of the game files, got %v from %q", title.Attributes.Languages, title.LanguagesFrom)
	}
	if title := on.TitlesMap["0100000000040"]; !reflect.DeepEqual(title.Attributes.Languages, []string{"en", "ko"}) || title.LanguagesFrom != db.LANGUAGES_FROM_REGIONS {
		t.Fatalf("on: the languages of every region for a game not in the library, got %v from %q", title.Attributes.Languages, title.LanguagesFrom)
	}
	if !reflect.DeepEqual(game.Attributes.Languages, []string{"en", "ja"}) || switchDB.TitlesMap["0100000000030"] != game {
		t.Fatal("the database is left as it is")
	}
	again := web.withLibraryTitles(on, localDB)
	if title := again.TitlesMap["0100000000030"]; title.LanguagesFrom != db.LANGUAGES_FROM_GAME || !reflect.DeepEqual(*title.DatabaseLanguages, []string{"en", "ja"}) {
		t.Fatalf("made again with it on: %+v", title)
	}
	appSettings := settings.ReadSettings(web.dataFolder)
	if note := languagesSource(again.TitlesMap["0100000000030"], appSettings); note != "from the game" {
		t.Fatalf("the note of the game page: %q", note)
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.NacpLanguagesFirst, s.MergeRegionLanguages = false, false })
	back := web.withLibraryTitles(again, localDB)
	for prefix, want := range map[string][]string{"0100000000030": {"en", "ja"}, "0100000000040": {"en"}} {
		if title := back.TitlesMap[prefix]; !reflect.DeepEqual(title.Attributes.Languages, want) || title.DatabaseLanguages != nil || title.LanguagesFrom != "" {
			t.Fatalf("turned off: the languages of the database again, got %+v", title)
		}
	}
	if note := languagesSource(back.TitlesMap["0100000000030"], settings.ReadSettings(web.dataFolder)); note != "" {
		t.Fatalf("no note when both are off: %q", note)
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.MergeRegionLanguages = true })
	if note := languagesSource(game, settings.ReadSettings(web.dataFolder)); note != "from the database" {
		t.Fatalf("the database's, said when an option is on: %q", note)
	}
}

func TestLanguageSourceTextsAreTranslated(t *testing.T) {
	texts := []string{"Languages from the game files first", "Merge the languages of all regions", "from the update", "from the game", "from the database",
		"from all regions", "Nintendo eShop", "Other regions", "Simplified Chinese", "Traditional Chinese",
		"With your keys, a game shows the languages written in the files of its newest update in your library, else of the game, instead of the ones of the titles database. The Language filter follows it.",
		"A game shows the languages it has in the stores of every region together, not only the ones of the store the titles database took it from. The languages of the game files come first when that option is on."}
	for _, zone := range regionZones {
		texts = append(texts, zone.Name)
	}
	for _, text := range texts {
		for _, lang := range i18n.SupportedLanguages {
			if _, ok := i18n.Translations[lang][text]; !ok && lang != i18n.DEFAULT_LANGUAGE {
				t.Errorf("no %s translation for %q", lang, text)
			}
		}
	}
}
