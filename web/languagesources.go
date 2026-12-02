package web

import (
	"slices"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The languages of a game come from the titles database, which has the ones of a single store.
// Settings may ask for the ones written in the game's own files (its control data) or for the
// ones of the stores of every region together (titles.regions.json), #218.

// gameFileLanguages are the languages the control data of a game of the library gives: of its newest
// update, else of the game, and where they come from. None when neither gives them: a NUP or .nx
// file and data read by older versions have none.
func gameFileLanguages(local *db.SwitchGameFiles) ([]string, string) {
	if local == nil {
		return nil, ""
	}
	if update, ok := local.Updates[local.LatestUpdate]; ok && local.LatestUpdate > 0 {
		if languages := metadataLanguages(update); languages != nil {
			return languages, db.LANGUAGES_FROM_UPDATE
		}
	}
	if local.BaseExist {
		if languages := metadataLanguages(local.File); languages != nil {
			return languages, db.LANGUAGES_FROM_GAME
		}
	}
	return nil, ""
}

func metadataLanguages(file db.SwitchFileInfo) []string {
	if file.Metadata == nil || file.Metadata.Ncap == nil || file.Metadata.Ncap.SupportedLanguageFlag == 0 {
		return nil
	}
	return db.NormalizeLanguages(file.Metadata.Ncap.LanguageTags())
}

// chooseLanguages are the languages a game shows and where they come from ("" for the database):
// the ones of its files first when nacpFirst and they give them, else the ones of every region
// when merge and they are more, else the ones of the database.
func chooseLanguages(database []string, local *db.SwitchGameFiles, regional db.RegionalTitle, nacpFirst bool, merge bool) ([]string, string) {
	if nacpFirst {
		if languages, from := gameFileLanguages(local); languages != nil {
			return languages, from
		}
	}
	if merge && regional.Languages != nil && !slices.Equal(regional.Languages, database) {
		return regional.Languages, db.LANGUAGES_FROM_REGIONS
	}
	return database, ""
}

// withLanguageSources is the titles database with the languages Settings asks for (see
// chooseLanguages); off, the ones of the database come back, also to titles made before. The
// database itself is left as it is.
func (web *Web) withLanguageSources(switchDB *db.SwitchTitlesDB, localDB *db.LocalSwitchFilesDB) *db.SwitchTitlesDB {
	if switchDB == nil {
		return nil
	}
	settingsObj := settings.ReadSettings(web.dataFolder)
	nacpFirst := settingsObj.NacpLanguagesFirst && localDB != nil
	merge := settingsObj.MergeRegionLanguages && len(switchDB.Regions) > 0
	changes := map[string]*db.SwitchTitle{}
	for prefix, title := range switchDB.TitlesMap {
		if title == nil {
			continue
		}
		// the titles are made again from the ones of before: first the languages of the database
		base := title
		if title.DatabaseLanguages != nil || title.LanguagesFrom != "" {
			restored := *title
			if title.DatabaseLanguages != nil {
				restored.Attributes.Languages = *title.DatabaseLanguages
			}
			restored.DatabaseLanguages, restored.LanguagesFrom = nil, ""
			base = &restored
		}
		wanted := base
		if nacpFirst || merge {
			var local *db.SwitchGameFiles
			if localDB != nil {
				local = localDB.TitlesMap[prefix]
			}
			var regional db.RegionalTitle
			if merge {
				regional, _ = switchDB.Regions.Get(base.Attributes.Id)
			}
			if languages, from := chooseLanguages(base.Attributes.Languages, local, regional, nacpFirst, merge); from != "" {
				changed := *base
				original := base.Attributes.Languages
				changed.Attributes.Languages, changed.DatabaseLanguages, changed.LanguagesFrom = languages, &original, from
				wanted = &changed
			}
		}
		if wanted != title {
			changes[prefix] = wanted
		}
	}
	if len(changes) == 0 {
		return switchDB
	}
	titles := make(map[string]*db.SwitchTitle, len(switchDB.TitlesMap))
	for prefix, title := range switchDB.TitlesMap {
		titles[prefix] = title
	}
	for prefix, title := range changes {
		titles[prefix] = title
	}
	result := *switchDB
	result.TitlesMap = titles
	return &result
}

// languagesSource is the note of where the languages of a game come from, for its page: only when
// Settings asks for other languages than the ones of the database.
func languagesSource(title *db.SwitchTitle, settingsObj *settings.AppSettings) string {
	if title == nil || settingsObj == nil || !settingsObj.NacpLanguagesFirst && !settingsObj.MergeRegionLanguages {
		return ""
	}
	switch title.LanguagesFrom {
	case db.LANGUAGES_FROM_UPDATE:
		return "from the update"
	case db.LANGUAGES_FROM_GAME:
		return "from the game"
	case db.LANGUAGES_FROM_REGIONS:
		return "from all regions"
	}
	return "from the database"
}
