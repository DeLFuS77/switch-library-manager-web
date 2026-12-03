package db

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"go.uber.org/zap"
)

type TitleAttributes struct {
	Id          string      `json:"id"`
	Name        string      `json:"name,omitempty"`
	Version     json.Number `json:"version,omitempty"`
	Region      string      `json:"region,omitempty"`
	ReleaseDate int         `json:"releaseDate,omitempty"`
	Publisher   string      `json:"publisher,omitempty"`
	IconUrl     string      `json:"iconUrl,omitempty"`
	Screenshots []string    `json:"screenshots,omitempty"`
	BannerUrl   string      `json:"bannerUrl,omitempty"`
	Description string      `json:"description,omitempty"`
	Size        int         `json:"size,omitempty"`
	IsDemo      bool        `json:"isDemo,omitempty"`
	// genres (see Genres), number of players, language codes and age rating of the game
	Genres        []string `json:"category,omitempty"`
	Players       int      `json:"numberOfPlayers,omitempty"`
	Languages     []string `json:"languages,omitempty"`
	AgeRating     int      `json:"rating,omitempty"`
	RatingContent []string `json:"ratingContent,omitempty"`
	// a short sentence about the game, in English
	Intro string `json:"intro,omitempty"`
}

// OutBy reports whether a title is out on a day (20261120, as ReleaseDate): one without a release
// date is, as it is in the store.
func (a TitleAttributes) OutBy(day int) bool {
	return a.ReleaseDate == 0 || a.ReleaseDate <= day
}

type SwitchTitle struct {
	Attributes TitleAttributes
	Updates    map[int]string
	Dlc        map[string]TitleAttributes
	// made for a game of the library titles.json does not list, from what its own files and
	// IGDB tell; not a title of the database (Missing does not list it)
	FromLibrary bool `json:",omitempty"`
	// a game of the Switch 2 alone titles.json does not list, from the title list of switchbrew
	// (titles.switch2.json): its name and regions, and what IGDB tells of it
	FromSwitch2List bool `json:",omitempty"`
	// the publisher of the database, when the one of the game's own files took its place (see
	// withNacpPublishers in web): to give it back when Settings no longer asks for it
	DatabasePublisher *string `json:"-"`
	// the languages of the database, when the ones of the game's own files or of every region took
	// their place (see withLanguageSources in web): to give them back when Settings no longer asks
	// for it; and where the languages shown come from (LANGUAGES_FROM_*), "" for the database
	DatabaseLanguages *[]string `json:"-"`
	LanguagesFrom     string    `json:"-"`
}

// where the languages of a title come from, when not from the database (see LanguagesFrom)
const (
	LANGUAGES_FROM_UPDATE  = "update"
	LANGUAGES_FROM_GAME    = "game"
	LANGUAGES_FROM_REGIONS = "regions"
)

type SwitchTitlesDB struct {
	TitlesMap map[string]*SwitchTitle
	// the versions published of the games titles.json does not list, by the prefix of their
	// title ID: a game of the library missing from it still learns of its updates
	Versions map[string]map[int]string
	// names and descriptions per interface language, by upper case title ID
	Localized map[string]map[string]LocalizedTitle
	// what the user changed of games by hand, by upper case title ID: it wins over the titles,
	// their translations and what the files tell (see LocalizedTitle)
	Edited map[string]EditedTitle
	// what the stores of every region tell of the titles (titles.regions.json): their languages
	// together and their pages in the eShop; nil without the file
	Regions RegionalTitles
	// the cover and banner of titles.json of the titles given the ones of the store of another
	// language, by key of TitlesMap: what they get back when the language or the setting changes
	BaseCovers map[string]BaseCover
}

// BaseCover is the cover and banner of a title as titles.json has them.
type BaseCover struct {
	IconUrl   string
	BannerUrl string
}

// EditedTitle is what the user changed of a game by hand; what is empty stays as it was.
type EditedTitle struct {
	Name        string
	Description string
	// the file of the cover chosen, in the folder of the covers chosen
	Cover string
}

// LocalizedTitle returns the name and description of a title in a language, if known: the
// ones the user wrote, in every language, else those of the translation.
func (s *SwitchTitlesDB) LocalizedTitle(lang string, titleId string) (LocalizedTitle, bool) {
	if s == nil {
		return LocalizedTitle{}, false
	}
	id := strings.ToUpper(titleId)
	title, ok := s.Localized[lang][id]
	if edited, found := s.Edited[id]; found {
		if edited.Name != "" {
			title.Name, ok = edited.Name, true
		}
		if edited.Description != "" {
			title.Description, ok = edited.Description, true
		}
	}
	return title, ok
}

// EditedTitle returns what the user changed of a game by hand, if anything.
func (s *SwitchTitlesDB) EditedTitle(titleId string) (EditedTitle, bool) {
	if s == nil {
		return EditedTitle{}, false
	}
	edited, ok := s.Edited[strings.ToUpper(titleId)]
	return edited, ok
}

