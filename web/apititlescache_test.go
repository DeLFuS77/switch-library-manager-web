package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// /api/titles is encoded once for the library as it is, and again when the library changes.
func TestApiTitlesFollowTheLibrary(t *testing.T) {
	web := newTestWeb(t)
	web.HandleApi()
	titles := func() map[string]ApiTitleItem {
		recorder := httptest.NewRecorder()
		web.router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/titles", nil))
		if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("api: %d %s", recorder.Code, recorder.Header().Get("Content-Type"))
		}
		items := map[string]ApiTitleItem{}
		if err := json.Unmarshal(recorder.Body.Bytes(), &items); err != nil {
			t.Fatal(err)
		}
		return items
	}
	web.state.set(largeDatabases(10, 20))
	if items := titles(); len(items) != 10 {
		t.Fatalf("%d titles", len(items))
	}
	first := web.apiTitlesJSON()
	if second := web.apiTitlesJSON(); &first[0] != &second[0] {
		t.Fatal("the answer is encoded once")
	}
	web.state.set(largeDatabases(12, 20))
	if items := titles(); len(items) != 12 {
		t.Fatalf("%d titles after the library changed", len(items))
	}
}
