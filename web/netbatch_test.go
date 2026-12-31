package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// batchKinds tells the files of a game of a batch in short: "game update dlc".
func batchKinds(game netBatchGame) string {
	kinds := []string{}
	for _, file := range game.Files {
		kinds = append(kinds, fmt.Sprintf("%s:%s", file.Kind, file.FileId))
	}
	return strings.Join(kinds, " ")
}

// What a console lacks of the games chosen: all of one not installed, the update and the DLC of
// one that is out of date, nothing of one it has whole.
func TestNetBatchOf(t *testing.T) {
	const firmware20 = 20 << 26
	file := func(id string, kind string, key string, titleId string, version int, size int64) netFile {
		return netFile{id: id, kind: kind, gameKey: key, titleId: titleId, version: version, size: size, game: "Game " + key[12:], name: id + ".nsp"}
	}
	a, b, c, d := "0100000000010", "0100000000020", "0100000000030", "0100000000040"
	kept := []netFile{
		file("a-game", netFolderGames, a, "0100000000010000", 0, 100),
		file("a-update", netFolderUpdates, a, "0100000000010800", 131072, 20),
		file("a-dlc2", netFolderDlc, a, "0100000000011002", 0, 3),
		file("a-dlc1", netFolderDlc, a, "0100000000011001", 0, 2),
		// a game with its newest update inside
		file("b-game", netFolderGames, b, "0100000000020000", 65536, 200),
		file("b-update", netFolderUpdates, b, "0100000000020800", 65536, 30),
		// an update whose game is not in the library
		file("c-update", netFolderUpdates, c, "0100000000030800", 65536, 5),
		file("d-game", netFolderGames, d, "0100000000040000", 0, 400),
	}
	kept[7].requiredSystem = firmware20
	prefixes := []string{a, b, c, d}

	// a console that told nothing: everything
	games := netBatchOf(nil, kept, nil, prefixes, true)
	for i, want := range []string{"game:a-game update:a-update dlc:a-dlc1 dlc:a-dlc2", "game:b-game", "update:c-update", "game:d-game"} {
		if got := batchKinds(games[i]); got != want || games[i].Installed {
			t.Errorf("nothing told, game %d: %q, want %q", i, got, want)
		}
	}
	if games[0].Size != 125 || games[0].Name != "Game 0" || games[0].TitleId != "0100000000010000" || games[3].NeedsFirmware != "" {
		t.Errorf("the game: %+v", games[0])
	}

	inventory := &netInventory{System: &netConsoleFacts{Firmware: "19.0.1"}, Items: []netInventoryItem{
		{TitleId: "0100000000010000", Type: "game"}, {TitleId: "0100000000010800", Type: "update", Version: 65536}, {TitleId: "0100000000011001", Type: "dlc"},
		{TitleId: "0100000000020000", Type: "game"}, {TitleId: "0100000000020800", Type: "update", Version: 65536}}}
	games = netBatchOf(inventory, kept, nil, prefixes, true)
	for i, want := range []string{"update:a-update dlc:a-dlc2", "", "", "game:d-game"} {
		if got := batchKinds(games[i]); got != want {
			t.Errorf("game %d: %q, want %q", i, got, want)
		}
	}
	if !games[0].Installed || games[3].Installed || games[3].NeedsFirmware != "20.0.0" || games[0].NeedsFirmware != "" {
		t.Errorf("installed and firmware: %+v", games)
	}
	// without DLC, and what waits already is not sent twice
	games = netBatchOf(inventory, kept, map[string]bool{"d-game": true}, prefixes, false)
	if batchKinds(games[0]) != "update:a-update" || batchKinds(games[3]) != "" || games[3].Waiting != 1 {
		t.Errorf("without DLC, one waiting: %+v", games)
	}
}

