package web

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The page of a game in the eShop of the region preferred first, of the region of the game in
// the database next, and the other regions in the order of Settings.
func TestEshopLinks(t *testing.T) {
	store := func(country string, language string, nsuId uint64) db.EshopStore {
		found, _ := db.NewEshopStore(country, language, nsuId)
		return found
	}
	if got := eshopUrl(store("gb", "EN", 70010000012345)); got != "https://ec.nintendo.com/GB/en/titles/70010000012345" {
		t.Fatalf("the address of a page: %s", got)
	}
	if got := eshopUrl(store("KR", "ko", 70010000028303)); got != "https://store.nintendo.co.kr/70010000028303" {
		t.Fatalf("the store of Korea: %s", got)
	}
	if got := eshopUrl(store("US", "en", 70050000039385)); got != "https://ec.nintendo.com/US/en/aocs/70050000039385" {
		t.Fatalf("the page of a DLC: %s", got)
	}
	stores := []db.EshopStore{store("DE", "de", 70010000000001), store("JP", "ja", 70010000000002), store("US", "en", 70010000000003), store("HK", "zh", 70010000000004)}
	links := eshopLinks(stores, "JP,EU", "US")
	if links.Main.Zone != "JP" || links.Main.Flag != "jp" || links.Main.Url != "https://ec.nintendo.com/JP/ja/titles/70010000000002" {
		t.Fatalf("the first region preferred: %+v", links.Main)
	}
	zones := []string{}
	for _, link := range links.Others {
		zones = append(zones, link.Zone)
	}
	if want := []string{"EU", "US", "HK"}; !equalStrings(zones, want) {
		t.Fatalf("the others: the preferred, the region of the game, the rest: %v", zones)
	}
	if europe := links.Others[0]; europe.Flag != "de" || europe.ZoneName != "Europe" {
		t.Fatalf("Europe from the store of Germany: %+v", europe)
	}
	if links := eshopLinks(stores, "KR", ""); links.Main.Zone != "EU" {
		t.Fatalf("a region preferred that does not sell it: the first that does, %+v", links.Main)
	}
	if links := eshopLinks(stores[1:2], "", "US"); links.Main.Zone != "JP" || len(links.Others) != 0 {
		t.Fatalf("one region alone: %+v", links)
	}
	if eshopLinks(nil, "EU", "US") != nil {
		t.Fatal("no page without a store")
	}
}

func equalStrings(a []string, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// The game page links to the eShop of the region preferred, with the others in a menu, and its
// DLC to their page; with both options on, the languages tell where they come from.
func TestEshopLinksOnTheGamePage(t *testing.T) {
	web := newTestWeb(t)
	web.embedFS = os.DirFS("..")
	regions, err := db.LoadRegionalTitles(strings.NewReader(`{
		"0100000000010000": {"languages": ["en", "zh-hant"], "nsuIds": {"GB.en": 70010000000001, "JP.ja": 70010000000002}},
		"0100000000011001": {"nsuIds": {"JP.ja": 70010000000003}}}`))
	if err != nil {
		t.Fatal(err)
	}
	game := &db.SwitchTitle{Attributes: db.TitleAttributes{Id: "0100000000010000", Name: "Card Quest", Region: "US", Languages: []string{"en"}},
		Dlc: map[string]db.TitleAttributes{"0100000000011001": {Id: "0100000000011001", Name: "Extra Deck"}}}
	switchDB := &db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{"0100000000010": game}, Regions: regions}
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.PreferredRegion, s.MergeRegionLanguages = "JP,EU", true })
	web.state.set(web.withLibraryTitles(switchDB, nil), nil)
	web.HandleTitle()
	response := httptest.NewRecorder()
	web.router.ServeHTTP(response, httptest.NewRequest("GET", "/title/0100000000010000.html", nil))
	page := response.Body.String()
	for _, want := range []string{`href="https://ec.nintendo.com/JP/ja/titles/70010000000002" target="_blank" rel="noopener noreferrer"`,
		`href="https://ec.nintendo.com/GB/en/titles/70010000000001"`, "fi fi-gb", `href="https://ec.nintendo.com/JP/ja/titles/70010000000003"`,
		"Traditional Chinese", "from all regions"} {
		if !strings.Contains(page, want) {
			t.Errorf("the game page has %s", want)
		}
	}
	switchDB.Regions = nil
	web.state.set(web.withLibraryTitles(switchDB, nil), nil)
	response = httptest.NewRecorder()
	web.router.ServeHTTP(response, httptest.NewRequest("GET", "/title/0100000000010000.html", nil))
	if page := response.Body.String(); strings.Contains(page, "ec.nintendo.com") || strings.Contains(page, "Traditional Chinese") || !strings.Contains(page, "from the database") {
		t.Error("without the file: no link, the languages of the database")
	}
}

// The covers of the store of a language replace the ones of the US store when they differ.
func TestCoversOfALanguage(t *testing.T) {
	title := &db.SwitchTitle{}
	title.Attributes.Id = "0100000000AB0000"
	title.Attributes.IconUrl = "https://img.example/us.jpg"
	switchDB := &db.SwitchTitlesDB{
		TitlesMap: map[string]*db.SwitchTitle{"0100000000AB0": title},
		Localized: map[string]map[string]db.LocalizedTitle{"ko": {"0100000000AB0000": {Name: "A", IconUrl: "https://img.example/ko.jpg"}}},
	}
	applyCoversOf(switchDB, "")
	if switchDB.TitlesMap["0100000000AB0"].Attributes.IconUrl != "https://img.example/us.jpg" {
		t.Fatal("without the setting the cover of the US store stays")
	}
	applyCoversOf(switchDB, "ko")
	if got := switchDB.TitlesMap["0100000000AB0"].Attributes.IconUrl; got != "https://img.example/ko.jpg" {
		t.Fatalf("the cover of Korea: %s", got)
	}
	if title.Attributes.IconUrl != "https://img.example/us.jpg" {
		t.Fatal("the title read by pages is not changed, a copy is")
	}
}
