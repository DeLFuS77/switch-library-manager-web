package db

import (
	"errors"
	"fmt"

	"github.com/dtrunk90/switch-library-manager-web/internal/testnsp"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTitleIDPrefixValidationAndGrouping(t *testing.T) {
	tests := []struct {
		id      string
		prefix  string
		wantErr bool
	}{
		{id: "0100000000010000", prefix: "0100000000010"},
		{id: "0100000000010800", prefix: "0100000000010"},
		{id: "0100000000011001", prefix: "0100000000010"},
		{id: "0100000000012101", prefix: "0100000000011"},
		{id: "01006F8002326000", prefix: "01006f8002326"},
		{id: "01006F8002327001", prefix: "01006f8002326"},
		{id: "01006F8002328000", prefix: "01006f8002328"},
		{id: "short", wantErr: true},
		{id: "010000000001000g", wantErr: true},
		{id: "0100000000010001", wantErr: true},
	}
	for _, tt := range tests {
		got, err := titleIDPrefix(tt.id)
		if tt.wantErr {
			if err == nil {
				t.Errorf("titleIDPrefix(%q) accepted invalid ID", tt.id)
			}
		} else if err != nil || got != tt.prefix {
			t.Errorf("titleIDPrefix(%q) = %q, %v; want %q", tt.id, got, err, tt.prefix)
		}
	}
}

func TestCreateSwitchTitleDBKeepsNeighbouringBaseGamesApart(t *testing.T) {
	titles := `{
		"01006F8002326000": {"id": "01006F8002326000", "name": "Game A"},
		"01006F8002327001": {"id": "01006F8002327001", "name": "Game A DLC"},
		"01006F8002328000": {"id": "01006F8002328000", "name": "Game B"},
		"01006F8002326800": {"id": "01006F8002326800"},
		"not-a-title-id":   {"id": "not-a-title-id"}
	}`
	versions := `{"01006f8002326000": {"65536": "2020-01-01"}}`

	result, err := CreateSwitchTitleDB(strings.NewReader(titles), strings.NewReader(versions))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.TitlesMap) != 2 {
		t.Fatalf("expected 2 title groups, got %d: %v", len(result.TitlesMap), result.TitlesMap)
	}
	gameA, gameB := result.TitlesMap["01006f8002326"], result.TitlesMap["01006f8002328"]
	if gameA == nil || gameA.Attributes.Name != "Game A" || gameB == nil || gameB.Attributes.Name != "Game B" {
		t.Fatalf("base games grouped incorrectly: A=%v B=%v", gameA, gameB)
	}
	if _, ok := gameA.Dlc["01006f8002327001"]; !ok || len(gameB.Dlc) != 0 {
		t.Fatalf("DLC assigned to the wrong game: A=%v B=%v", gameA.Dlc, gameB.Dlc)
	}
	if gameA.Updates[65536] != "2020-01-01" {
		t.Fatalf("updates not attached: %v", gameA.Updates)
	}
}

