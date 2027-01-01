package web

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/activity"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
)

// secondConsole pairs another console for bob, and gives its client header and the id of its key.
func secondConsole(t *testing.T, web *Web, bob *client, name string) (string, string) {
	t.Helper()
	created := createKey(t, bob, name, ROLE_CONSOLE)
	return basic("switch", created.Key), created.KeyRow.ID
}

// prefsOf reads the choices a console is given for a game.
func prefsOf(t *testing.T, console *client, auth string, titleId string) map[string]any {
	t.Helper()
	got := console.do("GET", "/install/prefs/"+titleId, nil, "Authorization", auth)
	answer := map[string]any{}
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &answer) != nil {
		t.Fatalf("the choices: %d %s", got.Code, got.Body.String())
	}
	return answer
}

// A console keeps the language, the region and the cheats of a game; it is given its own choices,
// and for a key it never set the newest of another console of the same user. A key never set is
// left out, and the page of the game shows what each console chose.
func TestNetPrefsKeptByConsoleAndGame(t *testing.T) {
	web, _, bob, console, auth, keyId, _ := pushWeb(t)
	otherAuth, otherId := secondConsole(t, web, bob, "Living room")
	game := "0100000000010000"
	set := func(auth string, key string, value string) int {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"titleId": game, "key": key, "value": value})
		return sendJSON(console, "POST", "/install/prefs", string(body), "Authorization", auth).Code
	}
	if got := prefsOf(t, console, auth, game); len(got) != 0 {
		t.Fatalf("nothing chosen: %v", got)
	}
	for key, value := range map[string]string{"language": "en/US", "region": "mars", "cheats": "A\x01", "speed": "fast"} {
		if code := set(auth, key, value); code != http.StatusBadRequest {
			t.Errorf("%s=%q: %d", key, value, code)
		}
	}
	if code := sendJSON(console, "POST", "/install/prefs", `{"titleId":"nonsense","key":"region","value":"usa"}`, "Authorization", auth).Code; code != http.StatusBadRequest {
		t.Fatalf("not a title ID: %d", code)
	}
	if code := set(otherAuth, "language", "ja"); code != http.StatusOK {
		t.Fatalf("the other console: %d", code)
	}
	set(otherAuth, "cheats", "Infinite coins\nMoon jump\n")
	if code := set(auth, "language", "en-US"); code != http.StatusOK {
		t.Fatalf("this console: %d", code)
	}
	set(auth, "region", "")

	mine := prefsOf(t, console, auth, game)
	cheats, _ := mine["cheats"].([]any)
	if mine["language"] != "en-US" || mine["region"] != "" || len(cheats) != 2 || cheats[0] != "Infinite coins" || len(mine) != 3 {
		t.Fatalf("its own, then the other's: %v", mine)
	}
	theirs := prefsOf(t, console, otherAuth, game)
	if theirs["language"] != "ja" || theirs["region"] != "" {
		t.Fatalf("the newest of this console for a key it never set: %v", theirs)
	}
	// none chosen is a choice: an empty list
	set(auth, "cheats", "")
	if got, ok := prefsOf(t, console, auth, game)["cheats"].([]any); !ok || len(got) != 0 {
		t.Fatalf("no cheats: %v", got)
	}
	// only a console key
	if code := sendJSON(bob, "POST", "/install/prefs", `{"titleId":"`+game+`","key":"region","value":"usa"}`).Code; code != http.StatusForbidden {
		t.Fatalf("a user: %d", code)
	}

	var page struct {
		Consoles []netConsoleRow `json:"consoles"`
	}
	json.Unmarshal(bob.do("GET", "/api/install/game/"+game, nil).Body.Bytes(), &page)
	byId := map[string]*netGamePrefs{}
	for _, row := range page.Consoles {
		byId[row.Id] = row.Prefs
	}
	if prefs := byId[keyId]; prefs == nil || prefs.Language == nil || *prefs.Language != "en-US" || !prefs.CheatsSet || len(prefs.Cheats) != 0 {
		t.Fatalf("this console on the page of the game: %+v", prefs)
	}
	if prefs := byId[otherId]; prefs == nil || *prefs.Language != "ja" || len(prefs.Cheats) != 2 {
		t.Fatalf("the other console on the page of the game: %+v", prefs)
	}
}

