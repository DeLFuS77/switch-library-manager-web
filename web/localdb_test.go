package web

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	bolt "go.etcd.io/bbolt"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// fastLocalDbRetries makes the waits for a held library database short.
func fastLocalDbRetries(t *testing.T) {
	retry, try := localDbRetry, localDbTry
	localDbRetry, localDbTry = 150*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() {
		localDbRetry, localDbTry = retry, try
		setStartingNotice("")
	})
}

// holdLocalDb opens the library database of folder as another copy of the app would.
func holdLocalDb(t *testing.T, folder string) *bolt.DB {
	t.Helper()
	held, err := bolt.Open(filepath.Join(folder, db.LOCAL_DB_FILENAME), 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	return held
}

func writeOwner(t *testing.T, web *Web, owner localDbOwner) {
	t.Helper()
	data, _ := json.Marshal(owner)
	if err := os.WriteFile(web.localDbOwnerPath(), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

// A library database held by another copy of the app is waited for instead of ending the app:
// the page of the start and the log, once, say who holds it, the health check of the container
// passes, and the app goes on as soon as it is free. As it stops, it lets it go at once.
func TestHeldLocalDbIsWaitedFor(t *testing.T) {
	fastLocalDbRetries(t)
	web := newTestWeb(t)
	logs, recorded := observer.New(zapcore.InfoLevel)
	web.sugarLogger = zap.New(logs).Sugar()
	held := holdLocalDb(t, web.dataFolder)
	since := time.Date(2026, 12, 6, 12, 2, 0, 0, time.Local)
	writeOwner(t, web, localDbOwner{Host: "abc123", PID: 7, Started: since})

	type opened struct {
		manager *db.LocalSwitchDBManager
		err     error
	}
	result := make(chan opened, 1)
	go func() {
		manager, err := web.openLocalDB()
		result <- opened{manager, err}
	}()
	waitFor(t, "the notice is shown", func() bool { return currentStartingNotice("en") != "" })
	notice := currentStartingNotice("en")
	if !strings.Contains(notice, "abc123, PID 7") || !strings.Contains(notice, "2026-12-06 12:02") || !strings.Contains(notice, "another copy of the app") {
		t.Fatalf("notice: %q", notice)
	}
	if spanish := currentStartingNotice("es"); !strings.Contains(spanish, "otra copia de la aplicación (abc123, PID 7") {
		t.Fatalf("translated: %q", spanish)
	}

	handler := startingHandler(nil)
	get := func(path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		return recorder
	}
	if health := get("/healthz"); health.Code != http.StatusOK || !strings.Contains(health.Body.String(), "abc123") {
		t.Fatalf("the health check passes while waiting: %d %q", health.Code, health.Body.String())
	}
	if detail := get("/healthz?detail=1"); detail.Code != http.StatusServiceUnavailable || !strings.Contains(detail.Body.String(), "abc123") {
		t.Fatalf("the page of the start keeps waiting: %d %s", detail.Code, detail.Body.String())
	}
	page := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept", "text/html")
	handler.ServeHTTP(page, request)
	if !strings.Contains(page.Body.String(), "abc123, PID 7") {
		t.Fatalf("page: %s", page.Body.String())
	}

	// several tries: the log says it once
	time.Sleep(4 * localDbRetry)
	select {
	case got := <-result:
		t.Fatalf("opened while held: %v", got.err)
	default:
	}
	if warnings := recorded.FilterMessageSnippet("in use by another copy").Len(); warnings != 1 {
		t.Fatalf("logged %d times", warnings)
	}

	held.Close()
	var got opened
	select {
	case got = <-result:
	case <-time.After(10 * time.Second):
		t.Fatal("not opened once free")
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	if currentStartingNotice("en") != "" {
		t.Fatal("the notice is gone once it goes on")
	}
	if health := get("/healthz"); health.Code != http.StatusServiceUnavailable {
		t.Fatalf("starting again: %d", health.Code)
	}
	if owner, ok := web.readLocalDbOwner(); !ok || owner.PID != os.Getpid() {
		t.Fatalf("this app holds it now: %+v", owner)
	}

	web.localDbManager = got.manager
	web.Stop()
	if _, err := os.Stat(web.localDbOwnerPath()); !os.IsNotExist(err) {
		t.Fatalf("the owner is removed as the app stops: %v", err)
	}
	again, err := db.OpenLocalSwitchDBManager(web.dataFolder, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("let go as the app stops: %v", err)
	}
	again.Close()
}

// An owner with the name and the process of this app is one an app stopped without closing the
// database left: the notice does not name it. Without an owner it does not either.
func TestHeldLocalDbWithoutKnownOwner(t *testing.T) {
	fastLocalDbRetries(t)
	web := newTestWeb(t)
	holdLocalDb(t, web.dataFolder)
	host, _ := os.Hostname()
	writeOwner(t, web, localDbOwner{Host: host, PID: os.Getpid(), Started: time.Now()})
	if format, _ := web.localDbHolder(); format != NOTICE_LOCAL_DB_HELD {
		t.Fatalf("left by this app: %q", format)
	}
	os.Remove(web.localDbOwnerPath())
	if format, _ := web.localDbHolder(); format != NOTICE_LOCAL_DB_HELD {
		t.Fatalf("no owner: %q", format)
	}

	// the app stopping while it waits ends the wait
	result := make(chan error, 1)
	go func() {
		_, err := web.openLocalDB()
		result <- err
	}()
	waitFor(t, "waiting", func() bool { return currentStartingNotice("en") != "" })
	if !strings.Contains(currentStartingNotice("en"), "another program") {
		t.Fatalf("notice: %q", currentStartingNotice("en"))
	}
	web.Stop()
	select {
	case err := <-result:
		if !errors.Is(err, errStoppedWaiting) {
			t.Fatalf("stopped: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting after the stop")
	}
}

// Stop lets go of the owner of another copy that opened the database in between.
func TestStopKeepsOwnerOfAnotherCopy(t *testing.T) {
	web := newTestWeb(t)
	manager, err := db.OpenLocalSwitchDBManager(web.dataFolder, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	web.localDbManager = manager
	writeOwner(t, web, localDbOwner{Host: "other", PID: 1, Started: time.Now()})
	web.Stop()
	if owner, ok := web.readLocalDbOwner(); !ok || owner.Host != "other" {
		t.Fatalf("the owner of another copy stays: %+v", owner)
	}
}
