package web

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// throughCable are the requests of a handler as the ones of a console on a USB cable.
func throughCable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = "169.254.85.84:7"
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), overCableKey{}, true)))
	})
}

// cableWeb is an app without users nor the network install, with a game: whoever opens it, and a
// console on the cable.
func cableWeb(t *testing.T) (*Web, *client, *client) {
	t.Helper()
	web := usersWeb(t)
	dir := t.TempDir()
	name := "Game [0100000000010000][v0].nsp"
	os.WriteFile(filepath.Join(dir, name), []byte("data of the game"), 0o644)
	web.state.set(&db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{}}, &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{
		"0100000000010": {BaseExist: true, File: db.SwitchFileInfo{ExtendedInfo: db.ExtendedFileInfo{FileName: name, BaseFolder: dir, Size: int64(len("data of the game"))},
			Metadata: &switchfs.ContentMetaAttributes{TitleId: "0100000000010000"}}},
	}})
	web.HandleNetInstall()
	web.HandleConsoles()
	handler := web.auth.middleware(web.router)
	return web, &client{t: t, handler: handler}, &client{t: t, handler: throughCable(handler)}
}

// pairOnCable accepts a console as the page does, and gives the key it got.
func pairOnCable(t *testing.T, person *client, console *client) string {
	t.Helper()
	asked := sendBody(console, "POST", "/install/pair", []byte(`{"console":"Living room"}`))
	answer := map[string]any{}
	json.Unmarshal(asked.Body.Bytes(), &answer)
	if asked.Code != http.StatusCreated {
		t.Fatalf("the console asks: %d %s", asked.Code, asked.Body.String())
	}
	rows := pairsOf(t, person)
	if len(rows) != 1 || rows[0].Code != answer["code"] || !rows[0].CanEnable {
		t.Fatalf("the consoles waiting: %+v, not %v", rows, answer["code"])
	}
	if got := person.do("POST", "/api/install/pairs/"+rows[0].Id, url.Values{"action": {"accept"}, "enable": {"true"}}); got.Code != http.StatusOK {
		t.Fatalf("accepted: %d %s", got.Code, got.Body.String())
	}
	code, told := waitPair(console, answer["id"].(string))
	key, _ := told["key"].(string)
	if code != http.StatusOK || key == "" || told["enabled"] != true {
		t.Fatalf("the console waits: %d %v", code, told)
	}
	return key
}

