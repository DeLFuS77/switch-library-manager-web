package web

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// titleLanguages remembers the interface languages used by the browsers. Each file of
// translated title names is large (tens of MB), so only the languages in use are
// downloaded, not every supported one.
type titleLanguages struct {
	mutex sync.Mutex
	seen  map[string]bool
	// asked for while a synchronization ran, which may have loaded the languages before: added
	// once it ends
	pending map[string]bool
	// serializes reading and downloading the files
	fileMutex sync.Mutex
}

// titleLanguages are the languages whose title names are loaded: the one chosen in the
// settings, the one Organize writes the names in, those asked for by browsers and those downloaded before.
func (web *Web) titleLanguages() []string {
	appSettings := settings.ReadSettings(web.dataFolder)
	chosen, ofNames := appSettings.Language, appSettings.OrganizeOptions.NameLanguage
	web.languages.mutex.Lock()
	defer web.languages.mutex.Unlock()
	result := []string{}
	for _, lang := range i18n.SupportedLanguages {
		if lang == i18n.DEFAULT_LANGUAGE {
			continue
		}
		_, err := os.Stat(filepath.Join(web.dataFolder, "titles."+lang+".json"))
		if lang == chosen || lang == ofNames || web.languages.seen[lang] || err == nil {
			result = append(result, lang)
		}
	}
	return result
}

// noteLanguage records the language of a request. The title names of a language used for
// the first time are loaded in the background, so they appear without a synchronization.
func (web *Web) noteLanguage(lang string) {
	if lang == i18n.DEFAULT_LANGUAGE {
		return
	}
	web.languages.mutex.Lock()
	if web.languages.seen == nil {
		web.languages.seen = map[string]bool{}
	}
	first := !web.languages.seen[lang]
	web.languages.seen[lang] = true
	web.languages.mutex.Unlock()
	if first && loadNewLanguages {
		web.backgroundWork.Add(1)
		web.backgroundStarted.Store(true)
		go func() {
			defer web.backgroundWork.Add(-1)
			web.addTitleLanguage(lang)
		}()
	}
}

// loadNewLanguages is off in the tests: a page asked for in another language would download the
// titles from the internet.
var loadNewLanguages = true

// addTitleLanguage adds the title names of a language to the loaded titles database.
func (web *Web) addTitleLanguage(lang string) {
	switchDB, _ := web.state.get()
	if switchDB == nil || web.state.IsSynchronizing() {
		// loaded by the synchronization, unless it read the languages before: added after it
		web.languages.mutex.Lock()
		if web.languages.pending == nil {
			web.languages.pending = map[string]bool{}
		}
		web.languages.pending[lang] = true
		web.languages.mutex.Unlock()
		return
	}
	if _, ok := switchDB.Localized[lang]; ok {
		return
	}
	titles, ok := web.loadTitleLanguage(lang, true)
	if !ok {
		return
	}
	web.state.addLocalized(lang, titles)
	web.invalidateDerived()
	// and its covers and banners, when the setting asks for them (#218)
	web.noteCoverLanguage()
	if coversInLanguage.Load() {
		web.startCoverDownloads()
	}
}

// addPendingTitleLanguages adds the title names of the languages asked for during the
// synchronization that ended, when it did not load them.
func (web *Web) addPendingTitleLanguages() {
	web.languages.mutex.Lock()
	pending := web.languages.pending
	web.languages.pending = nil
	web.languages.mutex.Unlock()
	for lang := range pending {
		web.addTitleLanguage(lang)
	}
}

// addLocalized replaces the titles database with a copy that also has the names of a
// language, so pages reading the current one are not affected.
func (s *WebState) addLocalized(lang string, titles map[string]db.LocalizedTitle) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if s.switchDB == nil {
		return
	}
	updated := *s.switchDB
	updated.Localized = map[string]map[string]db.LocalizedTitle{lang: titles}
	for other, names := range s.switchDB.Localized {
		if other != lang {
			updated.Localized[other] = names
		}
	}
	s.switchDB = &updated
	s.version++
}
