package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestLibraryShowsTheGamesAsATable(t *testing.T) {
	web := newTestWeb(t)
	web.embedFS = os.DirFS("..")
	web.state.set(testDatabases(t))
	web.HandleIndex()

	recorder := httptest.NewRecorder()
	web.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/index.html?sort_by=size&sort_order=desc", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("library page: %v", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{
		`data-view="table"`, `data-game-table hidden`, `data-table-column="release"`,
		`data-table-column="check"`, `data-href="/title/0100000000010000.html"`, `data-col="check"`,
		`aria-sort="descending"`, `sort_by=size&amp;sort_order=asc`, `<option value="check"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the table misses %q", want)
		}
	}
	if _, ok := allowedSortBy["check"]; !ok {
		t.Error("the file check is a sort order")
	}
}