func TestConsoleOnTheCableNeedsNoUser(t *testing.T) {
	web, person, console := cableWeb(t)
	if got := console.do("GET", "/install/hello", nil); got.Code != http.StatusOK {
		t.Fatalf("hello: %d %s", got.Code, got.Body.String())
	}
	key := pairOnCable(t, person, console)
	if web.auth.Enabled() || web.auth.users.Count() != 0 {
		t.Fatal("a console on the cable turned the login on")
	}
	auth := basic("nxdock", key)
	if got := console.do("GET", "/install/dbi/Games/", nil, "Authorization", auth); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "[0100000000010000][v0].nsp") {
		t.Fatalf("the games: %d %s", got.Code, got.Body.String())
	}

	// its saves, and it among the consoles of whoever opens the app
	save := sendBody(console, "POST", "/install/saves/0100000000010000", saveZip(t, "save.dat"), "Authorization", auth)
	if save.Code != http.StatusOK {
		t.Fatalf("a save: %d %s", save.Code, save.Body.String())
	}
	if saves := listSaves(t, person, netSavesApi); len(saves) != 1 {
		t.Fatalf("the saves on the web: %+v", saves)
	}
	if got := person.do("GET", "/api/install/consoles", nil); !strings.Contains(got.Body.String(), "Living room") {
		t.Fatalf("the consoles on the web: %d %s", got.Code, got.Body.String())
	}
	if got := person.do("GET", "/consoles.html", nil); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), "Living room") {
		t.Fatalf("the page of the consoles: %d", got.Code)
	}

	// a game sent from the web
	kept, _ := web.netFilesKept(settings.ReadSettings(web.dataFolder).NetInstall)
	if len(kept) != 1 {
		t.Fatalf("the files: %+v", kept)
	}
	if got := sendJSON(person, "POST", "/api/install/push", pushBody(web.auth.cable.KeyRows("")[0].ID, kept[0].id)); got.Code != http.StatusOK {
		t.Fatalf("sent from the web: %d %s", got.Code, got.Body.String())
	}
	var sent pushWaitAnswer
	if got := console.do("GET", "/install/push/wait?timeout=1", nil, "Authorization", auth); got.Code != http.StatusOK ||
		json.Unmarshal(got.Body.Bytes(), &sent) != nil || len(sent.Items) != 1 {
		t.Fatalf("what the console is sent: %d %s", got.Code, got.Body.String())
	}

	// what it does is of nobody, as all is without users
	for _, entry := range web.activities().List() {
		if entry.User != "" {
			t.Errorf("recorded as done by %q: %+v", entry.User, entry)
		}
	}
	if len(web.activities().List()) == 0 {
		t.Error("nothing was recorded")
	}

	// still there after a start, and gone once revoked
	again, err := newAuth(web.dataFolder)
	if err != nil {
		t.Fatal(err)
	}
	rows := again.cable.KeyRows("")
	if len(rows) != 1 || again.Enabled() {
		t.Fatalf("after a start: %+v, login %v", rows, again.Enabled())
	}
	if got := person.do("DELETE", "/api/keys/"+rows[0].ID, nil); got.Code != http.StatusOK {
		t.Fatalf("revoked: %d %s", got.Code, got.Body.String())
	}
	if got := console.do("GET", "/install/dbi/Games/", nil, "Authorization", auth); got.Code != http.StatusUnauthorized {
		t.Fatalf("with a key revoked: %d", got.Code)
	}
}

// Without users whoever is on the local network is an administrator; a console on the cable is not.
func TestConsoleOnTheCableIsNoAdministrator(t *testing.T) {
	_, person, console := cableWeb(t)
	auth := basic("nxdock", pairOnCable(t, person, console))
	for _, path := range []string{"/settings.html", "/index.html", "/users.html", "/api/keys", "/api/install/pairs", "/backup/download", "/consoles.html"} {
		if got := console.do("GET", path, nil); got.Code != http.StatusUnauthorized {
			t.Errorf("%s over the cable without a key: %d", path, got.Code)
		}
		if got := console.do("GET", path, nil, "Authorization", auth); got.Code != http.StatusForbidden {
			t.Errorf("%s over the cable with a key: %d", path, got.Code)
		}
	}
	if got := console.do("POST", "/sync", url.Values{}, "Authorization", auth); got.Code != http.StatusForbidden {
		t.Errorf("a scan over the cable: %d", got.Code)
	}
	if got := console.do("GET", "/install/dbi/Games/", nil, "Authorization", basic("nxdock", "slm_"+strings.Repeat("a", 43))); got.Code != http.StatusUnauthorized {
		t.Errorf("a key made up: %d", got.Code)
	}
}

