package web

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
)

// The filters of genres, regions, languages, formats, file checks, folders and how the games go
// take several values at once, as the publishers do (#242): each one is cleaned, a value is added
// or taken away by its choice, and a game of any of them is kept.
func TestFiltersTakeSeveral(t *testing.T) {
	filter := defaultFilter()
	filter.Region = " us | eu|US||xx1|jp"
	filter.Format = "nsz|xci"
	filter.Check = "modified|corrupted|nothing"
	filter.Play = "none|nothing"
	filter.GameLanguage = "EN|es|klingon"
	filter.Folder = "0123456789|ABCDEF0123|bad"
	filter.Normalize()
	if filter.Region != "US|EU|JP" || filter.Format != "NSZ|XCI" || filter.Check != "modified|corrupted" || filter.Play != "none" ||
		filter.GameLanguage != "en|es" || filter.Folder != "0123456789|abcdef0123" {
		t.Fatalf("cleaned: %q %q %q %q %q %q", filter.Region, filter.Format, filter.Check, filter.Play, filter.GameLanguage, filter.Folder)
	}
	if filter.SecondaryCount() != 6 || filter.query().Get("region") != "us|eu|jp" {
		t.Fatalf("counted and kept in the address: %d %q", filter.SecondaryCount(), filter.query().Get("region"))
	}
	if !filter.Chosen("region", "eu") || filter.Chosen("region", "AU") || filter.Toggled("region", "EU") != "US|JP" || filter.Toggled("region", "AU") != "US|EU|JP|AU" {
		t.Fatalf("a choice adds or takes away its value: %q %q", filter.Toggled("region", "EU"), filter.Toggled("region", "AU"))
	}
	if !regionTakes("US|EU", "EU", nil) || regionTakes("US|EU", "JP", nil) || !regionTakes("", "JP", nil) || !regionTakes("JP", "US", []string{regionCode("JP")}) {
		t.Fatal("a game of any of the regions chosen, or with a copy of one, is kept")
	}
	if !choiceTakesAny("Action|Puzzle", []string{"Racing", "Puzzle"}) || choiceTakesAny("Action", []string{"Puzzle"}) || !choiceTakesAny("", nil) {
		t.Fatal("a game of any of the genres chosen is kept")
	}
	if query := cleanSmartQuery("region=us|eu&check=modified|corrupted&page=2"); !strings.Contains(query, "region=us%7Ceu") || !strings.Contains(query, "check=modified%7Ccorrupted") {
		t.Fatalf("a smart collection keeps every value: %q", query)
	}
	single := defaultFilter()
	single.Region = "us"
	single.Genre = "Not a genre"
	single.Normalize()
	if single.Region != "US" || single.Genre != "" {
		t.Fatalf("one value, as the links of before: %q %q", single.Region, single.Genre)
	}
	many := defaultFilter()
	for i := 0; i < maxChoices+10; i++ {
		many.Region += "A" + string(rune('A'+i%26)) + string(rune('A'+i/26)) + choiceSeparator
	}
	many.Normalize()
	if len(many.Choices("region")) != maxChoices {
		t.Fatalf("too many regions: %d", len(many.Choices("region")))
	}
}

// The missing games of two regions, with a tag for each to take it away.
func TestRegionFilterTakesSeveral(t *testing.T) {
	web := newTestWeb(t)
	web.embedFS = os.DirFS("..")
	title := func(id string, name string, region string) *db.SwitchTitle {
		return &db.SwitchTitle{Attributes: db.TitleAttributes{Id: id, Name: name, Region: region}}
	}
	web.state.set(&db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{
		"0100000000010": title("0100000000010000", "Racing Party", "US"),
		"0100000000020": title("0100000000020000", "Quiet Puzzle", "JP"),
		"0100000000030": title("0100000000030000", "Puzzle Duo", "EU"),
	}}, &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{}, Skipped: map[db.ExtendedFileInfo]db.SkippedFile{}})

	filter := defaultFilter()
	filter.Region = "us|eu"
	filter.Normalize()
	if items, _, _ := web.getMissingGamesWithFacets(filter, "en"); len(items) != 2 {
		t.Fatalf("the games of two regions: %+v", items)
	}

	web.HandleMissing()
	page := httptest.NewRecorder()
	web.router.ServeHTTP(page, httptest.NewRequest("GET", "/missing.html?region=us%7Ceu", nil))
	body := page.Body.String()
	if page.Code != 200 || strings.Count(body, `class="active-filter"`) != 2 || !strings.Contains(body, "Racing Party") ||
		!strings.Contains(body, "Puzzle Duo") || strings.Contains(body, "Quiet Puzzle</") || !strings.Contains(body, `region=us%7Ceu%7Cjp`) {
		t.Fatalf("the page: %d", page.Code)
	}
}

// The games without a region have a choice of their own, last, that goes with the others (#239).
func TestRegionFilterNoRegion(t *testing.T) {
	web := newTestWeb(t)
	web.embedFS = os.DirFS("..")
	title := func(id string, name string, region string) *db.SwitchTitle {
		return &db.SwitchTitle{Attributes: db.TitleAttributes{Id: id, Name: name, Region: region}}
	}
	web.state.set(&db.SwitchTitlesDB{TitlesMap: map[string]*db.SwitchTitle{
		"0100000000010": title("0100000000010000", "Racing Party", "US"),
		"0100000000020": title("0100000000020000", "Quiet Puzzle", "JP"),
		"0100000000030": title("0100000000030000", "Puzzle Duo", ""),
	}}, &db.LocalSwitchFilesDB{TitlesMap: map[string]*db.SwitchGameFiles{}, Skipped: map[db.ExtendedFileInfo]db.SkippedFile{}})

	_, _, facets := web.getMissingGamesWithFacets(defaultFilter(), "en")
	if strings.Join(facets.Regions, ",") != "JP,US,NONE" {
		t.Fatalf("no region last: %v", facets.Regions)
	}
	filter := defaultFilter()
	filter.Region = "none|us"
	filter.Normalize()
	if items, _, _ := web.getMissingGamesWithFacets(filter, "en"); len(items) != 2 {
		t.Fatalf("no region with another: %+v", items)
	}
	if !regionTakes(REGION_NONE, "", nil) || regionTakes(REGION_NONE, "", []string{"EU"}) || regionTakes(REGION_NONE, "US", nil) {
		t.Fatal("a game with a region, or a copy of one, is not without a region")
	}

	web.HandleMissing()
	page := httptest.NewRecorder()
	web.router.ServeHTTP(page, httptest.NewRequest("GET", "/missing.html?region=none", nil))
	body := page.Body.String()
	if page.Code != 200 || !strings.Contains(body, "Puzzle Duo") || strings.Contains(body, "Racing Party</") ||
		!strings.Contains(body, "No region") || strings.Contains(body, "fi-none") {
		t.Fatalf("the page: %d", page.Code)
	}
}
