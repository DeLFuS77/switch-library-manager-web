package web

import (
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
)

// Every page shows the cover and banner of the store of its own language, once downloaded, and
// the ones found for the game otherwise; the titles database is never changed for it (#218).
func TestCoversOfThePageLanguage(t *testing.T) {
	switchDB := &db.SwitchTitlesDB{
		TitlesMap: map[string]*db.SwitchTitle{},
		Localized: map[string]map[string]db.LocalizedTitle{
			"ko": {"0100000000AB0000": {Name: "A", IconUrl: "https://img.example/ko.jpg", BannerUrl: "https://img.example/ko-banner.jpg"}},
			"ja": {"0100000000AB0000": {Name: "A", IconUrl: "https://img.example/ja.jpg"}},
		},
	}
	local := &db.SwitchGameFiles{Icon: "us.jpg", Banner: "us-banner.jpg"}
	prefix := "0100000000ab0"
	defer coversInLanguage.Store(false)

	coversInLanguage.Store(true)
	if icon := gameIconIn(switchDB, prefix, local, "ko"); icon != "us.jpg" {
		t.Fatalf("not downloaded yet, the one of the game: %s", icon)
	}
	noteLanguageImage("https://img.example/ko.jpg")
	noteLanguageImage("https://img.example/ko-banner.jpg")
	if icon, banner := gameIconIn(switchDB, prefix, local, "ko"), gameBannerIn(switchDB, prefix, local, "ko"); icon != "ko.jpg" || banner != "ko-banner.jpg" {
		t.Fatalf("Korean: %s %s", icon, banner)
	}
	// two pages in two languages at the same time
	if icon := gameIconIn(switchDB, prefix, local, "ja"); icon != "us.jpg" {
		t.Fatalf("Japanese, not downloaded: %s", icon)
	}
	if icon := gameIconIn(switchDB, prefix, local, "en"); icon != "us.jpg" {
		t.Fatalf("English: %s", icon)
	}
	if banner := gameBannerIn(switchDB, prefix, local, "ja"); banner != "us-banner.jpg" {
		t.Fatalf("Japanese has no banner of its own: %s", banner)
	}

	coversInLanguage.Store(false)
	if icon, banner := gameIconIn(switchDB, prefix, local, "ko"), gameBannerIn(switchDB, prefix, local, "ko"); icon != "us.jpg" || banner != "us-banner.jpg" {
		t.Fatalf("setting off: %s %s", icon, banner)
	}
}