// The catalog tells how each file keeps its NCA files, when the library knows it.
func TestNetCatalogTellsTheStorage(t *testing.T) {
	web, _, _, console, auth, _, _ := pushWeb(t)
	_, localDB := web.state.get()
	localDB.TitlesMap["0100000000010"].File.Metadata.Storage = "solid"
	web.netFilesForget()
	var catalog netCatalog
	json.Unmarshal(console.do("GET", "/install/catalog", nil, "Authorization", auth).Body.Bytes(), &catalog)
	if len(catalog.Games) != 1 {
		t.Fatalf("the catalog: %+v", catalog)
	}
	for _, file := range catalog.Games[0].Files {
		if want := map[string]string{"game": "solid"}[file.Kind]; file.Storage != want {
			t.Errorf("%s: %q, want %q", file.Kind, file.Storage, want)
		}
	}
}

// A dump uploaded with compress=1 is compressed after the scan, with the settings of the automatic
// compression, and it is noted; an NSZ is not compressed again, and without keys nothing starts.
func TestNetDumpCompressedWhenAsked(t *testing.T) {
	web, _, console, auth, library, scans := dumpsWeb(t)
	tasks := []QueuedTask{}
	originalStart, originalKeys := netDumpCompressStart, netDumpKeysReady
	netDumpCompressStart = func(_ *Web, task QueuedTask) { tasks = append(tasks, task) }
	keys := true
	netDumpKeysReady = func() bool { return keys }
	t.Cleanup(func() { netDumpCompressStart, netDumpKeysReady = originalStart, originalKeys })

	name := "Made-up Racer [0100000000040000][v0].nsp"
	got := sendBody(console, "PUT", dumpPath(name, "offset=0&done=1&compress=1"), []byte("dumped"), "Authorization", auth)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"compress":true`) || scans.Load() != 1 {
		t.Fatalf("uploaded: %d %s", got.Code, got.Body.String())
	}
	final := filepath.Join(library, netDumpsFolderName, name)
	if len(tasks) != 1 || tasks[0].Kind != tasklog.TASK_COMPRESS || len(tasks[0].Paths) != 1 || tasks[0].Paths[0] != final || tasks[0].Level == "" || !tasks[0].Delete {
		t.Fatalf("the compression: %+v", tasks)
	}
	if !noted(web, activity.ACTION_COMPRESS, "bob", `"Switch": `+name) {
		t.Fatalf("noted: %+v", web.activities().List())
	}
	compressed := sendBody(console, "PUT", dumpPath("Made-up Racer [0100000000040000][v0].nsz", "offset=0&done=1&compress=1"), []byte("dumped"), "Authorization", auth)
	if !strings.Contains(compressed.Body.String(), `"compress":false`) || len(tasks) != 1 {
		t.Fatalf("an NSZ: %s", compressed.Body.String())
	}
	keys = false
	other := sendBody(console, "PUT", dumpPath("Made-up Kart [0100000000050000][v0].xci", "offset=0&done=1&compress=1"), []byte("dumped"), "Authorization", auth)
	if !strings.Contains(other.Body.String(), `"compress":false`) || len(tasks) != 1 {
		t.Fatalf("without keys: %s", other.Body.String())
	}
	plain := sendBody(console, "PUT", dumpPath("Made-up Kart [0100000000060000][v0].nsp", "offset=0&done=1"), []byte("dumped"), "Authorization", auth)
	if strings.Contains(plain.Body.String(), `"compress"`) {
		t.Fatalf("not asked: %s", plain.Body.String())
	}
}

// modZip is a ZIP file with one file, as a mod is.
func modZip(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	file, _ := archive.Create("atmosphere/contents/0100000000010000/romfs/readme.txt")
	file.Write([]byte("a made-up mod"))
	archive.Close()
	return buffer.Bytes()
}

// uploadMod sends a file as a mod of a game.
func uploadMod(c *client, titleId string, name string, data []byte) *httptest.ResponseRecorder {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, _ := form.CreateFormFile("file", name)
	part.Write(data)
	form.Close()
	return sendBody(c, "POST", "/api/mods/"+titleId, body.Bytes(), "Content-Type", form.FormDataContentType())
}

// An administrator uploads a mod of a game, as a ZIP; the console lists it and downloads it, and
// it is deleted. A player may not upload, a file that is not a ZIP is refused, and a name never
// leads out of the folder of the game.
func TestNetModsUploadedListedAndDeleted(t *testing.T) {
	web, admin, bob, console, auth, _, _ := pushWeb(t)
	game := "0100000000010000"
	data := modZip(t)
	if code := uploadMod(bob, game, "Textures.zip", data).Code; code != http.StatusForbidden {
		t.Fatalf("a player: %d", code)
	}
	if code := uploadMod(admin, game, "Textures.txt", data).Code; code != http.StatusBadRequest {
		t.Fatalf("not a ZIP name: %d", code)
	}
	if code := uploadMod(admin, game, "Broken.zip", []byte("not a zip")).Code; code != http.StatusBadRequest {
		t.Fatalf("not a ZIP: %d", code)
	}
	got := uploadMod(admin, game, "../HD textures.zip", data)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"name":"HD textures.zip"`) {
		t.Fatalf("uploaded: %d %s", got.Code, got.Body.String())
	}
	if _, err := os.Stat(filepath.Join(web.dataFolder, netModsFolder, game, "HD textures.zip")); err != nil {
		t.Fatalf("kept in the data folder: %v", err)
	}
	if !noted(web, activity.ACTION_MOD_UPLOAD, "alice", game+": HD textures.zip") {
		t.Fatalf("noted: %+v", web.activities().List())
	}

	var mods []netMod
	listed := console.do("GET", "/install/mods/"+game, nil, "Authorization", auth)
	if listed.Code != http.StatusOK || json.Unmarshal(listed.Body.Bytes(), &mods) != nil || len(mods) != 1 {
		t.Fatalf("the list: %d %s", listed.Code, listed.Body.String())
	}
	if mods[0].Name != "HD textures.zip" || mods[0].Size != int64(len(data)) || mods[0].Url != "/install/mods/"+game+"/HD%20textures.zip" {
		t.Fatalf("the mod: %+v", mods[0])
	}
	if file := console.do("GET", mods[0].Url, nil, "Authorization", auth); file.Code != http.StatusOK || !bytes.Equal(file.Body.Bytes(), data) {
		t.Fatalf("the file: %d", file.Code)
	}
	for _, path := range []string{"/install/mods/" + game + "/..%2F..%2Fusers.json", "/install/mods/" + game + "/missing.zip", "/install/mods/" + game + "/.hidden.zip"} {
		// not found, or sent to the cleaned path by the router: never a file
		if code := console.do("GET", path, nil, "Authorization", auth).Code; code != http.StatusNotFound && code != http.StatusMovedPermanently {
			t.Errorf("%s: %d", path, code)
		}
	}
	page := map[string]any{}
	json.Unmarshal(bob.do("GET", "/api/mods/"+game, nil).Body.Bytes(), &page)
	if page["canUpload"] != false || len(page["mods"].([]any)) != 1 {
		t.Fatalf("the page of a player: %v", page)
	}
	if code := bob.do("DELETE", "/api/mods/"+game+"/"+url.PathEscape("HD textures.zip"), nil).Code; code != http.StatusForbidden {
		t.Fatalf("a player deletes: %d", code)
	}
	if code := admin.do("DELETE", "/api/mods/"+game+"/"+url.PathEscape("HD textures.zip"), nil).Code; code != http.StatusOK {
		t.Fatalf("deleted: %d", code)
	}
	if len(web.netMods(game, netInstallMods, false, "")) != 0 || !noted(web, activity.ACTION_MOD_DELETE, "alice", game+": HD textures.zip") {
		t.Fatal("gone, and noted")
	}
}

