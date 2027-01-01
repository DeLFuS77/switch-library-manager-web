package web

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// netLanguageLibrary is a library of one game the titles database knows, with its name and its
// cover in Korean.
func netLanguageLibrary(t *testing.T, web *Web, cover string) {
	t.Helper()
	dir := t.TempDir()
	name := "Known Game [0100000000020000][v0].nsp"
	os.WriteFile(filepath.Join(dir, name), []byte("data"), 0644)
	known := &db.SwitchTitle{Attributes: db.TitleAttributes{Id: "0100000000020000", Name: "Known Game"}}
	switchDB := &db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{"0100000000020": known},
		Localized: map[string]map[string]db.LocalizedTitle{"ko": {"0100000000020000": {Name: "알려진 게임", IconUrl: "https://img.example/ko-known.jpg"}}}}
	web.state.set(switchDB, &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{
		"0100000000020": {Icon: cover, BaseExist: true,
			File: db.SwitchFileInfo{ExtendedInfo: db.ExtendedFileInfo{FileName: name, BaseFolder: dir, Size: 4},
				Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000020000"}}},
	}})
	web.netFilesForget()
}

func netCatalogOf(t *testing.T, console *client, address string, auth string) netCatalog {
	t.Helper()
	got := console.do("GET", address, nil, "Authorization", auth)
	var catalog netCatalog
	if err := json.Unmarshal(got.Body.Bytes(), &catalog); err != nil || got.Code != http.StatusOK {
		t.Fatalf("the catalog %s: %d %s", address, got.Code, got.Body.String())
	}
	if len(catalog.Games) != 1 {
		t.Fatalf("the games of %s: %+v", address, catalog.Games)
	}
	return catalog
}

// A console that names its language gets the name and the cover of each game in it; without a
// language, or with one SLMW does not know, the ones of the list.
func TestNetCatalogInTheLanguageOfTheConsole(t *testing.T) {
	web, admin, key := netWeb(t)
	coversInLanguage.Store(true)
	defer coversInLanguage.Store(false)
	noteLanguageImage("https://img.example/ko-known.jpg")
	cover := strings.Repeat("ab", 32) + ".jpg"
	netLanguageLibrary(t, web, cover)
	console := &client{t: t, handler: admin.handler}
	auth := basic("switch", key)

	plain := netCatalogOf(t, console, "/install/catalog?ncz=native", auth).Games[0]
	if plain.Name != "Known Game" || plain.Cover != netInstallCover+cover {
		t.Fatalf("without a language: %+v", plain)
	}
	if raw := console.do("GET", "/install/catalog?ncz=native", nil, "Authorization", auth).Body.String(); strings.Contains(raw, `"language"`) {
		t.Fatalf("a catalog without a language tells one: %s", raw)
	}
	inKorean := netCatalogOf(t, console, "/install/catalog?ncz=native&lang=ko", auth)
	korean := inKorean.Games[0]
	if korean.Name != "알려진 게임" || korean.Cover != netInstallCover+"ko-known.jpg" || inKorean.Language == nil || *inKorean.Language != "ko" {
		t.Fatalf("in Korean: %+v, language %v", korean, inKorean.Language)
	}
	// a language whose names are not loaded yet (noted already: loading, nothing downloaded here):
	// the names of the list, and the console is told
	web.languages.mutex.Lock()
	web.languages.seen["de"] = true
	web.languages.mutex.Unlock()
	inGerman := netCatalogOf(t, console, "/install/catalog?ncz=native&lang=de", auth)
	if inGerman.Games[0].Name != plain.Name || inGerman.Language == nil || *inGerman.Language != "" {
		t.Fatalf("in German, not loaded: %+v, language %v", inGerman.Games[0], inGerman.Language)
	}
	if inEnglish := netCatalogOf(t, console, "/install/catalog?ncz=native&lang=en", auth); inEnglish.Language == nil || *inEnglish.Language != "en" {
		t.Fatalf("in English: language %v", inEnglish.Language)
	}
	web.languages.mutex.Lock()
	noted := web.languages.seen["ko"]
	web.languages.mutex.Unlock()
	if !noted {
		t.Fatal("the language of the console is not noted, so its titles are not loaded")
	}
	for _, unknown := range []string{"xx", "../ko", "KO", ""} {
		catalog := netCatalogOf(t, console, "/install/catalog?ncz=native&lang="+unknown, auth)
		if got := catalog.Games[0]; got.Name != plain.Name || got.Cover != plain.Cover || catalog.Language != nil {
			t.Fatalf("an unknown language %q: %+v, language %v", unknown, got, catalog.Language)
		}
	}
	web.languages.mutex.Lock()
	defer web.languages.mutex.Unlock()
	for lang := range web.languages.seen {
		if lang != "ko" && lang != "de" {
			t.Fatalf("an unknown language noted: %q", lang)
		}
	}
}