// The cable is told by the connection: an address of its own, taken on the network, opens nothing.
func TestTheNetworkIsNotTheCable(t *testing.T) {
	web, person, console := cableWeb(t)
	key := pairOnCable(t, person, console)
	auth := basic("nxdock", key)
	for _, ip := range []string{"169.254.85.84", "192.168.1.30", "127.0.0.1"} {
		other := &client{t: t, handler: person.handler, ip: ip}
		for _, path := range []string{"/install/hello", "/install/dbi/Games/"} {
			if got := other.do("GET", path, nil, "Authorization", auth); got.Code != http.StatusForbidden {
				t.Errorf("%s from %s: %d", path, ip, got.Code)
			}
		}
		if got := sendBody(other, "POST", "/install/pair", []byte(`{"console":"x"}`)); got.Code != http.StatusForbidden {
			t.Errorf("a pairing from %s: %d", ip, got.Code)
		}
	}
	// with a user, a key of the cable is of nobody on the network until it is theirs
	web.auth.users.Add("alice", "alpha-secret-11", ROLE_ADMIN)
	other := &client{t: t, handler: person.handler}
	if got := other.do("GET", "/install/dbi/Games/", nil, "Authorization", auth); got.Code != http.StatusUnauthorized {
		t.Errorf("a key of the cable on the network: %d", got.Code)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if cableContext(context.Background(), a).Value(overCableKey{}) != nil {
		t.Error("any connection is taken for one of the cable")
	}
}

// The first user made has the consoles of the cable and their saves, with nothing to pair again.
func TestTheFirstUserHasTheConsolesOfTheCable(t *testing.T) {
	web, person, console := cableWeb(t)
	auth := basic("nxdock", pairOnCable(t, person, console))
	if got := sendBody(console, "POST", "/install/saves/0100000000010000", saveZip(t, "save.dat"), "Authorization", auth); got.Code != http.StatusOK {
		t.Fatalf("a save: %d %s", got.Code, got.Body.String())
	}
	created := person.do("POST", "/users/create", url.Values{"name": {"alice"}, "password": {"alpha-secret-11"}, "setup_code": {web.auth.setup.code}})
	if created.Code != http.StatusSeeOther || !web.auth.Enabled() {
		t.Fatalf("the first user: %d %s", created.Code, created.Header().Get("Location"))
	}
	if rows := web.auth.users.KeyRows("alice"); len(rows) != 1 || rows[0].Name != "Living room" || len(web.auth.cable.KeyRows("")) != 0 {
		t.Fatalf("the consoles of the first user: %+v", rows)
	}
	for _, c := range []*client{console, {t: t, handler: person.handler}} {
		if got := c.do("GET", "/install/dbi/Games/", nil, "Authorization", auth); got.Code != http.StatusOK {
			t.Fatalf("the console goes on: %d %s", got.Code, got.Body.String())
		}
	}
	saves := listSaves(t, person, netSavesApi)
	if len(saves) != 1 {
		t.Fatalf("the saves of the first user: %+v", saves)
	}
	if got := person.do("GET", netSavesApi+"/0100000000010000/"+saves[0].Id, nil); got.Code != http.StatusOK {
		t.Fatalf("the save itself: %d", got.Code)
	}
	// a second time there is nothing left to give
	web.handOverCable()
	if len(listSaves(t, person, netSavesApi)) != 1 || len(web.auth.users.KeyRows("alice")) != 1 {
		t.Fatal("handed over twice")
	}
}

// With users the cable is one more way in: it needs a key as the network does.
func TestTheCableWithUsers(t *testing.T) {
	web, admin, key := netWeb(t)
	console := &client{t: t, handler: throughCable(admin.handler)}
	if got := console.do("GET", "/install/dbi/Games/", nil); got.Code != http.StatusUnauthorized {
		t.Fatalf("without a key: %d", got.Code)
	}
	if got := console.do("GET", "/install/dbi/Games/", nil, "Authorization", basic("nxdock", key)); got.Code != http.StatusOK {
		t.Fatalf("with one: %d %s", got.Code, got.Body.String())
	}
	if len(web.auth.cable.KeyRows("")) != 0 {
		t.Fatal("a key of the cable was made")
	}
}

// A file that cannot be read does not keep the app from starting.
func TestCableKeysThatCannotBeRead(t *testing.T) {
	web := usersWeb(t)
	os.WriteFile(filepath.Join(web.dataFolder, CABLE_FILENAME), []byte("{not json"), 0o600)
	auth, err := newAuth(web.dataFolder)
	if err != nil || auth.Enabled() {
		t.Fatalf("%v", err)
	}
	if _, _, err := auth.cable.AddAPIKey(cableOwner, "Switch", ROLE_CONSOLE); err != nil {
		t.Fatal(err)
	}
}