// A check of all the games of a console that is cut halfway does not stay running for ever (NXDock
// #25): once the console is not heard, or is heard again after a silence, the card says it stopped,
// what it found can be repaired and it can be asked again. Any NXDock: it tells nothing of its end.
func TestNetConsoleVerifyCut(t *testing.T) {
	web, _, bob, console, auth, keyId := consolesWeb(t)
	path := "/api/install/consoles/" + keyId
	wait := func() pushWaitAnswer {
		t.Helper()
		var answer pushWaitAnswer
		json.Unmarshal(console.do("GET", "/install/push/wait?timeout=1", nil, "Authorization", auth).Body.Bytes(), &answer)
		return answer
	}
	card := func(has []string, hasNot ...string) {
		t.Helper()
		body := bob.do("GET", "/consoles.html", nil).Body.String()
		for _, want := range has {
			if !strings.Contains(body, want) {
				t.Errorf("the card has no %s", want)
			}
		}
		for _, other := range hasNot {
			if strings.Contains(body, other) {
				t.Errorf("the card has %s", other)
			}
		}
	}
	// nothing heard of the console for two minutes: all it told and was asked is that old
	quiet := func() {
		t.Helper()
		before := time.Now().Add(-2 * netConsoleSilence)
		web.netHeard.mutex.Lock()
		web.netHeard.since, web.netHeard.last[keyId] = before, before
		web.netHeard.mutex.Unlock()
		web.netPushes.mutex.Lock()
		for _, push := range web.netPushes.delivered {
			push.made = before
		}
		web.netPushes.mutex.Unlock()
		if state, ok := web.readNetVerify(keyId); ok {
			state.Updated = before
			if err := web.saveNetVerify(state); err != nil {
				t.Fatal(err)
			}
		}
	}
	const check, stop = `data-console-verify="`, `data-console-verify-stop="`
	disabled := `data-console-verify="` + keyId + `" disabled`
	cut := "NXDock was closed or lost the connection"

	// the question given to NXDock, which is closed without an answer: asked again once it is open
	sendJSON(bob, "POST", path+"/verify", "")
	card([]string{"Asked: the console asks", stop, disabled})
	if got := wait(); len(got.Items) != 1 || got.Items[0].Action != "verify-all" {
		t.Fatalf("the console gets the question: %+v", got.Items)
	}
	card([]string{"Asked: the console asks", stop, disabled})
	quiet()
	card([]string{check}, "Asked: the console asks", stop, disabled)
	sendJSON(bob, "POST", path+"/verify", "")
	answer := wait()
	if len(answer.Items) != 1 {
		t.Fatalf("asked again: %+v", answer.Items)
	}
	sendJSON(console, "POST", "/install/push/answer", `{"id":"`+answer.Items[0].Id+`","accepted":true}`, "Authorization", auth)

	// it checks, and NXDock is closed
	bad := `"bad":[{"titleId":"0100000000020000","name":"Made-up Quest","parts":["v1.0.1"]}]`
	running := `{"done":1,"total":3,"running":true,` + bad + `}`
	sendJSON(console, "POST", "/install/verify/result", running, "Authorization", auth)
	card([]string{"Checking all games", stop, disabled}, cut)
	quiet()
	card([]string{"1 of 3 games", "1 damaged", cut, "data-console-repair"}, "Checking all games", stop, disabled, "data-consoles-counting")

	// opened again, it is heard but tells nothing of that check: still stopped, and repaired
	wait()
	card([]string{cut}, "Checking all games", disabled)
	if code := sendJSON(bob, "POST", path+"/repair", "").Code; code != http.StatusOK {
		t.Fatalf("what it found is repaired: %d", code)
	}
	// it only slept: what it tells next counts
	sendJSON(console, "POST", "/install/verify/result", `{"done":2,"total":3,"running":true,`+bad+`}`, "Authorization", auth)
	card([]string{"Checking all games", "2 of 3 games"}, cut)
	// and while it waits for what is sent to it, a long game is no silence
	wait()
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&client{t: t, handler: console.handler}).do("GET", "/install/push/wait?timeout=5", nil, "Authorization", auth)
	}()
	waitFor(t, "the console waits for what is sent to it", func() bool {
		web.netHeard.mutex.Lock()
		defer web.netHeard.mutex.Unlock()
		return web.netHeard.open[keyId] > 0
	})
	quiet()
	card([]string{"Checking all games"}, cut)
	<-done

	// the last word of it never came: heard for an hour with nothing new, it is over too
	state, _ := web.readNetVerify(keyId)
	state.Updated = time.Now().Add(-netVerifyNoNews - time.Minute)
	web.saveNetVerify(state)
	web.netHeard.note(keyId, time.Now())
	card([]string{cut}, "Checking all games", disabled)
}