func jsonServer(t *testing.T, status int, body string, etag string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if etag != "" && r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if etag != "" {
			w.Header().Set("Etag", etag)
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

func readAll(t *testing.T, file *os.File) string {
	t.Helper()
	defer file.Close()
	data, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestLoadAndUpdateFileFallsBackToMirror(t *testing.T) {
	broken := jsonServer(t, http.StatusServiceUnavailable, "", "")
	invalid := jsonServer(t, http.StatusOK, "<html>challenge</html>", "")
	mirror := jsonServer(t, http.StatusOK, `{"a": 1}`, `"v2"`)
	path := filepath.Join(t.TempDir(), "titles.json")

	file, etag, err := LoadAndUpdateFile([]string{broken.URL, invalid.URL, mirror.URL}, path, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, file); got != `{"a": 1}` || etag != `"v2"` {
		t.Fatalf("unexpected result: %q etag=%q", got, etag)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temporary file left behind")
	}
}

func TestLoadAndUpdateFileUsesLocalCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "titles.json")
	if err := os.WriteFile(path, []byte(`{"local": true}`), 0644); err != nil {
		t.Fatal(err)
	}

	notModified := jsonServer(t, http.StatusOK, `{"remote": true}`, `"v1"`)
	file, etag, err := LoadAndUpdateFile([]string{notModified.URL}, path, `"v1"`)
	if err != nil || readAll(t, file) != `{"local": true}` || etag != `"v1"` {
		t.Fatalf("not modified response should keep the local file: err=%v etag=%q", err, etag)
	}

	invalid := jsonServer(t, http.StatusOK, "not json", "")
	file, _, err = LoadAndUpdateFile([]string{invalid.URL}, path, "")
	if err != nil || readAll(t, file) != `{"local": true}` {
		t.Fatalf("invalid download should keep the local file: err=%v", err)
	}
}

func TestLoadAndUpdateFileFailsWithoutAnyCopy(t *testing.T) {
	broken := jsonServer(t, http.StatusServiceUnavailable, "", "")
	path := filepath.Join(t.TempDir(), "titles.json")

	if _, _, err := LoadAndUpdateFile([]string{broken.URL}, path, ""); err == nil {
		t.Fatal("expected an error without remote or local file")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("an empty file must not be created")
	}
}

func TestDownloadFileCachesAndNeverLeavesEmptyFiles(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Write([]byte("image"))
	}))
	defer server.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "icon.jpg")

	for i := 0; i < 2; i++ {
		if err := DownloadFile(server.URL, path); err != nil {
			t.Fatal(err)
		}
	}
	if requests != 1 {
		t.Fatalf("existing image downloaded again (%d requests)", requests)
	}

	broken := jsonServer(t, http.StatusNotFound, "", "")
	missing := filepath.Join(dir, "missing.jpg")
	if err := DownloadFile(broken.URL, missing); err == nil {
		t.Fatal("expected download error")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("failed download left a file behind")
	}
}

