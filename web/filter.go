package web

import (
	"errors"
	"github.com/dtrunk90/switch-library-manager-web/internal/search"
	"github.com/dtrunk90/switch-library-manager-web/internal/userdata"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

type TitleItemFilter struct {
	Keyword string `in:"form=q"`
	PerPage int    `in:"form=per_page;default=24"`
	// the per page chosen, before PerPage was rounded to whole rows of cards (see FitColumns)
	ChosenPerPage int
	SortBy        string `in:"form=sort_by;default=name"`
	SortOrder     string `in:"form=sort_order;default=asc"`
	Page          int    `in:"form=page;default=1"`
	// library only: status of the games and file format
	Status string `in:"form=status"`
	Format string `in:"form=format"`
	// library only: the games whose files emulators open as they are, or not (EMULATORS_AS_IS,
	// EMULATORS_NOT_AS_IS)
	Emulators string `in:"form=emulators"`
	// library only: the games with a title modified or corrupted, or a file not checked yet, by
	// the file checks (CHECK_MODIFIED, CHECK_CORRUPTED, CHECK_UNCHECKED)
	Check string `in:"form=check"`
	// library only: games or demos, region, and games without a cover or unknown
	Kind string `in:"form=kind"`
	// library only: the games of one console, the Switch or the Switch 2 (CONSOLE_SWITCH...)
	Console string `in:"form=console"`
	Region  string `in:"form=region"`
	Extra   string `in:"form=extra"`
	// library only: one of the user's collections
	Collection string `in:"form=collection"`
	// issues only: a kind of issue
	IssueKind string `in:"form=kind_of_issue"`
	// library only: the games that are not in the library are shown too, greyed out, unless it is
	// "0" (My games); the "1" of the links of before, when they were not shown by default, is the same
	// as empty
	WithMissing string `in:"form=missing"`
	// library only: a genre, the players ("1", "2" or "4"), a language and a publisher of the games
	Publisher    string `in:"form=publisher"`
	Genre        string `in:"form=genre"`
	Players      string `in:"form=players"`
	GameLanguage string `in:"form=languages"`
	// library only: how the games go for the user who looks ("none" for the games without)
	Play string `in:"form=play"`
	// library only: the lowest score of the games on IGDB ("70", "80" or "90")
	Score string `in:"form=score"`
	// library only: the games of one of the folders scanned, by its id (see folderId)
	Folder string `in:"form=folder"`
	// library only: the games installed, not installed or out of date on a console of the user,
	// as "installed.", "not." or "outdated." and the id of its key (see ON_CONSOLE_INSTALLED)
	OnConsole string `in:"form=on_console"`
	// catalogue only: the list it is of, the Library ("") or the Missing games (CATALOGUE_MISSING)
	List string `in:"form=list"`
	// the user who looks, for Play (set by the handler)
	player string
	// the recommendations were left open (recsCookie, set by the handler)
	recsOpen bool
	// the Library is seen as a table (viewCookie, set by the handler)
	tableView bool
	// the keyword prepared for searching a list, set by searchIn (or MatchesItem)
	search *search.Query
}

// library status filters
const (
	STATUS_UPDATE   = "update"
	STATUS_DLC      = "dlc"
	STATUS_COMPLETE = "complete"
)

// library console filter: the games of the Switch (which the Switch 2 plays too), or of the
// Switch 2 alone; CONSOLE_ALL asks for both, over the console remembered (consoleCookie)
const (
	CONSOLE_SWITCH  = "switch"
	CONSOLE_SWITCH2 = "switch2"
	CONSOLE_ALL     = "all"
)

// consoleCookie is the cookie in which the Library and the Missing games remember the console
// chosen: the views of the Library keep it, and so does the next visit.
const consoleCookie = "slm-console"

// rememberConsole takes the console of the Library and the Missing games from the request, and
// keeps it in consoleCookie for the next pages; a request that asks for none takes the one kept.
func rememberConsole(w http.ResponseWriter, r *http.Request, filter *TitleItemFilter) {
	if asked, ok := r.URL.Query()["console"]; ok && len(asked) > 0 {
		value := asked[0]
		if value != CONSOLE_SWITCH && value != CONSOLE_SWITCH2 {
			value = CONSOLE_ALL
		}
		http.SetCookie(w, &http.Cookie{Name: consoleCookie, Value: value, Path: "/", MaxAge: 365 * 24 * 3600, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil})
	} else if cookie, err := r.Cookie(consoleCookie); err == nil && (cookie.Value == CONSOLE_SWITCH || cookie.Value == CONSOLE_SWITCH2) {
		filter.Console = cookie.Value
	}
	if filter.Console == CONSOLE_ALL {
		filter.Console = ""
	}
}

// library kind and extra filters
const (
	KIND_GAME       = "game"
	KIND_DEMO       = "demo"
	EXTRA_NO_COVER  = "no_cover"
	EXTRA_UNKNOWN   = "unknown"
	EXTRA_RECENT    = "recent"
	EXTRA_FAVORITES = "favorites"
	EXTRA_CHEATS    = "cheats"
	// games with cheats for other versions than the one the library has
	EXTRA_CHEATS_OTHER = "cheats_other"
	// games whose installed version needs a newer firmware than the console has
	EXTRA_FIRMWARE = "firmware"
)

// library filter On the console: the games installed on a console of the user, the ones not
// installed on it, and the ones the library has something newer of for it
const (
	ON_CONSOLE_INSTALLED = "installed"
	ON_CONSOLE_NOT       = "not"
	ON_CONSOLE_OUTDATED  = "outdated"
)

var onConsolePattern = regexp.MustCompile(`^(installed|not|outdated)\.[0-9a-f]{16}$`)

// onConsoleChoice is the choice of the filter On the console: what of the console, and the id of
// its key; both "" without one.
func (f *TitleItemFilter) onConsoleChoice() (string, string) {
	state, id, _ := strings.Cut(f.OnConsole, ".")
	return state, id
}

// the orders of the Library by how much the user played each game on their consoles, and by when
// they played it last (see sortByPlay)
const (
	SORT_PLAYED        = "played"
	SORT_PLAYED_RECENT = "played_recent"
)

// games found in the folders in the last days count as recently added
const recentDays = 30

var (
	allowedPerPage = map[int]struct{}{12: {}, 24: {}, 48: {}, 96: {}}
	allowedSortBy  = map[string]struct{}{"added": {}, "favorite": {}, "id": {}, "latest_update_date": {}, "missing": {}, "name": {}, "region": {}, "release_date": {}, "size": {}, "type": {}, "duration": {}, "score": {}, "folder": {}, "check": {}, "players": {}, SORT_PLAYED: {}, SORT_PLAYED_RECENT: {}}
	allowedStatus  = map[string]struct{}{"": {}, STATUS_UPDATE: {}, STATUS_DLC: {}, STATUS_COMPLETE: {}, userdata.STATUS_WANTED: {}}
	allowedKind    = map[string]struct{}{"": {}, KIND_GAME: {}, KIND_DEMO: {}}
	allowedConsole = map[string]struct{}{"": {}, CONSOLE_SWITCH: {}, CONSOLE_SWITCH2: {}, CONSOLE_ALL: {}}
	allowedExtra   = map[string]struct{}{"": {}, EXTRA_NO_COVER: {}, EXTRA_UNKNOWN: {}, EXTRA_RECENT: {}, EXTRA_FAVORITES: {}, EXTRA_CHEATS: {}, EXTRA_CHEATS_OTHER: {}, EXTRA_FIRMWARE: {}}
	regionPattern  = regexp.MustCompile(`^[A-Z]{2,4}$`)
)

// columnsCookie is the cookie in which a page of cards remembers how many cards fit in a row.
const columnsCookie = "slm-columns"

// recsCookie is the cookie in which the Library and the Missing games remember that the games
// they recommend were opened: they stay open on the next pages.
const recsCookie = "slm-recs"

// viewCookie is the cookie in which the browser tells how the Library is seen: "table" for the
// table, else covers, large or small.
const viewCookie = "slm-view"

// FitColumns rounds the cards per page up to whole rows of the columns the browser shows,
// so the last row of a full page has no gap: 24 cards are 25 on 5 columns, 28 on 7.
func (f *TitleItemFilter) FitColumns(columns int) {
	f.ChosenPerPage = f.PerPage
	if columns < 2 || columns > 12 {
		return
	}
	f.PerPage = (f.PerPage + columns - 1) / columns * columns
}

// chosenPerPage is the per page the user chose, which links keep.
func (f *TitleItemFilter) chosenPerPage() int {
	if f.ChosenPerPage > 0 {
		return f.ChosenPerPage
	}
	return f.PerPage
}

// SelectedPerPage is the choice of the per page menu.
func (f *TitleItemFilter) SelectedPerPage() int {
	return f.chosenPerPage()
}

// Normalize replaces invalid values coming from the query string with the defaults.
func (f *TitleItemFilter) Normalize() {
	f.Keyword = strings.TrimSpace(f.Keyword)
	if f.Page < 1 {
		f.Page = 1
	}
	if _, ok := allowedPerPage[f.PerPage]; !ok {
		f.PerPage = 24
	}
	if _, ok := allowedSortBy[f.SortBy]; !ok {
		f.SortBy = "name"
	}
	if f.SortOrder != "asc" && f.SortOrder != "desc" {
		f.SortOrder = "asc"
	}
	if _, ok := allowedStatus[f.Status]; !ok {
		f.Status = ""
	}
	// the format is compared with the formats of the library, anything else matches nothing
	f.Format = joinChoices(f.Format, func(format string) string {
		if format = strings.ToUpper(format); len(format) > 16 {
			return ""
		}
		return format
	})
	f.Emulators = cleanEmulators(f.Emulators)
	f.Check = joinChoices(f.Check, cleanCheck)
	if _, ok := allowedKind[f.Kind]; !ok {
		f.Kind = ""
	}
	if _, ok := allowedConsole[f.Console]; !ok {
		f.Console = ""
	}
	if _, ok := allowedExtra[f.Extra]; !ok {
		f.Extra = ""
	}
	f.Collection = userdata.CleanCollectionName(f.Collection)
	if f.WithMissing != "0" {
		f.WithMissing = ""
	}
	f.Genre = joinChoices(f.Genre, func(genre string) string {
		if !knownGenreSet[genre] {
			return ""
		}
		return genre
	})
	f.Publisher = cleanPublisher(f.Publisher)
	if f.Players != "1" && f.Players != "2" && f.Players != "4" {
		f.Players = ""
	}
	if f.Score != "70" && f.Score != "80" && f.Score != "90" {
		f.Score = ""
	}
	f.GameLanguage = joinChoices(f.GameLanguage, func(language string) string {
		if _, ok := gameLanguageNames[strings.ToLower(language)]; !ok {
			return ""
		}
		return strings.ToLower(language)
	})
	f.Play = joinChoices(f.Play, func(play string) string {
		if _, ok := userdata.PlayStateLooks[play]; !ok && play != "none" {
			return ""
		}
		return play
	})
	f.Region = joinChoices(f.Region, func(region string) string {
		if region = strings.ToUpper(region); !regionPattern.MatchString(region) {
			return ""
		}
		return region
	})
	f.Folder = joinChoices(f.Folder, func(folder string) string {
		if folder = strings.ToLower(folder); !folderIdPattern.MatchString(folder) {
			return ""
		}
		return folder
	})
	if f.List != CATALOGUE_MISSING {
		f.List = ""
	}
	if !onConsolePattern.MatchString(f.OnConsole) {
		f.OnConsole = ""
	}
}

// Active reports whether the items are filtered by a keyword, a status, a format or another
// library filter.
func (f *TitleItemFilter) Active() bool {
	return f.Keyword != "" || f.Status != "" || f.Format != "" || f.Emulators != "" || f.Check != "" || f.Kind != "" || f.Console != "" || f.Region != "" || f.Extra != "" || f.Collection != "" || f.Play != "" || f.Folder != "" || f.OnConsole != ""
}

// Filters reports whether the Library shows only some of its games: what a smart collection
// keeps.
func (f *TitleItemFilter) Filters() bool {
	return f.Active() || f.Genre != "" || f.Players != "" || f.GameLanguage != "" || f.Score != "" || f.Publisher != ""
}

// Plain reports whether the first page is shown without any filter (in any view of the Library).
func (f *TitleItemFilter) Plain() bool {
	return !f.Active() && f.Genre == "" && f.Players == "" && f.GameLanguage == "" && f.Score == "" && f.Publisher == "" && f.Page <= 1
}

// RecsOpen reports whether the recommendations were left open (recsCookie).
func (f *TitleItemFilter) RecsOpen() bool {
	return f.recsOpen
}

// TableView reports whether the Library is seen as a table (viewCookie): the page has the table
// and not the covers, else the covers and not the table, each being most of the page.
func (f *TitleItemFilter) TableView() bool {
	return f.tableView
}

// ShowsMissing reports whether the Library shows the games it does not have too: All, its view
// by default, and not My games.
func (f *TitleItemFilter) ShowsMissing() bool {
	return f.WithMissing != "0"
}

// SecondaryCount is the number of library filters set besides the keyword and the status:
// collection, kind, region, format and the others.
func (f *TitleItemFilter) SecondaryCount() int {
	count := 0
	for _, value := range []string{f.Collection, f.Kind, f.Console, f.Region, f.Format, f.Emulators, f.Check, f.Extra, f.Genre, f.Players, f.GameLanguage, f.Play, f.Score, f.Folder, f.Publisher, f.OnConsole} {
		if value != "" {
			count++
		}
	}
	return count
}

// query returns the query string of the filter, with the given values replaced; an empty
// value removes the parameter. Changing a filter goes back to the first page.
func (f *TitleItemFilter) query(replace ...string) url.Values {
	values := url.Values{}
	values.Set("q", f.Keyword)
	values.Set("status", f.Status)
	values.Set("format", strings.ToLower(f.Format))
	values.Set("emulators", f.Emulators)
	values.Set("check", f.Check)
	values.Set("kind", f.Kind)
	values.Set("console", f.Console)
	values.Set("region", strings.ToLower(f.Region))
	values.Set("extra", f.Extra)
	values.Set("collection", f.Collection)
	values.Set("kind_of_issue", f.IssueKind)
	values.Set("missing", f.WithMissing)
	values.Set("genre", f.Genre)
	values.Set("publisher", f.Publisher)
	values.Set("players", f.Players)
	values.Set("languages", f.GameLanguage)
	values.Set("play", f.Play)
	values.Set("score", f.Score)
	values.Set("folder", f.Folder)
	values.Set("on_console", f.OnConsole)
	values.Set("list", f.List)
	values.Set("per_page", strconv.Itoa(f.chosenPerPage()))
	values.Set("sort_by", f.SortBy)
	values.Set("sort_order", f.SortOrder)
	values.Set("page", strconv.Itoa(f.Page))
	for i := 0; i+1 < len(replace); i += 2 {
		values.Set(replace[i], replace[i+1])
		if replace[i] != "page" {
			values.Set("page", "1")
		}
	}
	for key, value := range values {
		if len(value) == 0 || value[0] == "" || (key == "page" && value[0] == "1") {
			values.Del(key)
		}
	}
	return values
}

// hiddenFields writes the filter as the hidden fields of a form that changes a part of it (the
// search and the order, the per page), so every other filter is kept. own are the fields the
// form has itself; the page is left out, as a new search or order starts on the first one.
func (f *TitleItemFilter) hiddenFields(own ...string) template.HTML {
	values := f.query()
	values.Del("page")
	for _, name := range own {
		values.Del(name)
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	var fields strings.Builder
	for _, name := range names {
		fields.WriteString(`<input type="hidden" name="` + html.EscapeString(name) + `" value="` + html.EscapeString(values.Get(name)) + `">`)
	}
	return template.HTML(fields.String())
}

// searchIn prepares the keyword for the items of a list before MatchesItem: a typing mistake
// is forgiven only when no item has the words as they are typed (see search.Query.Narrow).
func (f *TitleItemFilter) searchIn(items sortedItems) {
	if f.Keyword == "" {
		return
	}
	f.search = search.NewQuery(f.Keyword)
	f.search.Narrow(items.Len(), func(i int) string { return items.At(i).searchKey })
}

// MatchesItem reports whether the title ID or one of the names of an item contains the
// keyword (case insensitive). Items of a sorted list are checked without allocating; the list
// is first given to searchIn.
func (f *TitleItemFilter) MatchesItem(item *TitleItem) bool {
	if f.Keyword == "" {
		return true
	}
	if item.searchKey == "" {
		return f.Matches(item.Id, item.Name, item.OriginalName)
	}
	if f.search == nil {
		f.search = search.NewQuery(f.Keyword)
	}
	return f.search.Matches(item.searchKey, item.searchWords)
}

// Matches reports whether the title ID or one of the names contains the keyword (case insensitive).
func (f *TitleItemFilter) Matches(id string, names ...string) bool {
	if f.Keyword == "" {
		return true
	}
	keyword := strings.ToLower(f.Keyword)
	if strings.Contains(strings.ToLower(id), keyword) {
		return true
	}
	for _, name := range names {
		if strings.Contains(strings.ToLower(name), keyword) {
			return true
		}
	}
	return false
}

type TitleItemById []TitleItem
type TitleItemByLatestUpdateDate []TitleItem
type TitleItemByMissingLen []TitleItem
type TitleItemByName []TitleItem
type TitleItemByRegion []TitleItem
type TitleItemByReleaseDate []TitleItem
type TitleItemByType []TitleItem
type TitleItemByFavorite []TitleItem
type TitleItemBySize []TitleItem

// TitleItemByFolder sorts by the name of the folder of the games, then by their names.
type TitleItemByFolder []TitleItem

func (a TitleItemByFolder) Len() int      { return len(a) }
func (a TitleItemByFolder) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByFolder) Less(i, j int) bool {
	if a[i].folderName == a[j].folderName {
		return lessName(a[i], a[j])
	}
	return a[i].folderName < a[j].folderName
}

func (a TitleItemByFavorite) Len() int      { return len(a) }
func (a TitleItemByFavorite) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByFavorite) Less(i, j int) bool {
	if a[i].Favorite != a[j].Favorite {
		return a[i].Favorite
	}
	return lessName(a[i], a[j])
}