// The user stops the check of a console: the card says so at once, the console is told, and it can
// be asked again. A question it did not get yet is only taken back.
func TestNetConsoleVerifyStop(t *testing.T) {
	web, _, bob, console, auth, keyId := consolesWeb(t)
	path := "/api/install/consoles/" + keyId
	stop := func() {
		t.Helper()
		if code := sendJSON(bob, "POST", path+"/verify/stop", "").Code; code != http.StatusOK {
			t.Fatalf("stopped: %d", code)
		}
	}
	wait := func() []netPushItem {
		t.Helper()
		var answer pushWaitAnswer
		json.Unmarshal(console.do("GET", "/install/push/wait?timeout=1", nil, "Authorization", auth).Body.Bytes(), &answer)
		return answer.Items
	}
	if code := sendJSON(console, "POST", path+"/verify/stop", "", "Authorization", auth).Code; code == http.StatusOK {
		t.Fatal("only the user stops it from here")
	}
	sendJSON(bob, "POST", path+"/verify", "")
	stop()
	if got := wait(); len(got) != 0 || web.netVerifyRunning(keyId) {
		t.Fatalf("taken back before the console got it: %+v", got)
	}

	// on the screen of the console already
	sendJSON(bob, "POST", path+"/verify", "")
	wait()
	stop()
	if got := wait(); len(got) != 1 || got[0].Action != "verify-stop" {
		t.Fatalf("the console is told: %+v", got)
	}

	sendJSON(console, "POST", "/install/verify/result", `{"done":1,"total":3,"running":true,"bad":[]}`, "Authorization", auth)
	stop()
	if web.netPushes.waiting(keyId) != 0 {
		t.Fatal("to stop is not something the user waits for")
	}
	body := bob.do("GET", "/consoles.html", nil).Body.String()
	if !strings.Contains(body, "Stopped before the end.") || !strings.Contains(body, "1 of 3 games") || strings.Contains(body, "data-console-verify-stop") || strings.Contains(body, "Checking all games") {
		t.Fatal("the card says it was stopped")
	}
	got := wait()
	if len(got) != 1 || got[0].Action != "verify-stop" {
		t.Fatalf("the console is told once: %+v", got)
	}
	if code := sendJSON(console, "POST", "/install/push/answer", `{"id":"`+got[0].Id+`","accepted":true}`, "Authorization", auth).Code; code != http.StatusOK {
		t.Fatalf("its answer: %d", code)
	}
	sendJSON(console, "POST", "/install/verify/result", `{"done":1,"total":3,"running":false,"stopped":"asked","bad":[]}`, "Authorization", auth)
	if state, _ := web.readNetVerify(keyId); state.Running || state.Stopped != netVerifyAsked {
		t.Fatalf("kept as stopped: %+v", state)
	}
	sendJSON(bob, "POST", path+"/verify", "")
	if got := wait(); len(got) != 1 || got[0].Action != "verify-all" {
		t.Fatalf("asked again: %+v", got)
	}
	// a check that ends by itself is not stopped
	sendJSON(console, "POST", "/install/verify/result", `{"done":3,"total":3,"running":false,"bad":[]}`, "Authorization", auth)
	if body := bob.do("GET", "/consoles.html", nil).Body.String(); strings.Contains(body, "Stopped before the end.") || !strings.Contains(body, "3 of 3 games") {
		t.Fatal("a whole check says nothing of stopping")
	}
}

