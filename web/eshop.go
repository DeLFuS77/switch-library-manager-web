package web

import (
	"strconv"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/db"
)

// The page of a game in the eShop of each region, from its NSUID in the stores of every region
// (titles.regions.json), #218. A store opens a page of its own NSUIDs only.

// EshopLink is the page of a title in the eShop of a zone.
type EshopLink struct {
	// the zone (EU) and its name, which the interface translates (Europe)
	Zone     string
	ZoneName string
	// the flag of the country of the store
	Flag string
	Url  string
}

// EshopLinks are the pages of a title in the eShop: the one of the region the user prefers first,
// and the ones of the other regions.
type EshopLinks struct {
	Main   EshopLink
	Others []EshopLink
}

// eshopUrl is the page of a title in a store: https://ec.nintendo.com/GB/en/titles/70010000012345,
// or https://ec.nintendo.com/GB/en/aocs/70050000012345 for a DLC.
// Korea has a store of its own: https://store.nintendo.co.kr/70010000012345.
func eshopUrl(store db.EshopStore) string {
	if store.Country() == "KR" {
		return "https://store.nintendo.co.kr/" + strconv.FormatUint(store.NsuId, 10)
	}
	page := "/titles/"
	// a DLC (its store ID starts with 7005) has its page under aocs, not titles (#218)
	if store.NsuId/10_000_000_000 == 7005 {
		page = "/aocs/"
	}
	return "https://ec.nintendo.com/" + store.Country() + "/" + store.Language() + page +
		strconv.FormatUint(store.NsuId, 10)
}

// zoneName is the name of a zone of regionZones, untranslated.
func zoneName(zone string) string {
	for _, known := range regionZones {
		if known.Code == zone {
			return known.Name
		}
	}
	return zone
}

// eshopLinks are the pages of a title in the stores it is in: the one of the first preferred
// region of Settings ("EU,JP,US") that has it, else of the region of the title in the database,
// else of the first zone that has it; nil when it is in none.
func eshopLinks(stores []db.EshopStore, preferredRegion string, titleRegion string) *EshopLinks {
	if len(stores) == 0 {
		return nil
	}
	byZone := map[string]db.EshopStore{}
	for _, store := range stores {
		zone := regionZone(store.Country())
		if _, ok := byZone[zone]; !ok && zone != "" && store.NsuId != 0 {
			byZone[zone] = store
		}
	}
	order := preferredZones(preferredRegion)
	if zone := regionZone(titleRegion); zone != "" && !hasValue(order, zone) {
		order = append(order, zone)
	}
	for _, zone := range regionZones {
		if !hasValue(order, zone.Code) {
			order = append(order, zone.Code)
		}
	}
	links := []EshopLink{}
	for _, zone := range order {
		if store, ok := byZone[zone]; ok {
			links = append(links, EshopLink{Zone: zone, ZoneName: zoneName(zone), Flag: strings.ToLower(store.Country()), Url: eshopUrl(store)})
		}
	}
	if len(links) == 0 {
		return nil
	}
	return &EshopLinks{Main: links[0], Others: links[1:]}
}