type TitleItemByAdded []TitleItem

// TitleItemByDuration sorts by the time to beat; games without one go last, whatever the order.
type TitleItemByDuration []TitleItem

func (a TitleItemByDuration) Len() int      { return len(a) }
func (a TitleItemByDuration) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByDuration) Less(i, j int) bool {
	if a[i].TimeToBeat == a[j].TimeToBeat {
		return lessName(a[i], a[j])
	}
	return a[i].TimeToBeat < a[j].TimeToBeat
}

// TitleItemByPlayers sorts by how many can play on the same console; games that do not tell it go
// last, whatever the order.
type TitleItemByPlayers []TitleItem

func (a TitleItemByPlayers) Len() int      { return len(a) }
func (a TitleItemByPlayers) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByPlayers) Less(i, j int) bool {
	if a[i].Players == a[j].Players {
		return lessName(a[i], a[j])
	}
	return a[i].Players < a[j].Players
}

// TitleItemByScore sorts by the score; games without one go last, whatever the order.
type TitleItemByScore []TitleItem

func (a TitleItemByScore) Len() int      { return len(a) }
func (a TitleItemByScore) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByScore) Less(i, j int) bool {
	if a[i].Score == a[j].Score {
		return lessName(a[i], a[j])
	}
	return a[i].Score < a[j].Score
}

