package web

import (
	"strings"
	"sync"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/search"
	"github.com/dtrunk90/switch-library-manager-web/pagination"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// derivedCache keeps results computed from the library and the settings, such as the
// missing updates or the items of a page, until either changes. With a big library these
// take tens of milliseconds and are needed by every page (the navigation counts), so they
// are computed once instead of on every request.
type derivedCache struct {
	mutex           sync.Mutex
	stateVersion    uint64
	settingsVersion uint64
	// changed by invalidateDerived: values computed before are not kept
	generation uint64
	values     map[string]any
	// the day the values were computed: the DLC out and the upcoming games change with it
	day string
	// the values being computed: a request that needs one waits for it rather than computing
	// it too, as all the pages asked at once after a scan each built the same lists
	flights map[derivedKey]*derivedFlight
}

// derivedKey is a value for the library, the settings and the day it is computed for.
type derivedKey struct {
	name            string
	generation      uint64
	stateVersion    uint64
	settingsVersion uint64
	day             string
}

// derivedFlight is a value being computed; done is closed once it is.
type derivedFlight struct {
	done  chan struct{}
	value any
	// false when the computation failed (a panic): the requests that waited compute it themselves
	ok bool
}

// derivedDay is the day the cached values are for (2026-11-20).
var derivedDay = func() string { return time.Now().Format(time.DateOnly) }

// derived returns the cached value of name, computing it if the library or the settings
// changed since it was computed. Cached values are shared: callers must not modify them.
func (web *Web) derived(name string, compute func() any) any {
	stateVersion, settingsVersion, day := web.state.Version(), settings.Version(), derivedDay()

	cache := &web.cache
	cache.mutex.Lock()
	if cache.values == nil || cache.stateVersion != stateVersion || cache.settingsVersion != settingsVersion || cache.day != day {
		cache.values = map[string]any{}
		cache.stateVersion, cache.settingsVersion, cache.day = stateVersion, settingsVersion, day
	}
	if value, ok := cache.values[name]; ok {
		cache.mutex.Unlock()
		return value
	}
	generation := cache.generation
	// the same value for the same library and settings being computed already: waited for
	key := derivedKey{name: name, generation: generation, stateVersion: stateVersion, settingsVersion: settingsVersion, day: day}
	if flight, ok := cache.flights[key]; ok {
		cache.mutex.Unlock()
		<-flight.done
		if flight.ok {
			return flight.value
		}
		return compute()
	}
	if cache.flights == nil {
		cache.flights = map[derivedKey]*derivedFlight{}
	}
	flight := &derivedFlight{done: make(chan struct{})}
	cache.flights[key] = flight
	cache.mutex.Unlock()
	// the waiting requests go on whatever happens to the computation
	defer func() {
		cache.mutex.Lock()
		delete(cache.flights, key)
		cache.mutex.Unlock()
		close(flight.done)
	}()

	// computed without the lock, so slow pages do not block each other
	value := compute()
	flight.value, flight.ok = value, true

	cache.mutex.Lock()
	// a value computed while the library or the settings changed may be outdated
	if cache.values != nil && cache.generation == generation && cache.day == day &&
		cache.stateVersion == stateVersion && cache.settingsVersion == settingsVersion &&
		web.state.Version() == stateVersion && settings.Version() == settingsVersion {
		cache.values[name] = value
	}
	cache.mutex.Unlock()
	return value
}

// derivedLatest is derived for a value kept in versions, family being the start of their names
// ("space:" of "space:12"): the older versions go once a newer one is asked for, instead of
// staying until the library or the settings change.
func (web *Web) derivedLatest(family string, name string, compute func() any) any {
	web.cache.mutex.Lock()
	for key := range web.cache.values {
		if key != name && strings.HasPrefix(key, family) {
			delete(web.cache.values, key)
		}
	}
	web.cache.mutex.Unlock()
	return web.derived(name, compute)
}

// sortedItems are the items of a list in an order: the items are shared by every order of the
// list, and order gives the position of each one in it. Callers must not modify the items.
type sortedItems struct {
	items []TitleItem
	order []int32
}

// Len is the number of items.
func (s sortedItems) Len() int { return len(s.order) }

// At is the item at position i of the order.
func (s sortedItems) At(i int) *TitleItem { return &s.items[s.order[i]] }

// sorted returns the cached items of a list (name) in the order of the filter. Filtering
// keeps the order, so each request only walks the sorted list instead of sorting it. The items
// are kept once for each list, with their keys for sorting and searching, and each order only
// as the positions of the items in it: a copy of the list for each order took more than a
// hundred megabytes with a big library.
func (web *Web) sorted(name string, filter *TitleItemFilter, build func() []TitleItem) sortedItems {
	return web.derived(name+"|"+filter.SortBy+"|"+filter.SortOrder, func() any {
		items := web.derived(name+"|keyed", func() any {
			all := web.derived(name, func() any { return build() }).([]TitleItem)
			// a copy: the unsorted list is shared, and searched without these keys
			items := append([]TitleItem(nil), all...)
			for i := range items {
				items[i].sortKey = sortName(items[i].Name)
				items[i].searchKey = search.Text(items[i].Id + " " + items[i].Name + " " + items[i].OriginalName)
				items[i].searchWords = strings.Fields(items[i].searchKey)
			}
			return items
		}).([]TitleItem)
		order, err := sortOrder(filter, items)
		if err != nil {
			web.sugarLogger.Error(err)
		}
		return sortedItems{items: items, order: order}
	}).(sortedItems)
}

// sortOrder gives the positions of the items in the order of the filter, as sortItems sorts them.
func sortOrder(filter *TitleItemFilter, items []TitleItem) ([]int32, error) {
	// sorted as a copy that is dropped once the positions are taken from it
	sorted := append([]TitleItem(nil), items...)
	for i := range sorted {
		sorted[i].position = int32(i)
	}
	err := sortItems(filter, sorted)
	order := make([]int32, len(sorted))
	for i := range sorted {
		order[i] = sorted[i].position
	}
	return order, err
}

// derivedCached gives a value of derived when it is computed for the library and the
// settings as they are, without computing it.
func (web *Web) derivedCached(name string) (any, bool) {
	stateVersion, settingsVersion := web.state.Version(), settings.Version()
	web.cache.mutex.Lock()
	defer web.cache.mutex.Unlock()
	if web.cache.values == nil || web.cache.stateVersion != stateVersion || web.cache.settingsVersion != settingsVersion || web.cache.day != derivedDay() {
		return nil, false
	}
	value, ok := web.cache.values[name]
	return value, ok
}

// invalidateDerived drops the cached results, after a change they do not follow
// automatically (e.g. a verification).
func (web *Web) invalidateDerived() {
	web.cache.mutex.Lock()
	web.cache.values = nil
	web.cache.generation++
	web.cache.mutex.Unlock()
}

// filterPage returns the page of the sorted items that match the keyword of the filter.
func (web *Web) filterPage(filter *TitleItemFilter, sorted sortedItems) ([]TitleItem, pagination.Pagination) {
	if filter.Keyword == "" {
		p := pagination.Calculate(filter.Page, filter.PerPage, sorted.Len())
		// a copy of the page, so the cached list is never shared with a template
		items := make([]TitleItem, 0, p.End-p.Start)
		for index := p.Start; index < p.End; index++ {
			items = append(items, *sorted.At(index))
		}
		return items, p
	}
	// positions of the matching items: only the shown page is copied
	matched := make([]int, 0, sorted.Len())
	filter.searchIn(sorted)
	for index := 0; index < sorted.Len(); index++ {
		if filter.MatchesItem(sorted.At(index)) {
			matched = append(matched, index)
		}
	}
	p := pagination.Calculate(filter.Page, filter.PerPage, len(matched))
	items := make([]TitleItem, 0, p.End-p.Start)
	for _, index := range matched[p.Start:p.End] {
		items = append(items, *sorted.At(index))
	}
	return items, p
}