// The user asks a console to check all its games: the console gets it once and answers; how far it
// is shows on its card, then the damaged games, which it is asked to repair one by one.
func TestNetConsoleVerifyAllAndRepair(t *testing.T) {
	web, _, bob, console, auth, keyId := consolesWeb(t)
	path := "/api/install/consoles/" + keyId
	if code := sendJSON(bob, "POST", path+"/repair", "").Code; code != http.StatusConflict {
		t.Fatalf("nothing checked yet: %d", code)
	}
	if code := sendJSON(bob, "POST", path+"/verify", "").Code; code != http.StatusOK {
		t.Fatalf("asked: %d", code)
	}
	sendJSON(bob, "POST", path+"/verify", "")
	if web.netPushes.waiting(keyId) != 1 || !noted(web, activity.ACTION_NET_VERIFY, "bob", `"Switch"`) {
		t.Fatalf("asked once, and noted: %d", web.netPushes.waiting(keyId))
	}
	if body := bob.do("GET", "/consoles.html", nil).Body.String(); !strings.Contains(body, "Asked: the console asks before checking its games.") || !strings.Contains(body, "data-consoles-counting") {
		t.Fatal("the card tells it is asked, and the page asks again")
	}
	var answer pushWaitAnswer
	json.Unmarshal(console.do("GET", "/install/push/wait?timeout=1", nil, "Authorization", auth).Body.Bytes(), &answer)
	if len(answer.Items) != 1 || answer.Items[0].Action != "verify-all" || answer.Items[0].From != "bob" || answer.Items[0].Url != "" {
		t.Fatalf("the console gets it: %+v", answer.Items)
	}
	sendJSON(console, "POST", "/install/push/answer", `{"id":"`+answer.Items[0].Id+`","accepted":true}`, "Authorization", auth)
	if state, ok := web.readNetVerify(keyId); !ok || !state.Running {
		t.Fatalf("accepted: running at once: %+v", state)
	}

	if code := sendJSON(bob, "POST", "/install/verify/result", `{"done":1,"total":2}`).Code; code != http.StatusForbidden {
		t.Fatalf("a user tells it: %d", code)
	}
	result := `{"done":1,"total":2,"running":true,"bad":[{"titleId":"0100000000020000","name":"Made-up Quest","parts":["v1.0.1"]},{"titleId":"bad"}]}`
	if code := sendJSON(console, "POST", "/install/verify/result", result, "Authorization", auth).Code; code != http.StatusOK {
		t.Fatalf("how far: %d", code)
	}
	body := bob.do("GET", "/consoles.html", nil).Body.String()
	for _, want := range []string{"Checking all games", "1 of 2 games", "1 damaged", "progress-bar-animated is-work", "width: 50%", "Made-up Quest", "v1.0.1"} {
		if !strings.Contains(body, want) {
			t.Errorf("running, the card has no %s", want)
		}
	}
	if strings.Contains(body, "data-console-repair") || sendJSON(bob, "POST", path+"/repair", "").Code != http.StatusConflict {
		t.Fatal("no repair while it checks")
	}
	sendJSON(console, "POST", "/install/verify/result", `{"done":2,"total":2,"running":false,"bad":[{"titleId":"0100000000020000","name":"Made-up Quest","parts":["v1.0.1"]},{"titleId":"0100000000010000","name":"","parts":[]}]}`, "Authorization", auth)
	body = bob.do("GET", "/consoles.html", nil).Body.String()
	for _, want := range []string{"2 of 2 games", "2 damaged", `data-console-repair="` + keyId + `"`, "Repair the damaged ones", "Game"} {
		if !strings.Contains(body, want) {
			t.Errorf("ended, the card has no %s", want)
		}
	}
	repaired := sendJSON(bob, "POST", path+"/repair", "")
	if repaired.Code != http.StatusOK || !strings.Contains(repaired.Body.String(), `"asked":2`) {
		t.Fatalf("repair: %d %s", repaired.Code, repaired.Body.String())
	}
	if again := sendJSON(bob, "POST", path+"/repair", ""); !strings.Contains(again.Body.String(), `"asked":0`) {
		t.Fatalf("asked twice: %s", again.Body.String())
	}
	answer = pushWaitAnswer{}
	json.Unmarshal(console.do("GET", "/install/push/wait?timeout=1", nil, "Authorization", auth).Body.Bytes(), &answer)
	if len(answer.Items) != 2 || answer.Items[0].Action != "repair" || answer.Items[0].TitleId != "0100000000020000" || answer.Items[0].Game != "Made-up Quest" ||
		answer.Items[1].TitleId != "0100000000010000" || answer.Items[1].Game != "Game" {
		t.Fatalf("one repair per game: %+v", answer.Items)
	}
	if !noted(web, activity.ACTION_NET_REPAIR, "bob", `"Switch": Made-up Quest, Game`) {
		t.Fatalf("noted: %+v", web.activities().List())
	}
	if code := sendJSON(console, "POST", "/install/push/answer", `{"id":"`+answer.Items[0].Id+`","accepted":true,"result":"repaired"}`, "Authorization", auth).Code; code != http.StatusOK {
		t.Fatalf("answered: %d", code)
	}
}

