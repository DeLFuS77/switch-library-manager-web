package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
)

func shotName(n int) string {
	return strings.Repeat(string("0123456789abcdef"[n%16]), 64) + ".jpg"
}

func TestScreenshotNames(t *testing.T) {
	urls := []string{"https://example.com/other.jpg", remoteCoverBase + "not-a-hash.jpg"}
	for i := 0; i < 10; i++ {
		urls = append(urls, remoteCoverBase+shotName(i))
	}
	names := screenshotNames(urls)
	// the screenshots of other servers are left alone, and only the first 8 are taken
	if len(names) != offlineShotsPerGame || names[0] != shotName(0) || names[7] != shotName(7) {
		t.Fatalf("unexpected names: %v", names)
	}
}

func TestOfflineShotsPlan(t *testing.T) {
	web := newTestWeb(t)
	if plan := web.offlineShotsPlan(); plan.Games != 0 || plan.Missing != 0 {
		t.Fatalf("empty library: %+v", plan)
	}
	switchDB, localDB := testDatabases(t)
	// the owned game has 3 screenshots, one in the cache already; the game not owned has some too
	switchDB.TitlesMap["0100000000010"].Attributes.Screenshots = []string{remoteCoverBase + shotName(1), remoteCoverBase + shotName(2), remoteCoverBase + shotName(3)}
	switchDB.TitlesMap["0100000000020"].Attributes.Screenshots = []string{remoteCoverBase + shotName(4)}
	web.state.set(switchDB, localDB)
	folder := filepath.Join(web.dataFolder, "img")
	if err := os.MkdirAll(folder, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, shotName(2)), make([]byte, 1000), 0644); err != nil {
		t.Fatal(err)
	}

	plan := web.offlineShotsPlan()
	if plan.Games != 1 || plan.Shots != 3 || plan.Saved != 1 || plan.Missing != 2 || plan.MissingGames != 1 || len(plan.names) != 2 {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	// the size of the screenshots left is measured on the ones in the cache
	if plan.Estimate != 2000 || plan.MinFree != offlineShotsMinFree || plan.Running {
		t.Fatalf("unexpected estimate: %+v", plan)
	}

	// nothing left: nothing starts
	for _, name := range plan.names {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := web.startOfflineShots(); err != errOfflineShotsNothing {
		t.Fatalf("nothing to download, got %v", err)
	}
	if web.cancelOfflineShots() {
		t.Fatal("no download to cancel")
	}
}

func offlineShotsTask(t *testing.T, web *Web, id int64) tasklog.Task {
	t.Helper()
	for _, task := range web.taskLog().Snapshot() {
		if task.Id == id {
			return task
		}
	}
	t.Fatalf("task %d not found", id)
	return tasklog.Task{}
}

func TestOfflineShotsDownloadEnds(t *testing.T) {
	web := newTestWeb(t)
	// names the cache never fetches fail at once, without the network
	bad := []string{}
	for i := 0; i < offlineShotsMaxFailures+5; i++ {
		bad = append(bad, "bad.jpg")
	}

	// cancelled: the task ends as cancelled, not as a failure to tell
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	id := web.taskLog().Start(TASK_SCREENSHOTS, tasklog.TRIGGER_MANUAL)
	web.downloadOfflineShots(ctx, id, bad)
	if task := offlineShotsTask(t, web, id); task.Ending() != tasklog.ENDING_CANCELLED {
		t.Fatalf("cancelled: %+v %+v", task, task.Error)
	}

	// failures in a row: it stops with the warning of the network, not as a failure
	id = web.taskLog().Start(TASK_SCREENSHOTS, tasklog.TRIGGER_MANUAL)
	web.downloadOfflineShots(context.Background(), id, bad)
	task := offlineShotsTask(t, web, id)
	if task.Status != tasklog.TASK_WARNING || task.Error != nil || task.Files != 0 {
		t.Fatalf("stopped: %+v", task)
	}
	warned := false
	for _, note := range task.Warnings {
		warned = warned || note.Text == NOTE_SCREENSHOTS_OFFLINE
	}
	if !warned {
		t.Fatalf("no warning of the network: %+v", task.Warnings)
	}
}

func TestOfflineShotsPlanIsForAdministrators(t *testing.T) {
	get := httptest.NewRequest(http.MethodGet, offlineShotsPath, nil)
	if roleAllows(ROLE_VIEWER, get) || roleAllows(ROLE_EDITOR, get) || !roleAllows(ROLE_ADMIN, get) {
		t.Fatal("the plan tells the disk of the server: administrators only")
	}
	post := httptest.NewRequest(http.MethodPost, offlineShotsPath, nil)
	if roleAllows(ROLE_VIEWER, post) || roleAllows(ROLE_EDITOR, post) {
		t.Fatal("the download is started by administrators only")
	}
}

func TestPublisherLink(t *testing.T) {
	if link := (NamedCount{Name: "Red Hook Studios"}).PublisherLink(); link != "/index.html?missing=0&publisher=Red+Hook+Studios" {
		t.Fatalf("unexpected link: %q", link)
	}
	if link := (NamedCount{Name: "A|B"}).PublisherLink(); link != "" {
		t.Fatalf("a name with the separator has no link: %q", link)
	}
}
