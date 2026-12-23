package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/activity"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

func askRows(t *testing.T, c *client) []netAskRow {
	t.Helper()
	got := c.do("GET", "/api/install/asks", nil)
	rows := []netAskRow{}
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &rows) != nil {
		t.Fatalf("the games asked for: %d %s", got.Code, got.Body.String())
	}
	return rows
}

// A console asks for a game; its user, and nobody else, sees it and accepts it: the game goes with
// its update and its DLC, marked as asked for, once.
func TestNetAskAccepted(t *testing.T) {
	web, admin, bob, console, auth, keyId, files := pushWeb(t)
	ask := func() string {
		got := sendJSON(console, "POST", "/install/asks", `{"titleId":"0100000000010000"}`, "Authorization", auth)
		if got.Code != http.StatusOK {
			t.Fatalf("asked for: %d %s", got.Code, got.Body.String())
		}
		return strings.TrimSpace(got.Body.String())
	}
	const waits = `{"asks":[{"titleId":"0100000000010000","state":"waiting"}]}`
	if got := ask(); got != waits {
		t.Fatalf("it waits: %s", got)
	}
	if got := ask(); got != waits {
		t.Fatalf("asked for twice, it waits once: %s", got)
	}
	if rows := askRows(t, admin); len(rows) != 0 {
		t.Fatalf("another user sees it: %+v", rows)
	}
	rows := askRows(t, bob)
	if len(rows) != 1 || rows[0].KeyId != keyId || rows[0].Game != "Game" || rows[0].Console != "Switch" {
		t.Fatalf("its user sees it: %+v", rows)
	}
	decide := "/api/install/asks/" + keyId + "/0100000000010000"
	if code := admin.do("POST", decide, url.Values{"action": {"accept"}}).Code; code != http.StatusNotFound {
		t.Fatalf("another user answers: %d", code)
	}
	if code := bob.do("POST", decide, url.Values{}).Code; code != http.StatusBadRequest {
		t.Fatalf("neither yes nor no: %d", code)
	}
	if got := bob.do("POST", decide, url.Values{"action": {"accept"}}); got.Code != http.StatusOK {
		t.Fatalf("accepted: %d %s", got.Code, got.Body.String())
	}
	if code := bob.do("POST", decide, url.Values{"action": {"accept"}}).Code; code != http.StatusGone {
		t.Fatalf("accepted twice: %d", code)
	}
	if rows := askRows(t, bob); len(rows) != 0 {
		t.Fatalf("answered, it is not shown: %+v", rows)
	}
	got := console.do("GET", "/install/push/wait?timeout=1", nil, "Authorization", auth)
	var answer pushWaitAnswer
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &answer) != nil || len(answer.Items) != 3 {
		t.Fatalf("what the console gets: %d %s", got.Code, got.Body.String())
	}
	for i, kind := range []string{"game", "update", "dlc"} {
		if item := answer.Items[i]; item.Kind != kind || !item.Asked || item.FileId != files[kind] {
			t.Fatalf("the %s: %+v", kind, item)
		}
	}
	// kept: the app started again tells the same
	web.netAsks.read, web.netAsks.list = false, nil
	if got := ask(); got != `{"asks":[{"titleId":"0100000000010000","state":"accepted"}]}` {
		t.Fatalf("the console reads the answer: %s", got)
	}
	noted := false
	for _, entry := range web.activities().List() {
		noted = noted || entry.Action == activity.ACTION_NET_ASK && entry.Detail == `"Switch": Game`
	}
	if !noted {
		t.Fatal("what was asked for is noted")
	}
	// a file sent from the web as always is not marked
	sendJSON(bob, "POST", "/api/install/push", pushBody(keyId, files["game"]))
	if got := console.do("GET", "/install/push/wait?timeout=1", nil, "Authorization", auth); got.Code != http.StatusOK || strings.Contains(got.Body.String(), "asked") {
		t.Fatalf("a normal send: %d %s", got.Code, got.Body.String())
	}
}

// Declined, nothing is sent and the console is told; it is forgotten after a day.
func TestNetAskDeclinedAndForgotten(t *testing.T) {
	web, _, bob, console, auth, keyId, _ := pushWeb(t)
	sendJSON(console, "POST", "/install/asks", `{"titleId":"0100000000010000"}`, "Authorization", auth)
	if code := bob.do("POST", "/api/install/asks/"+keyId+"/0100000000010000", url.Values{"action": {"decline"}}).Code; code != http.StatusOK {
		t.Fatalf("declined: %d", code)
	}
	if web.netPushes.waiting(keyId) != 0 {
		t.Fatal("something was sent")
	}
	again := sendJSON(console, "POST", "/install/asks", `{"titleId":"0100000000010000"}`, "Authorization", auth)
	if !strings.Contains(again.Body.String(), `"declined"`) || len(askRows(t, bob)) != 0 {
		t.Fatalf("asked for again the same day: %s", again.Body.String())
	}
	web.netAsks.mutex.Lock()
	left := len(web.netAsksNow(time.Now().Add(25 * time.Hour)))
	web.netAsks.mutex.Unlock()
	if left != 0 {
		t.Fatalf("forgotten after a day: %d", left)
	}
}

// What cannot be asked for, who cannot ask, and how many wait at most.
func TestNetAskLimits(t *testing.T) {
	web, _, bob, console, auth, keyId, _ := pushWeb(t)
	post := func(body string) int {
		return sendJSON(console, "POST", "/install/asks", body, "Authorization", auth).Code
	}
	if code := post(`{"titleId":"nothing"}`); code != http.StatusBadRequest {
		t.Fatalf("not a title ID: %d", code)
	}
	if code := post(`{"titleId":"01000000000F0000"}`); code != http.StatusGone {
		t.Fatalf("not in the library: %d", code)
	}
	if code := sendJSON(bob, "POST", "/install/asks", `{"titleId":"0100000000010000"}`).Code; code == http.StatusOK {
		t.Fatalf("without the key of a console: %d", code)
	}
	list := []netAsk{}
	for i := 0; i < netAsksMax; i++ {
		list = append(list, netAsk{KeyId: keyId, Owner: "bob", TitleId: fmt.Sprintf("01000000%04X0000", i+512), State: netAskWaiting, When: time.Now()})
	}
	web.netAsks.mutex.Lock()
	web.netAsks.read, web.netAsks.list = true, list
	web.netAsks.mutex.Unlock()
	if code := post(`{"titleId":"0100000000010000"}`); code != http.StatusTooManyRequests {
		t.Fatalf("too many wait: %d", code)
	}
	if rows := askRows(t, bob); len(rows) != 0 {
		t.Fatalf("games no longer in the library are not shown: %+v", rows)
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.NetInstall.Enabled = false })
	if code := console.do("GET", "/install/asks", nil, "Authorization", auth).Code; code != http.StatusNotFound {
		t.Fatalf("turned off: %d", code)
	}
}
