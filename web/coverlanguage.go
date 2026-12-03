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

// applyLanguageCovers gives the titles the cover of the store of the language of the covers,
// when titles.<lang>.json has one.
func (web *Web) applyLanguageCovers(switchDB *db.SwitchTitlesDB) {
	if switchDB == nil {
		return
	}
	applyCoversOf(switchDB, web.coverLanguage())
}

func applyCoversOf(switchDB *db.SwitchTitlesDB, lang string) {
	titles := switchDB.Localized[lang]
	if lang == "" || len(titles) == 0 {
		return
	}
	for id, title := range switchDB.TitlesMap {
		localized, ok := titles[strings.ToUpper(title.Attributes.Id)]
		if !ok || localized.IconUrl == "" || localized.IconUrl == title.Attributes.IconUrl {
			continue
		}
		// a copy of the title: the one in the map may be read by pages at the same time
		copied := *title
		copied.Attributes.IconUrl = localized.IconUrl
		switchDB.TitlesMap[id] = &copied
	}
}
