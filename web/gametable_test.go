package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

func TestLibraryShowsTheGamesAsATable(t *testing.T) {
	web := newTestWeb(t)
	web.embedFS = os.DirFS("..")
	web.state.set(testDatabases(t))
	web.HandleIndex()

	// the covers, as the browser shows them unless it says otherwise: the table is not on the page
	recorder := httptest.NewRecorder()
	web.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/index.html?sort_by=size&sort_order=desc", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("library page: %v", recorder.Code)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, `data-view="table"`) || !strings.Contains(body, `class="game-grid" data-view-elsewhere="table"`) ||
		strings.Contains(body, `data-game-table`) || strings.Contains(body, `data-table-toggle=`) {
		t.Error("the covers come without the table")
	}

	// the table, as the cookie of the browser says
	request := httptest.NewRequest(http.MethodGet, "/index.html?sort_by=size&sort_order=desc", nil)
	request.AddCookie(&http.Cookie{Name: viewCookie, Value: "table"})
	recorder = httptest.NewRecorder()
	web.router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("library page: %v", recorder.Code)
	}
	body = recorder.Body.String()
	if strings.Contains(body, `class="game-grid"`) || !strings.Contains(body, `data-view-elsewhere="cards"`) {
		t.Error("the table comes without the covers")
	}
	for _, want := range []string{
		`data-view="table"`, `data-game-table hidden`, `data-table-column="release"`,
		`data-table-column="check"`, `data-href="/title/0100000000010000.html"`, `data-col="check"`,
		`aria-sort="descending"`, `sort_by=size&amp;sort_order=asc`, `<option value="check"`,
		`data-table-toggle="0100000000010000"`, `data-part-of="0100000000010000" hidden`, `kind-game`, `kind-dlc`,
		`data-table-expand-all hidden`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the table misses %q", want)
		}
	}
	if _, ok := allowedSortBy["check"]; !ok {
		t.Error("the file check is a sort order")
	}
}

func TestTablePartsOfAGame(t *testing.T) {
	file := func(name string, id string, version int, size int64) db.SwitchFileInfo {
		return db.SwitchFileInfo{
			ExtendedInfo: db.ExtendedFileInfo{FileName: name, BaseFolder: "games", Size: size},
			Metadata:     &switchfs.ContentMetaAttributes{TitleId: id, Version: version},
		}
	}
	local := &db.SwitchGameFiles{
		File:      file("game.nsp", "0100000000010000", 0, 4000),
		BaseExist: true,
		Updates:   map[int]db.SwitchFileInfo{131072: file("update.nsz", "0100000000010800", 131072, 300), 65536: file("game.nsp", "0100000000010800", 65536, 4000)},
		Dlc:       map[string]db.SwitchFileInfo{"0100000000011002": file("b.nsp", "0100000000011002", 0, 20), "0100000000011001": file("a.nsp", "0100000000011001", 0, 10)},
	}
	title := &db.SwitchTitle{Dlc: map[string]db.TitleAttributes{
		"0100000000011001": {Name: "Zeta pack", Region: "JP"},
		"0100000000011002": {Name: "Alpha pack"},
	}}
	item := &TitleItem{Id: "0100000000010000", Name: "Racing Party", Region: "US"}
	parts := tableParts(nil, title, local, item, &fileChecks{}, "en")
	item.Parts = parts

	kinds := []string{}
	for _, part := range parts {
		kinds = append(kinds, part.Kind+":"+part.Name+":"+part.Version)
	}
	want := []string{"game:Racing Party:", "update::v65536", "update::v131072", "dlc:Alpha pack:v0", "dlc:Zeta pack:v0"}
	if strings.Join(kinds, ",") != strings.Join(want, ",") {
		t.Fatalf("the game, its updates from the oldest and its DLC by name: %v", kinds)
	}
	if !parts[1].SameFile || parts[1].Size != 0 || parts[2].SameFile || parts[2].Size != 300 || parts[0].Size != 4000 {
		t.Errorf("a title in the file of the game takes no size of its own: %+v", parts[:3])
	}
	if parts[4].Region != "JP" || parts[3].Region != "US" || !item.MixedRegions() {
		t.Errorf("a DLC of another region: %+v", parts[3:])
	}
	if parts[2].Check != CHECK_UNCHECKED || parts[2].Format != "NSZ" {
		t.Errorf("a file not checked: %+v", parts[2])
	}
}

// Missing ones and the Wishlist have the table too (#263), with the columns of games one does not
// have, the heart at the start of each row and the columns chosen kept apart from the Library's.
func TestMissingAndWishlistShowTheGamesAsATable(t *testing.T) {
	web := ownedLibrary(t)
	switchDB, _ := web.state.get()
	runner2 := switchDB.TitlesMap["0100000000020"]
	runner2.Attributes.Size = 3 << 30
	runner2.Updates = map[int]string{65536: "2022-03-01", 131072: "2022-06-01"}
	switchDB.TitlesMap["0100000000030"].Attributes.ReleaseDate = dateNumber(time.Now().AddDate(0, 1, 0))
	web.wishes().Set("0100000000020000", true)
	web.HandleMissing()
	get := func(path string, table bool) string {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		if table {
			request.AddCookie(&http.Cookie{Name: viewCookie, Value: "table"})
		}
		recorder := httptest.NewRecorder()
		web.router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, recorder.Code)
		}
		return recorder.Body.String()
	}

	if body := get("/missing.html", false); !strings.Contains(body, `data-view="table"`) ||
		!strings.Contains(body, `class="game-grid" data-view-elsewhere="table"`) || strings.Contains(body, `data-game-table`) {
		t.Error("the covers come without the table, and the button of the table")
	}

	body := get("/missing.html?sort_by=release_date&sort_order=desc", true)
	if strings.Contains(body, `class="game-grid"`) || strings.Contains(body, `data-col="check"`) || strings.Contains(body, `data-col="added"`) {
		t.Error("the table comes alone, without the columns of files nor the date wished")
	}
	for _, want := range []string{
		`data-game-table data-columns-key="slm-table-columns-missing" hidden data-view-elsewhere="cards"`,
		`data-table-column="kind"`, `data-href="/title/0100000000020000.html"`,
		`class="game-table-wish editor-only is-wished" data-wish="0100000000020000" data-wished="true"`,
		`data-wish="0100000000030000" data-wished="false"`,
		`v131072`, `3.0 GB`, `Comes out on`, `aria-sort="descending"`, `sort_by=release_date&amp;sort_order=asc`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the table of Missing ones misses %q", want)
		}
	}

	body = get("/missing.html?status=wanted", true)
	for _, want := range []string{`data-columns-key="slm-table-columns-wishlist"`, `data-table-column="added"`, `<td data-col="added">`} {
		if !strings.Contains(body, want) {
			t.Errorf("the table of the Wishlist misses %q", want)
		}
	}
	if strings.Contains(body, "Quiet Puzzle") {
		t.Error("the Wishlist lists only the games wished")
	}
}