// CreateSwitchTitleDB builds the titles database from titles.json and versions.json.
// titles.json is over 100 MB: it is read entry by entry instead of being decoded into one
// big map first, which halves the memory needed, and the descriptions and screenshots of
// DLC, never shown, are dropped.
func CreateSwitchTitleDB(titlesFile, versionsFile io.Reader) (*SwitchTitlesDB, error) {
	//titleID -> versionId-> release date
	var versions = map[string]map[int]string{}
	if err := decodeToJsonObject(versionsFile, &versions); err != nil {
		return nil, err
	}

	decoder := json.NewDecoder(bufio.NewReaderSize(titlesFile, 1<<20))
	if token, err := decoder.Token(); err != nil {
		return nil, err
	} else if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("titles database: not a JSON object")
	}

	result := SwitchTitlesDB{TitlesMap: map[string]*SwitchTitle{}}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, errors.New("titles database: unexpected key")
		}
		var attr TitleAttributes
		if err := decoder.Decode(&attr); err != nil {
			return nil, err
		}

		id := strings.ToLower(key)
		idPrefix, err := titleIDPrefix(id)
		if err != nil {
			zap.S().Debugf("skipping unsupported title ID %q: %v", id, err)
			continue
		}

		//TitleAttributes id rules:
		//main TitleAttributes ends with 000
		//Updates ends with 800
		//Dlc adds 1 to the 4th char from the right and have a running counter
		//(starting with 001) in the 3 last chars
		switchTitle, ok := result.TitlesMap[idPrefix]
		if !ok {
			switchTitle = &SwitchTitle{Dlc: map[string]TitleAttributes{}}
			result.TitlesMap[idPrefix] = switchTitle
		}

		kind, _ := ContentKind(id)

		//process Updates
		if kind == KIND_UPDATE {
			switchTitle.Updates = versions[id[0:len(id)-3]+"000"]
			continue
		}

		//process main TitleAttributes
		if kind == KIND_BASE {
			switchTitle.Attributes = attr
			continue
		}

		//not an update, and not main TitleAttributes, so treat it as a DLC
		attr.Description = ""
		attr.Screenshots = nil
		switchTitle.Dlc[id] = attr
	}

	// the versions Nintendo published come from its servers, titles.json from the eShop: a
	// game titles.json lists without its update still gets its versions, and the versions of
	// the games it does not list are kept for the games of the library (see Versions)
	result.Versions = map[string]map[int]string{}
	for id, published := range versions {
		prefix, err := titleIDPrefix(strings.ToLower(id))
		if err != nil {
			continue
		}
		if title, ok := result.TitlesMap[prefix]; ok {
			if title.Updates == nil {
				title.Updates = published
			}
			continue
		}
		result.Versions[prefix] = published
	}

	normalizeTitles(&result)
	return &result, nil
}

// TitleIDPrefix returns the key that groups a base game with its update and DLC title IDs,
// as used by SwitchTitlesDB.TitlesMap and LocalSwitchFilesDB.TitlesMap.
func TitleIDPrefix(id string) (string, error) {
	return titleIDPrefix(id)
}

// titleIDPrefix returns the key that groups a base game with its update and DLC title IDs.
// Ported from https://github.com/trembon/switch-library-manager
func titleIDPrefix(id string) (string, error) {
	kind, err := ContentKind(id)
	if err != nil {
		return "", err
	}
	value, _ := strconv.ParseUint(id, 16, 64)
	switch kind {
	case KIND_DLC:
		// a DLC is the game plus 0x1000 plus its index
		value = (value - 0x1000) &^ 0xFFF
	default:
		value &^= 0xFFF
	}
	return fmt.Sprintf("%016x", value)[:13], nil
}

// kinds of content, from their title ID or their metadata
const (
	KIND_BASE   = "BASE"
	KIND_UPDATE = "UPD"
	KIND_DLC    = "DLC"
)

// ContentKind tells from a title ID whether it is a game (its last three digits are 000),
// an update (the game plus 0x800) or a DLC (the game plus 0x1000 plus an index from 1).
// A DLC has bit 12 set: a DLC whose index is 0x800 also ends with 800, yet is no update.
func ContentKind(id string) (string, error) {
	if len(id) != 16 {
		return "", errors.New("title ID must contain 16 hexadecimal characters")
	}
	value, err := strconv.ParseUint(id, 16, 64)
	if err != nil {
		return "", errors.New("title ID must contain 16 hexadecimal characters")
	}
	low, dlcBit, nibble := value&0xFFF, value&0x1000 != 0, (value>>12)&0xF
	switch {
	case low == 0:
		return KIND_BASE, nil
	case low == 0x800 && !dlcBit:
		return KIND_UPDATE, nil
	case nibble != 0:
		// the group of a DLC is one above the one of its game
		return KIND_DLC, nil
	}
	return "", errors.New("DLC title ID has an invalid group nibble")
}

// Switch2 reports whether a title ID (or its prefix, see TitleIDPrefix) is of a game for the
// Nintendo Switch 2 alone, which the Switch cannot run: their title IDs start with 04, those of
// the Switch with 01 ("0400C3F00006E000" is Mario Kart World).
func Switch2(id string) bool {
	return strings.HasPrefix(id, "04")
}
