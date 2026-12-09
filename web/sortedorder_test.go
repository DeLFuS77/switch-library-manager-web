package web

import (
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/internal/search"
)

// Each order of a list keeps only the positions of its items: the items come out in the order
// sortItems gives a copy of the list, for every order there is.
func TestSortedKeepsTheOrderOfSortItems(t *testing.T) {
	web := newTestWeb(t)
	web.state.set(largeDatabases(300, 600))
	for _, name := range []string{"library:en", "missingGames:en"} {
		build := func() []TitleItem { return web.buildLibrary("en") }
		if name == "missingGames:en" {
			build = func() []TitleItem { return web.buildMissingGames("en") }
		}
		for sortBy := range allowedSortBy {
			for _, order := range []string{"asc", "desc"} {
				filter := &TitleItemFilter{SortBy: sortBy, SortOrder: order}
				got := web.sorted(name, filter, build)

				want := append([]TitleItem(nil), web.derived(name, func() any { return build() }).([]TitleItem)...)
				for i := range want {
					want[i].sortKey = sortName(want[i].Name)
					want[i].searchKey = search.Text(want[i].Id + " " + want[i].Name + " " + want[i].OriginalName)
					want[i].searchWords = strings.Fields(want[i].searchKey)
				}
				if err := sortItems(filter, want); err != nil {
					t.Fatal(err)
				}
				if got.Len() != len(want) {
					t.Fatalf("%s %s %s: %d items, want %d", name, sortBy, order, got.Len(), len(want))
				}
				for i := range want {
					if got.At(i).Id != want[i].Id {
						t.Fatalf("%s %s %s: item %d is %s, want %s", name, sortBy, order, i, got.At(i).Id, want[i].Id)
					}
				}
			}
		}
	}
}

// The orders are made again when the library changes.
func TestSortedFollowsTheLibrary(t *testing.T) {
	web := newTestWeb(t)
	web.state.set(largeDatabases(10, 20))
	filter := &TitleItemFilter{SortBy: "name", SortOrder: "asc"}
	build := func() []TitleItem { return web.buildLibrary("en") }
	if got := web.sorted("library:en", filter, build); got.Len() != 10 {
		t.Fatalf("%d games", got.Len())
	}
	web.state.set(largeDatabases(15, 20))
	if got := web.sorted("library:en", filter, build); got.Len() != 15 {
		t.Fatalf("%d games after the library changed", got.Len())
	}
	// the cached list the other pages read keeps no keys of the search, as before
	for _, item := range web.derived("library:en", func() any { return build() }).([]TitleItem) {
		if item.searchKey != "" {
			t.Fatal("the shared list has search keys")
		}
	}
}