// The games chosen are shown and then sent, as many files as may wait, only to a console of the user.
func TestNetBatchShownAndSent(t *testing.T) {
	web, admin, bob, console, auth, keyId, files := pushWeb(t)
	sizes := keptSizes(web)
	path := "/api/install/consoles/" + keyId + "/games"
	const ids = "0100000000010000,0100000000099000"
	if code := admin.do("GET", path+"?ids="+ids, nil).Code; code != http.StatusNotFound {
		t.Fatalf("the console of another user: %d", code)
	}
	for _, bad := range []string{"", "nonsense", strings.Repeat("0100000000010000,", netBatchMax) + "0100000000010000"} {
		if code := bob.do("GET", path+"?ids="+bad, nil).Code; code != http.StatusBadRequest {
			t.Fatalf("ids %.20q: %d", bad, code)
		}
	}
	look := func(query string) netBatch {
		t.Helper()
		var batch netBatch
		got := bob.do("GET", path+query, nil)
		if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &batch) != nil {
			t.Fatalf("shown: %d %s", got.Code, got.Body.String())
		}
		return batch
	}
	batch := look("?dlc=true&ids=" + ids)
	if batch.Known || batch.Files != 3 || batch.Size != sizes["game"]+sizes["update"]+sizes["dlc"] || batch.Room != netPushMax || len(batch.Games) != 2 || len(batch.Games[1].Files) != 0 {
		t.Fatalf("nothing told yet: %+v", batch)
	}
	sendJSON(console, "POST", "/install/inventory", consoleInventory, "Authorization", auth)
	batch = look("?ids=" + ids)
	if !batch.Known || batch.System == nil || batch.System.SdFree != 1000000 || batch.Files != 1 || batch.Games[0].Files[0].FileId != files["update"] {
		t.Fatalf("without DLC: %+v", batch)
	}
	if batch = look("?dlc=true&ids=" + ids); batch.Files != 2 || batch.Size != sizes["update"]+sizes["dlc"] {
		t.Fatalf("with DLC: %+v", batch)
	}

	// one more may wait: one goes, one is left, and the next look has only that one
	waiting := []*netPush{}
	for i := 0; i < netPushMax-1; i++ {
		waiting = append(waiting, &netPush{id: fmt.Sprintf("%032x", i), keyId: keyId, fileId: files["game"], made: time.Now()})
	}
	if err := web.netPushes.add(waiting); err != nil {
		t.Fatal(err)
	}
	const body = `{"titleIds":["0100000000010000","0100000000099000"],"dlc":true}`
	got := sendJSON(bob, "POST", path, body)
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"queued":1`) || !strings.Contains(got.Body.String(), `"left":1`) {
		t.Fatalf("one fits: %d %s", got.Code, got.Body.String())
	}
	if batch = look("?dlc=true&ids=" + ids); batch.Room != 0 || batch.Files != 1 || batch.Games[0].Waiting != 1 || batch.Games[0].Files[0].FileId != files["dlc"] {
		t.Fatalf("what is left: %+v", batch)
	}
	if code := sendJSON(bob, "POST", path, body).Code; code != http.StatusTooManyRequests {
		t.Fatalf("full: %d", code)
	}
	var answer pushWaitAnswer
	json.Unmarshal(console.do("GET", "/install/push/wait?timeout=1", nil, "Authorization", auth).Body.Bytes(), &answer)
	if len(answer.Items) != netPushMax || answer.Items[netPushMax-1].FileId != files["update"] {
		t.Fatalf("the console gets them: %d", len(answer.Items))
	}
	for _, bad := range []string{"", "nonsense", `{"titleIds":[]}`, `{"titleIds":["x"]}`} {
		if code := sendJSON(bob, "POST", path, bad).Code; code != http.StatusBadRequest {
			t.Fatalf("body %q: %d", bad, code)
		}
	}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.NetInstall.Enabled = false })
	if code := bob.do("GET", path+"?ids="+ids, nil).Code; code != http.StatusConflict {
		t.Fatalf("turned off: %d", code)
	}
}
