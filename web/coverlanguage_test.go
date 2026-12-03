package web

import (
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
)

// A database given the covers of a language before (the one kept when titles.json did not
// change) gets the ones of another language, or of the US store, back (#218).
func TestCoversOfALanguageChangeBack(t *testing.T) {
	title := &db.SwitchTitle{}
	title.Attributes.Id = "0100000000AB0000"
	title.Attributes.IconUrl = "https://img.example/us.jpg"
	title.Attributes.BannerUrl = "https://img.example/us-banner.jpg"
	other := &db.SwitchTitle{}
	other.Attributes.Id = "0100000000CD0000"
	other.Attributes.IconUrl = "https://img.example/cd.jpg"
	switchDB := &db.SwitchTitlesDB{
		TitlesMap: map[string]*db.SwitchTitle{"0100000000AB0": title, "0100000000CD0": other},
		Localized: map[string]map[string]db.LocalizedTitle{
			"ko": {"0100000000AB0000": {Name: "A", IconUrl: "https://img.example/ko.jpg", BannerUrl: "https://img.example/ko-banner.jpg"}},
			"ja": {"0100000000CD0000": {Name: "C", IconUrl: "https://img.example/ja-cd.jpg"}},
		},
	}
	covers := func(id string) (string, string) {
		attributes := switchDB.TitlesMap[id].Attributes
		return attributes.IconUrl, attributes.BannerUrl
	}

	applyCoversOf(switchDB, "ko")
	if icon, banner := covers("0100000000AB0"); icon != "https://img.example/ko.jpg" || banner != "https://img.example/ko-banner.jpg" {
		t.Fatalf("Korean: %s %s", icon, banner)
	}

	// another language: the title it has no cover for gets the one of the US store back
	applyCoversOf(switchDB, "ja")
	if icon, banner := covers("0100000000AB0"); icon != "https://img.example/us.jpg" || banner != "https://img.example/us-banner.jpg" {
		t.Fatalf("Japanese, no cover of its own: %s %s", icon, banner)
	}
	if icon, _ := covers("0100000000CD0"); icon != "https://img.example/ja-cd.jpg" {
		t.Fatalf("Japanese: %s", icon)
	}

	// a copy of the database, as a synchronization without changes makes, then the setting off
	copied := *switchDB
	copied.TitlesMap = map[string]*db.SwitchTitle{}
	for id, title := range switchDB.TitlesMap {
		copied.TitlesMap[id] = title
	}
	applyCoversOf(&copied, "")
	if icon := copied.TitlesMap["0100000000CD0"].Attributes.IconUrl; icon != "https://img.example/cd.jpg" {
		t.Fatalf("setting off: %s", icon)
	}
	if len(copied.BaseCovers) != 0 {
		t.Fatalf("nothing left to give back: %v", copied.BaseCovers)
	}
	if icon := switchDB.TitlesMap["0100000000CD0"].Attributes.IconUrl; icon != "https://img.example/ja-cd.jpg" {
		t.Fatal("the database read by pages is not changed")
	}
	if title.Attributes.IconUrl != "https://img.example/us.jpg" || other.Attributes.IconUrl != "https://img.example/cd.jpg" {
		t.Fatal("the titles of titles.json are never changed, copies are")
	}
}