func (a TitleItemBySize) Len() int      { return len(a) }
func (a TitleItemBySize) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemBySize) Less(i, j int) bool {
	if a[i].Size == a[j].Size {
		return lessName(a[i], a[j])
	}
	return a[i].Size < a[j].Size
}

func (a TitleItemByAdded) Len() int      { return len(a) }
func (a TitleItemByAdded) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByAdded) Less(i, j int) bool {
	if a[i].Added.Equal(a[j].Added) {
		return lessName(a[i], a[j])
	}
	return a[i].Added.Before(a[j].Added)
}

func (a TitleItemById) Len() int      { return len(a) }
func (a TitleItemById) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemById) Less(i, j int) bool {
	return a[i].Id < a[j].Id
}

func (a TitleItemByLatestUpdateDate) Len() int      { return len(a) }
func (a TitleItemByLatestUpdateDate) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByLatestUpdateDate) Less(i, j int) bool {
	if a[i].LatestUpdateDate == a[j].LatestUpdateDate {
		return lessName(a[i], a[j])
	}

	return a[i].LatestUpdateDate.Before(a[j].LatestUpdateDate)
}

func (a TitleItemByMissingLen) Len() int      { return len(a) }
func (a TitleItemByMissingLen) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByMissingLen) Less(i, j int) bool {
	if len(a[i].MissingDLC) == len(a[j].MissingDLC) {
		return lessName(a[i], a[j])
	}

	return len(a[i].MissingDLC) < len(a[j].MissingDLC)
}

