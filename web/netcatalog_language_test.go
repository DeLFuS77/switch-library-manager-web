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
	korean := netCatalogOf(t, console, "/install/catalog?ncz=native&lang=ko", auth).Games[0]
	if korean.Name != "알려진 게임" || korean.Cover != netInstallCover+"ko-known.jpg" {
		t.Fatalf("in Korean: %+v", korean)
	}
	web.languages.mutex.Lock()
	noted := web.languages.seen["ko"]
	web.languages.mutex.Unlock()
	if !noted {
		t.Fatal("the language of the console is not noted, so its titles are not loaded")
	}
	for _, unknown := range []string{"xx", "../ko", "KO", ""} {
		got := netCatalogOf(t, console, "/install/catalog?ncz=native&lang="+unknown, auth).Games[0]
		if got.Name != plain.Name || got.Cover != plain.Cover {
			t.Fatalf("an unknown language %q: %+v", unknown, got)
		}
	}
	web.languages.mutex.Lock()
	defer web.languages.mutex.Unlock()
	for lang := range web.languages.seen {
		if lang != "ko" {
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