// The cover of a game in another language is given like the one of the list; any other image is not.
func TestNetCoverKnownTakesTheCoversInOtherLanguages(t *testing.T) {
	web, admin, key := netWeb(t)
	coversInLanguage.Store(true)
	defer coversInLanguage.Store(false)
	noteLanguageImage("https://img.example/ko-known.jpg")
	cover := strings.Repeat("ab", 32) + ".jpg"
	netLanguageLibrary(t, web, cover)
	options := settings.NetInstallOptions{}
	for _, name := range []string{cover, "ko-known.jpg"} {
		if !web.netCoverKnown(options, name) {
			t.Fatalf("a cover of the game refused: %q", name)
		}
	}
	for _, name := range []string{"", "other.jpg", strings.Repeat("cd", 32) + ".jpg", "../settings.json", "ko-known.jpg/.."} {
		if web.netCoverKnown(options, name) {
			t.Fatalf("an image that is not a cover of the catalog taken: %q", name)
		}
	}
	// and the console gets it, but not another image of the cache
	images := filepath.Join(web.dataFolder, "img")
	os.MkdirAll(images, 0755)
	picture := &bytes.Buffer{}
	jpeg.Encode(picture, image.NewRGBA(image.Rect(0, 0, 100, 100)), nil)
	for _, name := range []string{"ko-known.jpg", "other.jpg"} {
		os.WriteFile(filepath.Join(images, name), picture.Bytes(), 0644)
	}
	console := &client{t: t, handler: admin.handler}
	auth := basic("switch", key)
	if got := console.do("GET", netInstallCover+"ko-known.jpg", nil, "Authorization", auth); got.Code != http.StatusOK {
		t.Fatalf("the cover in Korean: %d", got.Code)
	}
	if got := console.do("GET", netInstallCover+"other.jpg", nil, "Authorization", auth); got.Code != http.StatusNotFound {
		t.Fatalf("another image of the cache: %d", got.Code)
	}
}

// A name given by hand is the one the consoles show, as on the page: in every language, also in one
// with a name of its own in the titles database, and without a language (NXDock #25).
func TestNetCatalogNameChangedByHand(t *testing.T) {
	const id, mine = "0100000000020000", "My Own Name"
	web, admin, key := netWeb(t)
	netLanguageLibrary(t, web, strings.Repeat("ab", 32)+".jpg")
	switchDB, _ := web.state.get()
	switchDB.Localized["ja"] = map[string]db.LocalizedTitle{}
	console := &client{t: t, handler: admin.handler}
	auth := basic("switch", key)
	names := func(want map[string]string) {
		t.Helper()
		shown, _ := web.state.get()
		for lang, name := range want {
			address := "/install/catalog"
			if lang != "" {
				address += "?lang=" + lang
			}
			game := netCatalogOf(t, console, address, auth).Games[0]
			if game.Name != name {
				t.Errorf("language %q: the console shows %q, not %q", lang, game.Name, name)
			}
			if page := titleName(shown, lang, id, "Known Game"); lang != "" && page != name {
				t.Errorf("language %q: the page shows %q, not %q", lang, page, name)
			}
			if want := netSafeName(name); lang == "" && !strings.HasPrefix(game.Files[0].Name, want) {
				t.Errorf("the file is called %q, not after %q", game.Files[0].Name, want)
			}
		}
	}
	names(map[string]string{"": "Known Game", "ko": "알려진 게임", "ja": "Known Game", "en": "Known Game"})
	// named on the page, the list the console asks for next has it: nothing is started again
	rename := func(name string) {
		t.Helper()
		if _, err := web.titleOverrides().set(id, TitleOverride{Name: name}); err != nil {
			t.Fatal(err)
		}
		web.applyTitleOverrides()
		web.netFilesKept(settings.ReadSettings(web.dataFolder).NetInstall)
		waitFor(t, "the list with the names of now", func() bool {
			web.netList.mutex.Lock()
			defer web.netList.mutex.Unlock()
			return web.netList.making == nil && web.netList.stamp == web.libraryStamp()
		})
	}
	rename(mine)
	names(map[string]string{"": mine, "ko": mine, "ja": mine, "en": mine})
	// and back to the one of the game once it is taken away
	rename("")
	names(map[string]string{"": "Known Game", "ko": "알려진 게임", "ja": "Known Game", "en": "Known Game"})
}