func TestScanWithFilenameFallback(t *testing.T) {
	romDir := t.TempDir()
	files := []string{
		"Game [0100000000010000][v0].nsp",
		"Game Update [0100000000010800][v65536].nsp",
		"Game DLC [0100000000011001][v0].nsp",
		"Other [01006F8002328000][v0].xci",
		"readme.cue",
		"a",
		"._Game [0100000000010000][v0].nsp",
		// files that are never games are not reported
		"cover.jpg",
		"notes.TXT",
	}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(romDir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	manager, err := NewLocalSwitchDBManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	// no titles database and no keys: classification is based on file names only
	// a folder that cannot be reached fails the scan: scanned as empty, its games would
	// count as deleted
	if _, err := manager.CreateLocalSwitchFilesDB(nil, t.TempDir(), []string{romDir, filepath.Join(romDir, "missing")}, nil, true, true); err == nil {
		t.Fatal("a missing library folder fails the scan")
	}
	localDB, err := manager.CreateLocalSwitchFilesDB(nil, t.TempDir(), []string{romDir}, nil, true, true)
	if err != nil {
		t.Fatal(err)
	}

	game := localDB.TitlesMap["0100000000010"]
	if game == nil || !game.BaseExist || game.LatestUpdate != 65536 || len(game.Dlc) != 1 {
		t.Fatalf("game not classified correctly: %#v", game)
	}
	if other := localDB.TitlesMap["01006f8002328"]; other == nil || !other.BaseExist {
		t.Fatalf("second game missing: %v", localDB.TitlesMap)
	}
	if len(localDB.Skipped) != 2 {
		t.Fatalf("expected readme.cue and \"a\" to be skipped, not the images and notes, got %v", localDB.Skipped)
	}
}

func TestLocalDBManagerRebuildsOldSchemaCache(t *testing.T) {
	dataDir := t.TempDir()
	manager, err := NewLocalSwitchDBManager(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	stale := map[string]*SwitchGameFiles{"010000000001": {BaseExist: true}}
	if err := manager.db.AddEntry(DB_TABLE_LOCAL_LIBRARY, "titles", stale); err != nil {
		t.Fatal(err)
	}
	// simulate a cache written by a version without schema tracking
	if err := manager.db.SetInternalValue(DB_KEY_LIBRARY_SCHEMA, ""); err != nil {
		t.Fatal(err)
	}
	manager.Close()

	manager, err = NewLocalSwitchDBManager(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	titles := map[string]*SwitchGameFiles{}
	if err := manager.db.GetEntry(DB_TABLE_LOCAL_LIBRARY, "titles", &titles); err != nil {
		t.Fatal(err)
	}
	if len(titles) != 0 {
		t.Fatalf("stale cache was not cleared: %v", titles)
	}
	if got := manager.db.GetInternalValue(DB_KEY_LIBRARY_SCHEMA); got != LIBRARY_SCHEMA_VERSION {
		t.Fatalf("schema version = %q", got)
	}
}

func TestReadErrorTextExplainsMissingKeys(t *testing.T) {
	missing := readErrorText("NSP", fmt.Errorf("reading: %w", &switchfs.MissingKeyError{KeyName: "key_area_key_application_15"}))
	if !strings.Contains(missing, "key_area_key_application_15") || !strings.Contains(missing, "newer firmware") {
		t.Fatalf("missing key hint not shown: %q", missing)
	}
	if other := readErrorText("XCI", errors.New("broken")); other != "failed to read XCI [reason: broken]" {
		t.Fatalf("unexpected text: %q", other)
	}
}

// A cache with files but no recognized titles used to scan every file twice.
func TestScanDoesNotDuplicateCachedFiles(t *testing.T) {
	romDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(romDir, "unknown.nsp"), []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	manager, err := NewLocalSwitchDBManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	for i := 0; i < 3; i++ {
		localDB, err := manager.CreateLocalSwitchFilesDB(nil, t.TempDir(), []string{romDir}, nil, true, false)
		if err != nil {
			t.Fatal(err)
		}
		if localDB.NumFiles != 1 || len(localDB.Skipped) != 1 {
			t.Fatalf("run %d: %d files, %d skipped", i, localDB.NumFiles, len(localDB.Skipped))
		}
	}
}

func TestKeysChanged(t *testing.T) {
	dataDir := t.TempDir()
	manager, err := NewLocalSwitchDBManager(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	// no keys before and now: nothing to rescan
	changedWithoutKeys := manager.KeysChanged("")
	// keys were added (e.g. prod.keys copied into the data folder)
	changedWithKeys := manager.KeysChanged("abc")
	manager.Close()
	if changedWithoutKeys || !changedWithKeys {
		t.Fatalf("without keys changed=%v, with keys changed=%v", changedWithoutKeys, changedWithKeys)
	}

	// the fingerprint survives a restart
	manager, err = NewLocalSwitchDBManager(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if manager.KeysChanged("abc") {
		t.Fatal("fingerprint was not persisted")
	}
}

func init() {
	// keep the retries of failed downloads fast in tests
	RetryDelay = time.Millisecond
}

func TestLoadAndUpdateRetriesTemporaryFailures(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.Write([]byte(`{"ok": true}`))
	}))
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "titles.json")

	result, err := LoadAndUpdate([]string{server.URL}, path, "")
	if err != nil || !result.Updated || readAll(t, result.File) != `{"ok": true}` || calls != 3 {
		t.Fatalf("expected success on the third attempt: err=%v calls=%v", err, calls)
	}
}

func TestLoadAndUpdateDoesNotRetryPermanentFailures(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)

	if _, err := LoadAndUpdate([]string{server.URL}, filepath.Join(t.TempDir(), "titles.json"), ""); err == nil || calls != 1 {
		t.Fatalf("a 404 must not be retried: err=%v calls=%v", err, calls)
	}
}

