package web

import (
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The covers and banners of the store of the language of each page instead of the ones of the
// US store, with the setting for it (#218). titles.<lang>.json gives the ones that differ; they
// are chosen when a page is made, like the names, so every language shows its own at once.

// coversInLanguage is the setting that shows the covers and banners of the store of the
// language of the page.
var coversInLanguage atomic.Bool

// pagelessCoverLanguage is the language of the covers where no page asks (the icon of a NUP,
// installing over the network, the thumbnails made in advance): the one chosen in Settings,
// else the first other than English the interface was shown in.
var pagelessCoverLanguage atomic.Value

// languageImages are the file names of the images of the stores of other languages that are
// in the image cache: a page shows one only once it is there.
var languageImages = struct {
	sync.RWMutex
	names map[string]bool
}{names: map[string]bool{}}

func noteLanguageImage(url string) {
	languageImages.Lock()
	languageImages.names[filepath.Base(url)] = true
	languageImages.Unlock()
}

func languageImageReady(url string) bool {
	languageImages.RLock()
	defer languageImages.RUnlock()
	return languageImages.names[filepath.Base(url)]
}

// noteCoverLanguage keeps the setting and the language of the covers where no page asks.
func (web *Web) noteCoverLanguage() {
	settingsObj := settings.ReadSettings(web.dataFolder)
	coversInLanguage.Store(settingsObj.CoversInLanguage)
	lang := settingsObj.Language
	if lang == "" {
		if languages := web.titleLanguages(); len(languages) > 0 {
			lang = languages[0]
		}
	}
	pagelessCoverLanguage.Store(lang)
}

func defaultCoverLanguage() string {
	lang, _ := pagelessCoverLanguage.Load().(string)
	return lang
}

// languageImage is the file of the cover (or the banner) of the store of lang of the game of
// prefix, when the setting is on, the store of that language has its own and it is downloaded;
// "" otherwise, for the one of the US store.
func languageImage(switchDB *db.SwitchTitlesDB, prefix string, lang string, banner bool) string {
	if !coversInLanguage.Load() || switchDB == nil || lang == "" || lang == i18n.DEFAULT_LANGUAGE {
		return ""
	}
	localized, ok := switchDB.Localized[lang][strings.ToUpper(prefix)+"000"]
	if !ok {
		return ""
	}
	url := localized.IconUrl
	if banner {
		url = localized.BannerUrl
	}
	if url == "" || !languageImageReady(url) {
		return ""
	}
	return filepath.Base(url)
}

// languageImageUrls are the covers and banners of the stores of the languages in use that the
// games of the library have and the image cache does not; the ones it has are noted as ready,
// and noted tells whether there were any.
func (web *Web) languageImageUrls(switchDB *db.SwitchTitlesDB, localDB *db.LocalSwitchFilesDB) (urls []string, noted bool) {
	if !coversInLanguage.Load() || switchDB == nil || localDB == nil {
		return nil, false
	}
	seen := map[string]bool{}
	for _, lang := range web.titleLanguages() {
		titles := switchDB.Localized[lang]
		if len(titles) == 0 {
			continue
		}
		for prefix, local := range localDB.TitlesMap {
			if !local.BaseExist {
				continue
			}
			localized, ok := titles[strings.ToUpper(prefix)+"000"]
			if !ok {
				continue
			}
			for _, url := range []string{localized.IconUrl, localized.BannerUrl} {
				if url == "" || seen[url] || languageImageReady(url) {
					continue
				}
				seen[url] = true
				if db.CoverCached(web.dataFolder, url) {
					noteLanguageImage(url)
					noted = true
				} else {
					urls = append(urls, url)
				}
			}
		}
	}
	return urls, noted
}
