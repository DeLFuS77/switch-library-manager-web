package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// The console gets the cheats of a version, or of the build it reads from the game, with their
// names and their text as Atmosphère reads it; an update asks under the ID of its game.
func TestNetCheatsForTheConsole(t *testing.T) {
	cheatsServer(t)
	web, _, _, console, auth, _, _ := pushWeb(t)
	web.downloadCheats()
	get := func(path string) (int, netCheats, string) {
		got := console.do("GET", path, nil, "Authorization", auth)
		answer := netCheats{}
		json.Unmarshal(got.Body.Bytes(), &answer)
		return got.Code, answer, got.Body.String()
	}
	for _, path := range []string{"/install/cheats/0100000000010000?version=65536", "/install/cheats/0100000000010800?version=65536",
		"/install/cheats/0100000000010000?build=2222222222222222", "/install/cheats/0100000000010000?build=2222222222222222&version=0"} {
		code, answer, body := get(path)
		if code != http.StatusOK || answer.TitleId != "0100000000010000" || answer.BuildId != "2222222222222222" || answer.Version == nil ||
			*answer.Version != 65536 || answer.Text != testCheats || strings.Join(answer.Names, "|") != "Master Code|Infinite HP|Max Gold" {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	// the library has 131072, which has none; nor has the first version, nor a build not known
	for _, path := range []string{"/install/cheats/0100000000010000", "/install/cheats/0100000000010000?version=0",
		"/install/cheats/0100000000010000?build=9999999999999999", "/install/cheats/0100000000090000?version=0"} {
		if code, _, body := get(path); code != http.StatusNotFound || !strings.Contains(body, `"error":"no cheats"`) {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	// without cheats, the build ID still comes, for the check before an update
	if code, _, body := get("/install/cheats/0100000000010000?build=9999999999999999"); code != http.StatusNotFound ||
		!strings.Contains(body, `"build_id":"9999999999999999"`) {
		t.Errorf("the build ID without cheats: %d %s", code, body)
	}
	if code, _, body := get("/install/cheats/0100000000010000?version=65536&build="); code != http.StatusOK || !strings.Contains(body, "2222222222222222") {
		t.Errorf("a version with cheats: %d %s", code, body)
	}
	for _, path := range []string{"/install/cheats/0100000000010000?build=22", "/install/cheats/0100000000010000?version=new"} {
		if code, _, _ := get(path); code != http.StatusBadRequest {
			t.Errorf("%s: %d", path, code)
		}
	}
}

// The console asks for all its games at once: how many cheats each has for the version installed,
// or which versions have them. The games without any are left out.
func TestNetCheatsOfAllTheGames(t *testing.T) {
	cheatsServer(t)
	web, _, _, console, auth, _, _ := pushWeb(t)
	ask := func(body string) (int, string) {
		got := sendJSON(console, "POST", "/install/cheats", body, "Authorization", auth)
		return got.Code, strings.TrimSpace(got.Body.String())
	}
	games := `{"games":[{"titleId":"0100000000010000","version":65536},{"titleId":"0100000000010000","version":0},
		{"titleId":"0100000000020000","version":131072},{"titleId":"0100000000030000","version":0},{"titleId":"other","version":-1},{"titleId":"800","version":0},{"version":0}]}`
	if code, body := ask(games); code != http.StatusOK || body != `{"games":[]}` {
		t.Errorf("before the cheats are downloaded: %d %s", code, body)
	}
	web.downloadCheats()
	want := `{"games":[{"titleId":"0100000000010000","cheats":2},{"titleId":"0100000000020000","cheats":0,"others":[0]}]}`
	if code, body := ask(games); code != http.StatusOK || body != want {
		t.Errorf("the games of the console: %d %s", code, body)
	}
	// a version the database does not know has none, and says which has
	if code, body := ask(`{"games":[{"titleId":"0100000000010000","version":196608}]}`); code != http.StatusOK || !strings.Contains(body, `"cheats":0,"others":[65536]`) {
		t.Errorf("a version not known: %d %s", code, body)
	}
	if code, _ := ask(`games`); code != http.StatusBadRequest {
		t.Errorf("not JSON: %d", code)
	}
	if code, _ := ask(`{"games":[` + strings.TrimSuffix(strings.Repeat(`{},`, netCheatsListMax+1), ",") + `]}`); code != http.StatusRequestEntityTooLarge {
		t.Errorf("too many games: %d", code)
	}
	if got := sendJSON(console, "POST", "/install/cheats", games); got.Code == http.StatusOK {
		t.Errorf("without a key: %d", got.Code)
	}
}

// The count is the one of the switches of the console: not the master code, nor the line that
// names the game.
func TestCheatSwitches(t *testing.T) {
	for text, want := range map[string]int{
		testCheats: 2,
		"[Game 1.0.2 TID: 0100000000010000 BID: 2222222222222222]\n{Master}\n04000000 0 1\n [One]\r\n[Two] by someone\n[]\n[open\n": 2,
		"": 0,
	} {
		if got := cheatSwitches(text); got != want {
			t.Errorf("%q: %d, want %d", text, got, want)
		}
	}
}
