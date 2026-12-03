package web

import (
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The covers of the store of the interface language instead of the ones of the US store, with
// the setting for it (#218). titles.<lang>.json gives the covers that differ.

// coverLanguage is the language of the covers: the one chosen in Settings, else the first
// other than English the interface was shown in; "" for the covers of the US store.
func (web *Web) coverLanguage() string {
	settingsObj := settings.ReadSettings(web.dataFolder)
	if !settingsObj.CoversInLanguage {
		return ""
	}
	if settingsObj.Language != "" {
		return settingsObj.Language
	}
	if languages := web.titleLanguages(); len(languages) > 0 {
		return languages[0]
	}
	return ""
}

// applyLanguageCovers gives the titles the cover and banner of the store of the language of the
// covers, when titles.<lang>.json has them, and the ones of titles.json back to the others.
func (web *Web) applyLanguageCovers(switchDB *db.SwitchTitlesDB) {
	if switchDB == nil {
		return
	}
	applyCoversOf(switchDB, web.coverLanguage())
}

// applyCoversOf gives each title the cover and banner of the store of lang ("" for the US
// store). The ones of titles.json are kept in BaseCovers, so another language, or the setting
// turned off, gets them back also on a database that was given the covers of a language before.
func applyCoversOf(switchDB *db.SwitchTitlesDB, lang string) {
	var titles map[string]db.LocalizedTitle
	if lang != "" {
		titles = switchDB.Localized[lang]
	}
	if len(titles) == 0 && len(switchDB.BaseCovers) == 0 {
		return
	}
	// a new map: the one of the database may be read by pages at the same time
	base := make(map[string]db.BaseCover, len(switchDB.BaseCovers))
	for id, title := range switchDB.TitlesMap {
		original, given := switchDB.BaseCovers[id]
		if !given {
			original = db.BaseCover{IconUrl: title.Attributes.IconUrl, BannerUrl: title.Attributes.BannerUrl}
		}
		wanted := original
		if localized, ok := titles[strings.ToUpper(title.Attributes.Id)]; ok {
			if localized.IconUrl != "" {
				wanted.IconUrl = localized.IconUrl
			}
			if localized.BannerUrl != "" {
				wanted.BannerUrl = localized.BannerUrl
			}
		}
		if wanted != original {
			base[id] = original
		}
		if wanted.IconUrl == title.Attributes.IconUrl && wanted.BannerUrl == title.Attributes.BannerUrl {
			continue
		}
		// a copy of the title: the one in the map may be read by pages at the same time
		copied := *title
		copied.Attributes.IconUrl, copied.Attributes.BannerUrl = wanted.IconUrl, wanted.BannerUrl
		switchDB.TitlesMap[id] = &copied
	}
	switchDB.BaseCovers = base
}

// applyCoverLanguage gives the titles of the database in use the covers of the language of the
// covers at once, when the setting or the language changes, without waiting for a synchronization.
func (web *Web) applyCoverLanguage() {
	changed := web.state.update(func(current *db.SwitchTitlesDB, _ *db.LocalSwitchFilesDB) *db.SwitchTitlesDB {
		if current == nil {
			return nil
		}
		// a copy with its own map, so pages reading the current database are not affected
		copied := *current
		copied.TitlesMap = make(map[string]*db.SwitchTitle, len(current.TitlesMap))
		for id, title := range current.TitlesMap {
			copied.TitlesMap[id] = title
		}
		web.applyLanguageCovers(&copied)
		return &copied
	})
	if changed {
		web.invalidateDerived()
	}
}