func (a TitleItemByName) Len() int      { return len(a) }
func (a TitleItemByName) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByName) Less(i, j int) bool {
	return lessName(a[i], a[j])
}

// sortName is a name as it is sorted: without case, and without the quotes and signs some
// Names start with ("GAME", #Game, [Game]).
func sortName(name string) string {
	trimmed := strings.TrimLeftFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if trimmed == "" {
		trimmed = name
	}
	return strings.ToLower(trimmed)
}

func lessName(a, b TitleItem) bool {
	nameA, nameB := a.sortKey, b.sortKey
	if nameA == "" || nameB == "" {
		nameA, nameB = sortName(a.Name), sortName(b.Name)
	}
	if nameA == nameB {
		return a.Id < b.Id
	}
	return nameA < nameB
}

func (a TitleItemByRegion) Len() int      { return len(a) }
func (a TitleItemByRegion) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByRegion) Less(i, j int) bool {
	if a[i].Region == a[j].Region {
		return lessName(a[i], a[j])
	}

	return a[i].Region < a[j].Region
}

func (a TitleItemByReleaseDate) Len() int      { return len(a) }
func (a TitleItemByReleaseDate) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByReleaseDate) Less(i, j int) bool {
	if a[i].ReleaseDate == a[j].ReleaseDate {
		return lessName(a[i], a[j])
	}

	return a[i].ReleaseDate.Before(a[j].ReleaseDate)
}

