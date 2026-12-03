package web

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/modzip"
)

// zipOf is a ZIP file with these files.
func zipOf(t *testing.T, names ...string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, name := range names {
		file, _ := archive.Create(name)
		file.Write([]byte("data of " + name))
	}
	archive.Close()
	return buffer.Bytes()
}

// An upload is checked with the rules of NXDock (#220): a ZIP without a file for the game is
// refused, telling why; one with files left out is kept, with a warning.
func TestNetModUploadChecked(t *testing.T) {
	web, admin, _, _, _, _, _ := pushWeb(t)
	game := "0100000000010000"
	got := uploadMod(admin, game, "Notes.zip", zipOf(t, "readme.txt"))
	if got.Code != http.StatusBadRequest || !strings.Contains(got.Body.String(), "romfs, exefs or cheats") {
		t.Fatalf("no mod: %d %s", got.Code, got.Body.String())
	}
	got = uploadMod(admin, game, "Other.zip", zipOf(t, "atmosphere/contents/0100000000099000/romfs/a.bin"))
	if got.Code != http.StatusBadRequest || !strings.Contains(got.Body.String(), "another game (0100000000099000)") {
		t.Fatalf("another game: %d %s", got.Code, got.Body.String())
	}
	got = uploadMod(admin, game, "Mixed.zip", zipOf(t, "romfs/a.bin", "contents/0100000000099000/romfs/b.bin"))
	answer := struct {
		Name     string   `json:"name"`
		Warnings []string `json:"warnings"`
	}{}
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &answer) != nil || answer.Name != "Mixed.zip" ||
		len(answer.Warnings) != 1 || answer.Warnings[0] != netModWarnings[modzip.WarnOtherGame] {
		t.Fatalf("kept with a warning: %d %s", got.Code, got.Body.String())
	}
	for _, name := range []string{"Notes.zip", "Other.zip"} {
		if _, err := os.Stat(filepath.Join(web.dataFolder, netModsFolder, game, name)); err == nil {
			t.Errorf("%s was kept", name)
		}
	}
}

// The mods the scan found in the library are listed with those of the data folder, given from
// where they are, and never deleted; the one of the data folder wins a name both have.
func TestNetModsOfTheLibrary(t *testing.T) {
	web, admin, bob, console, auth, _, _ := pushWeb(t)
	game := "0100000000010000"
	library := t.TempDir()
	hd := filepath.Join(library, "Game", "Mods", "HD.zip")
	same := filepath.Join(library, "Game", "Mods", "Same.zip")
	for _, path := range []string{hd, same} {
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, zipOf(t, "romfs/a.bin"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	switchDB, localDB := web.state.get()
	withMods := db.LocalSwitchFilesDB{}
	if localDB != nil {
		withMods = *localDB
	}
	withMods.Mods = []db.LibraryMod{
		{TitleId: game, Path: hd, Size: 10, Files: 1, Warnings: []string{modzip.WarnOtherGame}},
		{TitleId: game, Path: same, Size: 10, Files: 1},
		{TitleId: "0100000000099000", Path: same, Size: 10, Files: 1},
	}
	web.state.set(switchDB, &withMods)
	data := modZip(t)
	if code := uploadMod(admin, game, "same.zip", data).Code; code != http.StatusOK {
		t.Fatalf("uploaded: %d", code)
	}

	var mods []netMod
	listed := console.do("GET", "/install/mods/"+game, nil, "Authorization", auth)
	if listed.Code != http.StatusOK || json.Unmarshal(listed.Body.Bytes(), &mods) != nil || len(mods) != 2 {
		t.Fatalf("the list: %d %s", listed.Code, listed.Body.String())
	}
	if mods[0].Name != "HD.zip" || !mods[0].Library || mods[0].Folder != "" || mods[0].Warnings != nil ||
		mods[0].Url != "/install/mods/"+game+"/HD.zip" {
		t.Fatalf("the mod of the library for the console: %+v", mods[0])
	}
	if mods[1].Name != "same.zip" || mods[1].Library {
		t.Fatalf("the mod of the data folder wins its name: %+v", mods[1])
	}
	file := console.do("GET", mods[0].Url, nil, "Authorization", auth)
	if want, _ := os.ReadFile(hd); file.Code != http.StatusOK || !bytes.Equal(file.Body.Bytes(), want) {
		t.Fatalf("the file of the library: %d", file.Code)
	}
	if file := console.do("GET", "/install/mods/"+game+"/same.zip", nil, "Authorization", auth); !bytes.Equal(file.Body.Bytes(), data) {
		t.Fatalf("the name of both gives the one of the data folder: %d", file.Code)
	}
	// only the files the scan found, for their game
	for _, path := range []string{"/install/mods/" + game + "/Other.zip", "/install/mods/0100000000020000/HD.zip",
		"/install/mods/" + game + "/" + url.PathEscape("../Mods/HD.zip")} {
		if code := console.do("GET", path, nil, "Authorization", auth).Code; code != http.StatusNotFound && code != http.StatusMovedPermanently {
			t.Errorf("%s: %d", path, code)
		}
	}

	page := struct {
		Mods []netMod `json:"mods"`
	}{}
	json.Unmarshal(bob.do("GET", "/api/mods/"+game, nil).Body.Bytes(), &page)
	if len(page.Mods) != 2 || page.Mods[0].Folder != filepath.Dir(hd) || len(page.Mods[0].Warnings) != 1 {
		t.Fatalf("the page: %+v", page.Mods)
	}
	// never deleted from here
	if code := admin.do("DELETE", "/api/mods/"+game+"/HD.zip", nil).Code; code != http.StatusNotFound {
		t.Fatalf("a mod of the library deleted: %d", code)
	}
	if _, err := os.Stat(hd); err != nil {
		t.Fatalf("the file of the library is gone: %v", err)
	}
	// gone from the library since the scan: not given
	os.Remove(hd)
	if code := console.do("GET", "/install/mods/"+game+"/HD.zip", nil, "Authorization", auth).Code; code != http.StatusNotFound {
		t.Fatalf("a mod gone: %d", code)
	}
}