// Only http and https addresses are downloaded, also when settings.json was changed by hand.
func TestOnlyWebAddressesAreDownloaded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "titles.json")
	for _, address := range []string{"file:///etc/passwd", "ftp://server/titles.json", "https://", "http:///titles.json", "https://host/titles json"} {
		if _, err := LoadAndUpdate([]string{address}, path, ""); err == nil {
			t.Errorf("%q was downloaded", address)
		}
		if _, err := FetchSmall(address, 100); !errors.Is(err, errNotHttpUrl) {
			t.Errorf("%q was fetched: %v", address, err)
		}
	}
}

func TestLoadAndUpdateRejectsTruncatedDownloads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "titles.json")
	if err := os.WriteFile(path, []byte(`{"local": true}`), 0644); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// announces more than it sends, like a dropped connection
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte(`{"partial": `))
	}))
	t.Cleanup(server.Close)

	result, err := LoadAndUpdate([]string{server.URL}, path, "")
	if err != nil || result.Updated || readAll(t, result.File) != `{"local": true}` {
		t.Fatalf("a truncated download must keep the local copy: err=%v updated=%v", err, result.Updated)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temporary file left behind")
	}
}

func TestLoadAndUpdateReportsUnchangedFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "titles.json")
	server := jsonServer(t, http.StatusOK, `{"a": 1}`, `"v1"`)

	first, err := LoadAndUpdate([]string{server.URL}, path, "")
	if err != nil || !first.Updated || first.Etag != `"v1"` {
		t.Fatalf("first download: err=%v %+v", err, first)
	}
	first.File.Close()

	second, err := LoadAndUpdate([]string{server.URL}, path, first.Etag)
	if err != nil || second.Updated || readAll(t, second.File) != `{"a": 1}` {
		t.Fatalf("an unchanged file must be reported as not updated: err=%v %+v", err, second)
	}
}

func TestValidateJsonObjectFile(t *testing.T) {
	cases := map[string]bool{
		`{"a": {"b": [1, 2, {"c": null}]}}`: true,
		`{}`:                                false,
		`[1, 2]`:                            false,
		`{"a": 1`:                           false,
		`{"a": 1} trailing`:                 false,
		`<html>challenge</html>`:            false,
	}
	for content, valid := range cases {
		path := filepath.Join(t.TempDir(), "file.json")
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
		if err := validateJsonObjectFile(path); (err == nil) != valid {
			t.Errorf("%q: valid=%v, err=%v", content, valid, err)
		}
	}
}