func (a TitleItemByType) Len() int      { return len(a) }
func (a TitleItemByType) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByType) Less(i, j int) bool {
	if a[i].Type == a[j].Type {
		return lessName(a[i], a[j])
	}

	return a[i].Type < a[j].Type
}

func sortItems(filter *TitleItemFilter, items []TitleItem) error {
	var data sort.Interface

	switch filter.SortBy {
	case "id":
		data = TitleItemById(items)
	case "latest_update_date":
		data = TitleItemByLatestUpdateDate(items)
	case "missing":
		data = TitleItemByMissingLen(items)
	case "name":
		data = TitleItemByName(items)
	case "region":
		data = TitleItemByRegion(items)
	case "release_date":
		// the games without a date (unknown to the titles database) go last in both orders, not
		// first of the oldest
		known := items[:0:0]
		unknown := []TitleItem{}
		for _, item := range items {
			if !item.ReleaseDate.IsZero() {
				known = append(known, item)
			} else {
				unknown = append(unknown, item)
			}
		}
		var sorter sort.Interface = TitleItemByReleaseDate(known)
		if filter.SortOrder == "desc" {
			sorter = sort.Reverse(sorter)
		}
		sort.Stable(sorter)
		sort.Sort(TitleItemByName(unknown))
		copy(items, append(known, unknown...))
		return nil
	case "type":
		data = TitleItemByType(items)
	case "size":
		data = TitleItemBySize(items)
	case "added":
		data = TitleItemByAdded(items)
	case "favorite":
		data = TitleItemByFavorite(items)
	case SORT_PLAYED, SORT_PLAYED_RECENT:
		// by name: the time played is of each user, and orders the games taken (see sortByPlay)
		sort.Stable(TitleItemByName(items))
		return nil
	case "folder":
		// the games without a folder (not in the library, or marked as owned without a file) go
		// last in both orders
		known := items[:0:0]
		unknown := []TitleItem{}
		for _, item := range items {
			if item.folderName != "" {
				known = append(known, item)
			} else {
				unknown = append(unknown, item)
			}
		}
		var sorter sort.Interface = TitleItemByFolder(known)
		if filter.SortOrder == "desc" {
			sorter = sort.Reverse(sorter)
		}
		sort.Sort(sorter)
		sort.Sort(TitleItemByName(unknown))
		copy(items, append(known, unknown...))
		return nil
	case "check":
		// the games not in the library, which nothing checked, go last in both orders
		known := items[:0:0]
		unknown := []TitleItem{}
		for _, item := range items {
			if !item.Missing && !item.NoFile {
				known = append(known, item)
			} else {
				unknown = append(unknown, item)
			}
		}
		var sorter sort.Interface = TitleItemByCheck(known)
		if filter.SortOrder == "desc" {
			sorter = sort.Reverse(sorter)
		}
		sort.Sort(sorter)
		sort.Sort(TitleItemByName(unknown))
		copy(items, append(known, unknown...))
		return nil
	case "duration", "score", "players":
		// the games without a time, a score or a number of players go last in both orders
		known := items[:0:0]
		unknown := []TitleItem{}
		for _, item := range items {
			if (filter.SortBy == "duration" && item.TimeToBeat > 0) || (filter.SortBy == "score" && item.Score > 0) ||
				(filter.SortBy == "players" && item.Players > 0) {
				known = append(known, item)
			} else {
				unknown = append(unknown, item)
			}
		}
		var sorter sort.Interface = TitleItemByDuration(known)
		switch filter.SortBy {
		case "score":
			sorter = TitleItemByScore(known)
		case "players":
			sorter = TitleItemByPlayers(known)
		}
		if filter.SortOrder == "desc" {
			sorter = sort.Reverse(sorter)
		}
		sort.Sort(sorter)
		sort.Sort(TitleItemByName(unknown))
		copy(items, append(known, unknown...))
		return nil
	default:
		return errors.New("Unknown value for parameter sort_by")
	}

	if filter.SortOrder == "desc" {
		data = sort.Reverse(data)
	} else if filter.SortOrder != "asc" {
		return errors.New("Unknown value for parameter sort_order")
	}

	sort.Stable(data)

	return nil
}