// A game the titles database knows from the Japanese store only is named in the catalog as on the
// page: by the name it gives itself in the language of the console, else in English (NXDock #25).
func TestNetCatalogNameOfTheGameItself(t *testing.T) {
	const id, japanese = "0100000000020000", "ランタンの谷"
	web, admin, key := netWeb(t)
	netLanguageLibrary(t, web, strings.Repeat("ab", 32)+".jpg")
	switchDB, localDB := web.state.get()
	switchDB.TitlesMap["0100000000020"].Attributes.Name = japanese
	switchDB.Localized = map[string]map[string]db.LocalizedTitle{"fr": {}, "de": {}, "ja": {}}
	localDB.TitlesMap["0100000000020"].File.Metadata.Ncap = &switchfs.Nacp{TitleName: map[string]switchfs.NacpTitle{
		"AmericanEnglish": {Title: "Lantern Valley"}, "French": {Title: "La vallée des lanternes"}, "Japanese": {Title: japanese}}}
	lookup, previous := web.libraryNacp, fileNacp.Load()
	fileNacp.Store(&lookup)
	t.Cleanup(func() { fileNacp.Store(previous); nacpNamesFirst.Store(false) })
	web.invalidateDerived()
	web.netFilesForget()
	console := &client{t: t, handler: admin.handler}
	auth := basic("switch", key)
	check := func(lang string, want string) {
		t.Helper()
		got := netCatalogOf(t, console, "/install/catalog?lang="+lang, auth).Games[0].Name
		if page := titleName(switchDB, lang, id, switchDB.TitlesMap["0100000000020"].Attributes.Name); got != want || page != want {
			t.Errorf("%s: the console shows %q and the page %q, not %q", lang, got, page, want)
		}
	}
	check("fr", "La vallée des lanternes")
	check("en", "Lantern Valley")
	check("de", "Lantern Valley") // it has no German name
	check("ja", japanese)
	// a name that can be read stays, unless the setting asks for the names of the game files
	switchDB.TitlesMap["0100000000020"].Attributes.Name = "Lantern Valley"
	web.netFilesForget()
	check("fr", "Lantern Valley")
	nacpNamesFirst.Store(true)
	check("fr", "La vallée des lanternes")
	// and one changed by hand stays as it is, whatever its files say
	switchDB.Edited = map[string]db.EditedTitle{id: {Name: "My Lanterns"}}
	switchDB.TitlesMap["0100000000020"].Attributes.Name = "My Lanterns"
	web.netFilesForget()
	check("fr", "My Lanterns")
}

// The covers in the languages are made once for the list, not for each cover asked; a cover
// downloaded after a miss counts once they are made again.
func TestNetCoverKnownKeepsTheCoversInTheLanguages(t *testing.T) {
	web, _, _ := netWeb(t)
	coversInLanguage.Store(true)
	defer coversInLanguage.Store(false)
	cover := strings.Repeat("ab", 32) + ".jpg"
	netLanguageLibrary(t, web, cover)
	switchDB, localDB := web.state.get()
	late := *switchDB
	late.Localized = map[string]map[string]db.LocalizedTitle{"ja": {"0100000000020000": {Name: "x", IconUrl: "https://img.example/ja-late.jpg"}}}
	web.state.set(&late, localDB)
	web.netFilesForget()
	options := settings.NetInstallOptions{}
	defer func(age time.Duration) { netLanguageCoversAge = age }(netLanguageCoversAge)

	netLanguageCoversAge = time.Hour
	if web.netCoverKnown(options, "ja-late.jpg") {
		t.Fatal("a cover not downloaded yet")
	}
	noteLanguageImage("https://img.example/ja-late.jpg")
	if web.netCoverKnown(options, "ja-late.jpg") {
		t.Fatal("the covers made again before their time")
	}
	netLanguageCoversAge = 0
	if !web.netCoverKnown(options, "ja-late.jpg") {
		t.Fatal("a cover downloaded after a miss")
	}
	netLanguageCoversAge = time.Hour
	if !web.netCoverKnown(options, "ja-late.jpg") || web.netCoverKnown(options, "other.jpg") {
		t.Fatal("the covers kept")
	}
	// made again for a list forgotten
	web.netFilesForget()
	web.netList.mutex.Lock()
	kept := web.netList.langCovers
	web.netList.mutex.Unlock()
	if kept != nil {
		t.Fatal("the covers of a list forgotten kept")
	}
}