// A console is given the other consoles of its user with what is installed on them, and the user
// asks one of them to get ready as another: it gets the id and the name of that one.
func TestNetConsolePrepareFromAnother(t *testing.T) {
	web, _, bob, console, auth, keyId := consolesWeb(t)
	otherAuth, otherId := secondConsole(t, web, bob, "Made-up Lite")

	var others []netOtherConsole
	got := console.do("GET", "/install/consoles/others", nil, "Authorization", otherAuth)
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &others) != nil || len(others) != 1 {
		t.Fatalf("the others: %d %s", got.Code, got.Body.String())
	}
	if others[0].Id != keyId || others[0].Name != "Switch" || others[0].When == 0 || len(others[0].Items) != 3 || others[0].Items[1].Version != 65536 {
		t.Fatalf("the other console: %+v", others[0])
	}
	if strings.Contains(got.Body.String(), "storage") {
		t.Fatalf("only the title ID, the type and the version: %s", got.Body.String())
	}
	var mine []netOtherConsole
	json.Unmarshal(console.do("GET", "/install/consoles/others", nil, "Authorization", auth).Body.Bytes(), &mine)
	if len(mine) != 1 || mine[0].Id != otherId || mine[0].When != 0 || len(mine[0].Items) != 0 {
		t.Fatalf("one that never told: %+v", mine)
	}

	path := "/api/install/consoles/" + keyId + "/prepare"
	for _, body := range []string{`{"to":"` + keyId + `"}`, `{"to":"0000000000000000"}`, "nonsense"} {
		if code := sendJSON(bob, "POST", path, body).Code; code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, code)
		}
	}
	if code := sendJSON(bob, "POST", path, `{"to":"`+otherId+`"}`).Code; code != http.StatusOK {
		t.Fatalf("asked: %d", code)
	}
	sendJSON(bob, "POST", path, `{"to":"`+otherId+`"}`)
	if web.netPushes.waiting(otherId) != 1 || web.netPushes.waiting(keyId) != 0 {
		t.Fatal("asked once, of the other console")
	}
	if !noted(web, activity.ACTION_NET_PREPARE, "bob", `"Switch" → "Made-up Lite"`) {
		t.Fatalf("noted: %+v", web.activities().List())
	}
	var answer pushWaitAnswer
	json.Unmarshal(console.do("GET", "/install/push/wait?timeout=1", nil, "Authorization", otherAuth).Body.Bytes(), &answer)
	if len(answer.Items) != 1 || answer.Items[0].Action != "prepare" || answer.Items[0].From != keyId || answer.Items[0].Name != "Switch" {
		t.Fatalf("the console gets it: %+v", answer.Items)
	}
	if body := bob.do("GET", "/consoles.html", nil).Body.String(); !strings.Contains(body, `data-console-prepare="`+keyId+`"`) || !strings.Contains(body, `id="consolePrepare"`) {
		t.Fatal("Pass to another console on the page")
	}
}

// Send to console knows what the files need: the firmware of the game, to warn of a console with
// an older one.
func TestNetGameFilesTellTheFirmware(t *testing.T) {
	web, _, bob, _, _, _, _ := pushWeb(t)
	_, localDB := web.state.get()
	localDB.TitlesMap["0100000000010"].File.Metadata.RequiredTitleVersion = 20<<26 | 1<<20
	web.netFilesForget()
	var page struct {
		Files []netGameFile `json:"files"`
	}
	json.Unmarshal(bob.do("GET", "/api/install/game/0100000000010000", nil).Body.Bytes(), &page)
	for _, file := range page.Files {
		if want := map[string]string{"game": "20.1.0"}[file.Kind]; file.RequiredFirmware != want {
			t.Errorf("%s: %q, want %q", file.Kind, file.RequiredFirmware, want)
		}
	}
}