// maxPublisher is the longest publisher a filter takes.
const maxPublisher = 200

// maxPublishers is the most publishers a filter takes at once.
const maxPublishers = 50

// publisherSeparator joins the publishers chosen together in the filter (#214): a sign that the
// names of the publishers do not have.
const publisherSeparator = "|"

// cleanPublisher is the publishers as a filter takes them: each one on one line, without spaces
// around and not too long, without the same one twice (whatever the case of its letters), joined
// by publisherSeparator.
func cleanPublisher(publisher string) string {
	return strings.Join(splitPublishers(publisher), publisherSeparator)
}

// splitPublishers is the publishers chosen in a filter, cleaned (see cleanPublisher).
func splitPublishers(publisher string) []string {
	var chosen []string
	seen := map[string]bool{}
	for _, name := range strings.Split(publisher, publisherSeparator) {
		name = strings.Join(strings.Fields(name), " ")
		if runes := []rune(name); len(runes) > maxPublisher {
			name = string(runes[:maxPublisher])
		}
		key := strings.ToLower(name)
		if name == "" || seen[key] || len(chosen) == maxPublishers {
			continue
		}
		seen[key] = true
		chosen = append(chosen, name)
	}
	return chosen
}

// publisherMatches tells whether a game of a publisher is taken by the publishers chosen ("" for
// any): by one of them, whatever the case of its letters.
func publisherMatches(publisher string, chosen string) bool {
	if chosen == "" {
		return true
	}
	publisher = strings.Join(strings.Fields(publisher), " ")
	for _, name := range strings.Split(chosen, publisherSeparator) {
		if strings.EqualFold(publisher, name) {
			return true
		}
	}
	return false
}

