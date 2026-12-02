package web

import (
	"os"
	"path/filepath"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// titles.regions.json, made with the titles data, has the languages of every store together and
// the NSUID of each title in each zone (see db.RegionalTitles): the languages when Settings asks
// for them, and the links to the eShop on the page of a game (#218). Without it, neither shows.

const REGIONS_JSON_FILENAME = "titles.regions.json"

// downloadRegionalTitles fetches a newer titles.regions.json; failures keep the saved copy.
func (web *Web) downloadRegionalTitles() {
	settingsObj := settings.ReadSettings(web.dataFolder)
	path := filepath.Join(web.dataFolder, REGIONS_JSON_FILENAME)
	etag := settingsObj.LocalizedTitlesEtags["regions"]
	if _, err := os.Stat(path); err != nil {
		etag = ""
	}
	result, err := db.LoadAndUpdateAllowingEmpty(settings.CompressedFirst(settings.DEFAULT_REGIONS_JSON_URL), path, etag)
	if err != nil {
		web.sugarLogger.Debugf("Regional titles are not available: %v", err)
		return
	}
	result.File.Close()
	if result.Etag != etag {
		settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
			if s.LocalizedTitlesEtags == nil {
				s.LocalizedTitlesEtags = map[string]string{}
			}
			s.LocalizedTitlesEtags["regions"] = result.Etag
		})
	}
}

// applyRegionalTitles reads the saved titles.regions.json into the titles database; a file that
// is missing or cannot be read leaves it without.
func (web *Web) applyRegionalTitles(switchDB *db.SwitchTitlesDB) {
	if switchDB == nil {
		return
	}
	switchDB.Regions = nil
	file, err := os.Open(filepath.Join(web.dataFolder, REGIONS_JSON_FILENAME))
	if err != nil {
		return
	}
	defer file.Close()
	regions, err := db.LoadRegionalTitles(file)
	if err != nil {
		web.sugarLogger.Debugf("Regional titles cannot be read: %v", err)
		return
	}
	switchDB.Regions = regions
}