func TestFileWithoutContentMetadataIsReported(t *testing.T) {
	keysDir := t.TempDir()
	os.WriteFile(filepath.Join(keysDir, "prod.keys"), []byte("header_key = 000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f\n"), 0o600)
	if _, err := settings.InitSwitchKeys(keysDir); err != nil {
		t.Fatal(err)
	}
	defer settings.InitSwitchKeys(t.TempDir())

	folder := t.TempDir()
	// a valid PFS0 without any NCA
	empty := []byte("PFS0\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00")
	os.WriteFile(filepath.Join(folder, "Empty [0100000000010000][v0].nsp"), empty, 0o644)

	manager, err := NewLocalSwitchDBManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	localDB, err := manager.CreateLocalSwitchFilesDB(nil, t.TempDir(), []string{folder}, nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(localDB.TitlesMap) != 1 || len(localDB.Skipped) != 1 {
		t.Fatalf("the file must be identified by its name and reported: %v titles, %v issues", len(localDB.TitlesMap), len(localDB.Skipped))
	}
	for _, skipped := range localDB.Skipped {
		if skipped.ReasonCode != REASON_FILENAME_FALLBACK || !strings.Contains(skipped.ReasonText, "no content metadata") {
			t.Fatalf("reason: %+v", skipped)
		}
	}
}

// A DLC whose index is 0x800 ends with 800 like an update, but its group digit tells it is
// a DLC of the game below.
func TestDlcWithIndex800IsNoUpdate(t *testing.T) {
	if kind, _ := ContentKind("0100000000011800"); kind != KIND_DLC {
		t.Fatalf("kind %s", kind)
	}
	if prefix, _ := titleIDPrefix("0100000000011800"); prefix != "0100000000010" {
		t.Fatalf("prefix %s", prefix)
	}
	if kind, _ := ContentKind("0100000000010800"); kind != KIND_UPDATE {
		t.Fatalf("an update: %s", kind)
	}
	// the metadata of the file names the kind exactly
	if kind, _ := metadataKind(&switchfs.ContentMetaAttributes{TitleId: "0100000000011800", Type: "DLC"}); kind != KIND_DLC {
		t.Fatalf("from metadata: %s", kind)
	}
}

// When a newer version of a DLC is found after an older one, the older one is listed as an
// old file, like an old update, instead of vanishing from the library.
func TestOlderDlcIsListedAsOld(t *testing.T) {
	romDir := t.TempDir()
	for _, name := range []string{"Game [0100000000010000][v0].nsp", "Game DLC [0100000000011001][v0].nsp", "Game DLC [0100000000011001][v65536].nsp"} {
		os.WriteFile(filepath.Join(romDir, name), []byte("x"), 0644)
	}
	manager, err := NewLocalSwitchDBManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	localDB, err := manager.CreateLocalSwitchFilesDB(nil, t.TempDir(), []string{romDir}, nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if dlc := localDB.TitlesMap["0100000000010"].Dlc["0100000000011001"]; dlc.Metadata == nil || dlc.Metadata.Version != 65536 {
		t.Fatalf("the newer DLC is kept: %+v", dlc)
	}
	found := false
	for file, skipped := range localDB.Skipped {
		found = found || file.FileName == "Game DLC [0100000000011001][v0].nsp" && skipped.ReasonCode == REASON_OLD_UPDATE
	}
	if !found {
		t.Fatalf("the older DLC is listed: %v", localDB.Skipped)
	}
}

// The copy of a duplicate kept is the one chosen in the settings; the other is the duplicate.
func TestScanKeepsTheChosenCopyOfADuplicate(t *testing.T) {
	romDir := t.TempDir()
	for name, size := range map[string]int{"Game [0100000000010000][v0].xci": 30, "Game [0100000000010000][v0].nsz": 20} {
		if err := os.WriteFile(filepath.Join(romDir, name), make([]byte, size), 0644); err != nil {
			t.Fatal(err)
		}
	}
	manager, err := NewLocalSwitchDBManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for keep, kept := range map[string]string{settings.KEEP_NSP: ".nsz", settings.KEEP_XCI: ".xci", settings.KEEP_AUTO: ".nsz"} {
		dataFolder := t.TempDir()
		settings.UpdateSettings(dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.KeepDuplicate = keep })
		localDB, err := manager.CreateLocalSwitchFilesDB(nil, dataFolder, []string{romDir}, nil, true, true)
		if err != nil {
			t.Fatal(err)
		}
		game := localDB.TitlesMap["0100000000010"]
		if game == nil || filepath.Ext(game.File.ExtendedInfo.FileName) != kept {
			t.Fatalf("%q keeps the %s: %#v", keep, kept, game)
		}
		// with keys loaded by other tests, both are also identified by their names only
		duplicates := 0
		for file, reason := range localDB.Skipped {
			if reason.ReasonCode == REASON_DUPLICATE {
				duplicates++
				if filepath.Ext(file.FileName) == kept {
					t.Fatalf("%q: the copy kept is not the duplicate: %v", keep, file)
				}
			}
		}
		if duplicates != 1 {
			t.Fatalf("%q: the other copy is the duplicate: %v", keep, localDB.Skipped)
		}
	}
}

func TestPreferDuplicate(t *testing.T) {
	xcz := ExtendedFileInfo{FileName: "Collection.xcz", Size: 900}
	nsz := ExtendedFileInfo{FileName: "Game.nsz", Size: 100}
	nsp := ExtendedFileInfo{FileName: "Game.nsp", Size: 300}
	cases := []struct {
		keep        string
		found       ExtendedFileInfo
		foundTitles int
		file        ExtendedFileInfo
		fileTitles  int
		want        bool
	}{
		{settings.KEEP_FIRST_FOUND, nsp, 1, nsz, 1, false},
		{settings.KEEP_NSP, xcz, 8, nsz, 1, true},
		{settings.KEEP_NSP, nsz, 1, xcz, 8, false},
		{settings.KEEP_XCI, nsz, 1, xcz, 8, true},
		{settings.KEEP_XCI, xcz, 8, nsz, 1, false},
		// a file with several titles stays anyway: the separate copy is the duplicate
		{settings.KEEP_AUTO, nsz, 1, xcz, 8, true},
		{settings.KEEP_AUTO, xcz, 8, nsz, 1, false},
		// otherwise the smaller file
		{settings.KEEP_AUTO, nsp, 1, nsz, 1, true},
		{settings.KEEP_AUTO, nsz, 1, nsp, 1, false},
	}
	for _, c := range cases {
		if got := PreferDuplicate(c.keep, c.found, c.foundTitles, c.file, c.fileTitles); got != c.want {
			t.Errorf("%q %s over %s: %v", c.keep, c.file.FileName, c.found.FileName, got)
		}
	}
}

// A copy chosen in Issues wins over the choice of the settings.
func TestScanKeepsTheCopyChosenOneByOne(t *testing.T) {
	romDir := t.TempDir()
	for name, size := range map[string]int{"Game [0100000000010000][v0].xci": 30, "Game [0100000000010000][v0].nsz": 20} {
		if err := os.WriteFile(filepath.Join(romDir, name), make([]byte, size), 0644); err != nil {
			t.Fatal(err)
		}
	}
	manager, err := NewLocalSwitchDBManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	dataFolder := t.TempDir()
	settings.UpdateSettings(dataFolder, func(s *settings.AppSettings) {
		s.OrganizeOptions.KeepDuplicate = settings.KEEP_XCI
		s.OrganizeOptions.KeepFiles = []string{filepath.Join(romDir, "Game [0100000000010000][v0].nsz")}
	})
	localDB, err := manager.CreateLocalSwitchFilesDB(nil, dataFolder, []string{romDir}, nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if game := localDB.TitlesMap["0100000000010"]; game == nil || filepath.Ext(game.File.ExtendedInfo.FileName) != ".nsz" {
		t.Fatalf("the copy chosen is kept: %#v", game)
	}
}

// silentServer takes each request and closes the connection without an answer, as a server
// that cannot be reached; calls counts the requests.
func silentServer(t *testing.T, calls *atomic.Int64) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if connection, _, err := w.(http.Hijacker).Hijack(); err == nil {
			connection.Close()
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// With no answer from the first server, the mirror is tried once, and the saved copy is used
// with a failure that tells there was no connection.
func TestLoadAndUpdateWithNoConnection(t *testing.T) {
	var first, mirror atomic.Int64
	urls := []string{silentServer(t, &first).URL, silentServer(t, &mirror).URL}
	path := filepath.Join(t.TempDir(), "titles.json")
	if err := os.WriteFile(path, []byte(`{"saved": true}`), 0644); err != nil {
		t.Fatal(err)
	}

	result, err := LoadAndUpdate(urls, path, `"v1"`)
	if err != nil || result.Updated || !errors.Is(result.Failure, ErrNoConnection) || result.Etag != `"v1"` {
		t.Fatalf("the saved copy with no connection: err=%v %+v", err, result)
	}
	if readAll(t, result.File) != `{"saved": true}` {
		t.Fatal("not the saved copy")
	}
	if first.Load() != int64(downloadAttempts) || mirror.Load() != 1 {
		t.Fatalf("the first server is retried, the mirror tried once: %v and %v requests", first.Load(), mirror.Load())
	}

	// without a saved copy, the error tells it too
	if _, err := LoadAndUpdate(urls, filepath.Join(t.TempDir(), "titles.json"), ""); !errors.Is(err, ErrNoConnection) {
		t.Fatalf("no copy and no connection: %v", err)
	}
}

// A server that answers, even with an error, means there is a connection.
func TestLoadAndUpdateWithAServerThatAnswers(t *testing.T) {
	var first, mirror atomic.Int64
	answering := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirror.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(answering.Close)
	path := filepath.Join(t.TempDir(), "titles.json")
	if err := os.WriteFile(path, []byte(`{"saved": true}`), 0644); err != nil {
		t.Fatal(err)
	}

	result, err := LoadAndUpdate([]string{silentServer(t, &first).URL, answering.URL}, path, "")
	if err != nil || result.Failure == nil || errors.Is(result.Failure, ErrNoConnection) {
		t.Fatalf("a failure that is not for lack of connection: err=%v %+v", err, result)
	}
	result.File.Close()
	if mirror.Load() != 1 {
		t.Fatalf("after a server with no answer, the mirror is tried once: %v requests", mirror.Load())
	}

	// a file that is up to date is no failure
	unchanged := jsonServer(t, http.StatusOK, `{"a": 1}`, `"v1"`)
	result, err = LoadAndUpdate([]string{unchanged.URL}, path, `"v1"`)
	if err != nil || result.Failure != nil {
		t.Fatalf("not modified: err=%v %+v", err, result)
	}
	result.File.Close()
}

// A copy that could be read takes the place of one identified by its name only, found first or
// not: a damaged copy no longer keeps the sound one out of the library.
func TestSoundCopyIsKeptInsteadOfAnUnreadableOne(t *testing.T) {
	keysDir := t.TempDir()
	if err := testnsp.WriteKeys(keysDir); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.InitSwitchKeys(keysDir); err != nil {
		t.Fatal(err)
	}
	defer settings.InitSwitchKeys(t.TempDir())

	for _, names := range [][2]string{{"a.nsp", "b.nsp"}, {"b.nsp", "a.nsp"}} {
		broken, sound := names[0], names[1]
		folder := t.TempDir()
		// a valid PFS0 without any NCA, named as the game: identified by its name only
		os.WriteFile(filepath.Join(folder, "Game [0100000000010000][v0] "+broken), []byte("PFS0\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"), 0o644)
		if _, err := testnsp.WriteMultiTitleNsp(filepath.Join(folder, "Game [0100000000010000][v0] "+sound), []testnsp.Title{
			{Id: 0x0100000000010000, Type: switchfs.ContentMetaType_Application, Content: "the game "},
		}); err != nil {
			t.Fatal(err)
		}

		manager, err := NewLocalSwitchDBManager(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		localDB, err := manager.CreateLocalSwitchFilesDB(nil, t.TempDir(), []string{folder}, nil, true, true)
		manager.Close()
		if err != nil {
			t.Fatal(err)
		}
		game := localDB.TitlesMap["0100000000010"]
		if game == nil || !strings.HasSuffix(game.File.ExtendedInfo.FileName, sound) {
			t.Fatalf("the copy that could be read is the game (%s first): %+v", broken, game)
		}
	}
}

// A copy the check vouched for whole is kept instead of one it could check only partly, found
// first or not, unless the settings ask for a kind of file.
func TestCopyCheckedWholeIsKept(t *testing.T) {
	keysDir := t.TempDir()
	if err := testnsp.WriteKeys(keysDir); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.InitSwitchKeys(keysDir); err != nil {
		t.Fatal(err)
	}
	defer settings.InitSwitchKeys(t.TempDir())

	for _, names := range [][2]string{{"a.nsp", "b.nsp"}, {"b.nsp", "a.nsp"}} {
		partly, whole := names[0], names[1]
		folder := t.TempDir()
		for _, name := range names {
			if _, err := testnsp.WriteMultiTitleNsp(filepath.Join(folder, "Game [0100000000010000][v0] "+name), []testnsp.Title{
				{Id: 0x0100000000010000, Type: switchfs.ContentMetaType_Application, Content: "the game " + name},
			}); err != nil {
				t.Fatal(err)
			}
		}
		manager, err := NewLocalSwitchDBManager(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		manager.CheckedPartly = func(path string) bool { return strings.HasSuffix(path, partly) }
		// the app chooses the copy, as by default
		dataFolder := t.TempDir()
		settings.ReloadSettings(dataFolder)
		settings.UpdateSettings(dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.KeepDuplicate = settings.KEEP_AUTO })
		localDB, err := manager.CreateLocalSwitchFilesDB(nil, dataFolder, []string{folder}, nil, true, true)
		manager.Close()
		if err != nil {
			t.Fatal(err)
		}
		if game := localDB.TitlesMap["0100000000010"]; game == nil || !strings.HasSuffix(game.File.ExtendedInfo.FileName, whole) {
			t.Fatalf("the copy checked whole is the game (%s checked partly): %+v", partly, game)
		}
	}
}

// With the app choosing, a copy checked whole and signed is kept instead of a modified one, found
// first or not and larger or not; one nothing is known of is not, and a kind of file asked in the
// settings, or the first one found, stands (#274).
func TestOriginalIsKeptOverAModifiedCopy(t *testing.T) {
	const small, large = "Game [0100000000010000][v0] a.nsp", "Game [0100000000010000][v0] b.nsp"
	for _, c := range []struct {
		keep, original, modified, want string
	}{
		{settings.KEEP_AUTO, large, small, large},
		{settings.KEEP_AUTO, small, large, small},
		{settings.KEEP_AUTO, "", small, small},
		{settings.KEEP_AUTO, large, "", small},
		{settings.KEEP_FIRST_FOUND, large, small, small},
		{settings.KEEP_NSP, large, small, small},
	} {
		folder := t.TempDir()
		for name, size := range map[string]int{small: 20, large: 30} {
			if err := os.WriteFile(filepath.Join(folder, name), make([]byte, size), 0644); err != nil {
				t.Fatal(err)
			}
		}
		manager, err := NewLocalSwitchDBManager(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		manager.CheckedSignatures = func(path string) (original bool, modified bool) {
			return filepath.Base(path) == c.original, filepath.Base(path) == c.modified
		}
		dataFolder := t.TempDir()
		settings.UpdateSettings(dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.KeepDuplicate = c.keep })
		localDB, err := manager.CreateLocalSwitchFilesDB(nil, dataFolder, []string{folder}, nil, true, true)
		manager.Close()
		if err != nil {
			t.Fatal(err)
		}
		if game := localDB.TitlesMap["0100000000010"]; game == nil || game.File.ExtendedInfo.FileName != c.want {
			t.Errorf("%+v: %+v", c, game)
		}
	}
}

// The games of the Switch 2 alone have title IDs from 04.
func TestSwitch2TitleIds(t *testing.T) {
	for id, want := range map[string]bool{
		"0400C3F00006E000": true,
		"0400c3f00006e":    true,
		"0400C3F00006F001": true,
		"0100152000022000": false,
		"":                 false,
	} {
		if got := Switch2(id); got != want {
			t.Errorf("%q: %v, want %v", id, got, want)
		}
	}
}