// Publishers is the publishers chosen in the filter, one by one.
func (f *TitleItemFilter) Publishers() []string {
	return splitPublishers(f.Publisher)
}

// PublisherChosen reports whether a publisher is one of the publishers chosen in the filter.
func (f *TitleItemFilter) PublisherChosen(name string) bool {
	return f.Publisher != "" && publisherMatches(name, f.Publisher)
}

// PublisherToggled is the publishers of the filter with a publisher added, or taken away when it
// was chosen: what a click on that publisher leaves.
func (f *TitleItemFilter) PublisherToggled(name string) string {
	var chosen []string
	found := false
	for _, publisher := range f.Publishers() {
		if publisherMatches(name, publisher) {
			found = true
			continue
		}
		chosen = append(chosen, publisher)
	}
	if !found {
		chosen = append(chosen, name)
	}
	return cleanPublisher(strings.Join(chosen, publisherSeparator))
}

// choiceSeparator joins the values chosen together in a filter that takes several, as the
// publishers do (#214): genres, regions, languages, formats, file checks, folders and how the games
// go (#242). None of their values has it.
const choiceSeparator = "|"

// maxChoices is the most values a filter takes at once.
const maxChoices = 50

// splitChoices is the values of a filter that takes several, each one cleaned by clean (which
// gives "" for a value it does not take), without repeats.
func splitChoices(value string, clean func(string) string) []string {
	chosen := []string{}
	seen := map[string]bool{}
	for _, part := range strings.Split(value, choiceSeparator) {
		part = clean(strings.TrimSpace(part))
		key := strings.ToLower(part)
		if part == "" || seen[key] || len(chosen) == maxChoices {
			continue
		}
		seen[key] = true
		chosen = append(chosen, part)
	}
	return chosen
}

