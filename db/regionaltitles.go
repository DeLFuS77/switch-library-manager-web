package db

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"sort"
	"strconv"
	"strings"
)

// titles.regions.json, made with the titles data, tells what the stores of every region say of
// a title apart from titles.json, which has the data of one store: the languages of the game in
// every store together, when they are more, and its NSUID in one store of each zone of Nintendo,
// for links to its page in the eShop.
//
// {"0100A1B002C4E000": {"languages": ["en", "ja", "zh-hans"], "nsuIds": {"GB.en": 70010000012345}}}

// EshopStore is the page of a title in a store of the eShop: the country and language of the
// store, GB and en, and the NSUID of the title there. Two letters each, kept in the struct: tens of
// thousands of titles have a few stores each.
type EshopStore struct {
	CountryCode  [2]byte
	LanguageCode [2]byte
	NsuId        uint64
}

// NewEshopStore is the store of a country and a language of two letters each.
func NewEshopStore(country string, language string, nsuId uint64) (EshopStore, bool) {
	if len(country) != 2 || len(language) != 2 || nsuId == 0 {
		return EshopStore{}, false
	}
	store := EshopStore{NsuId: nsuId}
	copy(store.CountryCode[:], strings.ToUpper(country))
	copy(store.LanguageCode[:], strings.ToLower(language))
	return store, true
}

// Country is the country of the store, upper case: GB.
func (s EshopStore) Country() string {
	return string(s.CountryCode[:])
}

// Language is the language of the store, lower case: en.
func (s EshopStore) Language() string {
	return string(s.LanguageCode[:])
}

// RegionalTitle is what the stores of every region tell of a title.
type RegionalTitle struct {
	// the languages of the game in every store together, written as NormalizeLanguage writes
	// them; nil when they are the ones of titles.json
	Languages []string
	// a store of each zone that sells it, sorted by country
	Stores []EshopStore
}

// RegionalTitles are the titles of titles.regions.json, by title ID.
type RegionalTitles map[uint64]RegionalTitle

// Get returns what the stores of every region tell of a title ID (hexadecimal), if anything.
func (r RegionalTitles) Get(titleId string) (RegionalTitle, bool) {
	if len(r) == 0 {
		return RegionalTitle{}, false
	}
	id, err := strconv.ParseUint(strings.TrimSpace(titleId), 16, 64)
	if err != nil {
		return RegionalTitle{}, false
	}
	title, ok := r[id]
	return title, ok
}

// LoadRegionalTitles reads titles.regions.json entry by entry. The languages and the stores repeat
// in tens of thousands of titles: each is kept once. What cannot be read of an entry is left out.
func LoadRegionalTitles(reader io.Reader) (RegionalTitles, error) {
	decoder := json.NewDecoder(bufio.NewReaderSize(reader, 1<<16))
	if token, err := decoder.Token(); err != nil {
		return nil, err
	} else if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return nil, errors.New("regional titles: not a JSON object")
	}
	pool := map[string]string{}
	intern := func(value string) string {
		if shared, ok := pool[value]; ok {
			return shared
		}
		pool[value] = value
		return value
	}
	// the same languages are shared by many games: one slice for each set
	languageSets := map[string][]string{}
	result := RegionalTitles{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, _ := token.(string)
		var entry struct {
			Languages []string          `json:"languages"`
			NsuIds    map[string]uint64 `json:"nsuIds"`
		}
		if err := decoder.Decode(&entry); err != nil {
			// a value of another shape was read whole and is left out; a file cut short is not read
			var typeError *json.UnmarshalTypeError
			if !errors.As(err, &typeError) {
				return nil, err
			}
			continue
		}
		id, err := strconv.ParseUint(key, 16, 64)
		if err != nil || len(key) != 16 {
			continue
		}
		title := RegionalTitle{}
		if languages := normalizeLanguages(entry.Languages, intern); languages != nil {
			setKey := strings.Join(languages, ",")
			if shared, ok := languageSets[setKey]; ok {
				languages = shared
			} else {
				languageSets[setKey] = languages
			}
			title.Languages = languages
		}
		for store, nsuId := range entry.NsuIds {
			country, language, _ := strings.Cut(store, ".")
			if found, ok := NewEshopStore(country, language, nsuId); ok {
				title.Stores = append(title.Stores, found)
			}
		}
		sort.Slice(title.Stores, func(i, j int) bool { return title.Stores[i].Country() < title.Stores[j].Country() })
		if title.Languages != nil || title.Stores != nil {
			result[id] = title
		}
	}
	return result, nil
}