// joinChoices is the values of a filter that takes several, cleaned (see splitChoices), as the
// filter keeps them.
func joinChoices(value string, clean func(string) string) string {
	return strings.Join(splitChoices(value, clean), choiceSeparator)
}

// choices is the values chosen in a filter that takes several, as it keeps them.
func choices(chosen string) []string {
	if chosen == "" {
		return nil
	}
	return strings.Split(chosen, choiceSeparator)
}

// hasChoice reports whether a value is one of the values chosen in a filter.
func hasChoice(chosen string, value string) bool {
	for _, choice := range choices(chosen) {
		if strings.EqualFold(choice, value) {
			return true
		}
	}
	return false
}

// choiceTakes reports whether a filter that takes several values takes a game with that value:
// when nothing is chosen, or the value is one of those chosen.
func choiceTakes(chosen string, value string) bool {
	return chosen == "" || hasChoice(chosen, value)
}

// choiceTakesAny reports whether a filter that takes several values takes a game with those
// values (its genres, its languages): when nothing is chosen, or one of them is chosen.
func choiceTakesAny(chosen string, values []string) bool {
	if chosen == "" {
		return true
	}
	for _, value := range values {
		if hasChoice(chosen, value) {
			return true
		}
	}
	return false
}

// toggledChoice is the values of a filter with a value added, or taken away when it was chosen:
// what a click on that value leaves.
func toggledChoice(chosen string, value string) string {
	kept := []string{}
	found := false
	for _, choice := range choices(chosen) {
		if strings.EqualFold(choice, value) {
			found = true
			continue
		}
		kept = append(kept, choice)
	}
	if !found && len(kept) < maxChoices {
		kept = append(kept, value)
	}
	return strings.Join(kept, choiceSeparator)
}

// choiceField is the value of the filter of a parameter that takes several values ("" for the
// others).
func (f *TitleItemFilter) choiceField(param string) string {
	switch param {
	case "genre":
		return f.Genre
	case "region":
		return f.Region
	case "languages":
		return f.GameLanguage
	case "format":
		return f.Format
	case "check":
		return f.Check
	case "folder":
		return f.Folder
	case "play":
		return f.Play
	}
	return ""
}

// Chosen reports whether a value is chosen in the filter of a parameter (genre, region...).
func (f *TitleItemFilter) Chosen(param string, value string) bool {
	return hasChoice(f.choiceField(param), value)
}

// Toggled is the values of the filter of a parameter with a value added, or taken away when it
// was chosen: what a click on that value leaves.
func (f *TitleItemFilter) Toggled(param string, value string) string {
	return toggledChoice(f.choiceField(param), value)
}

// Choices is the values chosen in the filter of a parameter, one by one.
func (f *TitleItemFilter) Choices(param string) []string {
	return choices(f.choiceField(param))
}

// regionTakes reports whether the regions chosen take a game of a region, with copies of other
// regions (their codes, see regionCode): when none is chosen, or the game or a copy is of one.
func regionTakes(chosen string, region string, others []string) bool {
	if chosen == "" {
		return true
	}
	for _, choice := range choices(chosen) {
		if choice == REGION_NONE && region == "" && len(others) == 0 {
			return true
		}
		if strings.EqualFold(region, choice) || hasValue(others, regionCode(choice)) {
			return true
		}
	}
	return false
}

// REGION_NONE is the choice of the region filter for the games without a region, neither theirs
// nor one of a copy (#239).
const REGION_NONE = "NONE"

// sortedRegions are the regions found, in order, with REGION_NONE last.
func sortedRegions(found map[string]struct{}) []string {
	regions := make([]string, 0, len(found))
	none := false
	for region := range found {
		if region == REGION_NONE {
			none = true
			continue
		}
		regions = append(regions, region)
	}
	sort.Strings(regions)
	if none {
		regions = append(regions, REGION_NONE)
	}
	return regions
}

// TitleItemByCheck orders the games by what the file checks found of them (see checkRank), then
// by name.
type TitleItemByCheck []TitleItem

func (a TitleItemByCheck) Len() int      { return len(a) }
func (a TitleItemByCheck) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
func (a TitleItemByCheck) Less(i, j int) bool {
	if a[i].checkRank() == a[j].checkRank() {
		return lessName(a[i], a[j])
	}
	return a[i].checkRank() < a[j].checkRank()
}
