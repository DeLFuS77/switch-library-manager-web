package web

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
)

// TablePart is one title of a game of the Library in the table (#240), shown in a row under the
// game when it is opened: the game itself, an update or a DLC, with its own region, file and what
// the file checks found of it.
type TablePart struct {
	// PART_GAME, PART_UPDATE or PART_DLC
	Kind    string
	Id      string
	Name    string
	Version string
	Region  string
	Format  string
	Size    int64
	Check   string
	// the title is in the file of the game (a file with several titles): its size is the game's
	SameFile bool
}

// withTableParts gives the games of the shown page of the Library that have more than one title
// (the game with its updates or DLC) their titles, for the table: only the page, as each needs the
// file checks.
func (web *Web) withTableParts(items []TitleItem, lang string) {
	switchDB, localDB := web.state.get()
	if localDB == nil {
		return
	}
	var checks *fileChecks
	for index := range items {
		item := &items[index]
		if item.Missing || item.NoFile {
			continue
		}
		prefix, err := db.TitleIDPrefix(item.Id)
		if err != nil {
			continue
		}
		local := localDB.TitlesMap[prefix]
		if local == nil || !local.BaseExist || local.File.Metadata == nil || len(local.Updates)+len(local.Dlc) == 0 {
			continue
		}
		if checks == nil {
			checks = web.libraryChecks(localDB)
		}
		var title *db.SwitchTitle
		if switchDB != nil {
			title = switchDB.TitlesMap[prefix]
		}
		item.Parts = tableParts(switchDB, title, local, item, checks, lang)
	}
}

// tableParts are the titles of a game of the library: the game, its updates from the oldest and
// its DLC by name.
func tableParts(switchDB *db.SwitchTitlesDB, title *db.SwitchTitle, local *db.SwitchGameFiles, item *TitleItem, checks *fileChecks, lang string) []TablePart {
	gamePath := checkPath(local.File.ExtendedInfo)
	part := func(kind string, info db.SwitchFileInfo) TablePart {
		p := TablePart{Kind: kind, Region: item.Region, Format: partFormat(info.ExtendedInfo.FileName)}
		if info.Metadata != nil {
			p.Id = strings.ToUpper(info.Metadata.TitleId)
		}
		switch check := checks.title(info); {
		case check.State != "":
			p.Check = check.State
		case !checks.checked(info.ExtendedInfo):
			p.Check = CHECK_UNCHECKED
		}
		if kind != PART_GAME && checkPath(info.ExtendedInfo) == gamePath {
			p.SameFile = true
		} else {
			p.Size = info.ExtendedInfo.Size
		}
		if info.Metadata != nil && info.Metadata.StoredSize > 0 {
			p.Size, p.SameFile = info.Metadata.StoredSize, false
		}
		return p
	}

	game := part(PART_GAME, local.File)
	game.Name = item.Name
	if local.File.Metadata.Ncap != nil {
		game.Version = local.File.Metadata.Ncap.DisplayVersion
	}
	parts := []TablePart{game}

	versions := slices.Sorted(func(yield func(int) bool) {
		for version := range local.Updates {
			if !yield(version) {
				return
			}
		}
	})
	for _, version := range versions {
		info := local.Updates[version]
		update := part(PART_UPDATE, info)
		update.Version = "v" + strconv.Itoa(version)
		if info.Metadata != nil && info.Metadata.Ncap != nil && info.Metadata.Ncap.DisplayVersion != "" {
			update.Version = info.Metadata.Ncap.DisplayVersion + " (v" + strconv.Itoa(version) + ")"
		}
		parts = append(parts, update)
	}

	dlcs := []TablePart{}
	for id, info := range local.Dlc {
		dlc := part(PART_DLC, info)
		if dlc.Id == "" {
			dlc.Id = strings.ToUpper(id)
		}
		fallback := dlc.Id
		if title != nil {
			if attributes, ok := title.Dlc[id]; ok {
				if attributes.Name != "" {
					fallback = attributes.Name
				}
				if attributes.Region != "" {
					dlc.Region = attributes.Region
				}
			}
		}
		dlc.Name = titleName(switchDB, lang, dlc.Id, fallback)
		if dlc.Name == "" {
			dlc.Name = dlc.Id
		}
		if info.Metadata != nil {
			dlc.Version = "v" + strconv.Itoa(info.Metadata.Version)
		}
		dlcs = append(dlcs, dlc)
	}
	slices.SortFunc(dlcs, func(a, b TablePart) int {
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return strings.Compare(a.Id, b.Id)
	})
	return append(parts, dlcs...)
}

// partFormat is the format of the file of a title, by its extension.
func partFormat(name string) string {
	return strings.ToUpper(strings.TrimPrefix(filepath.Ext(name), "."))
}

// MixedRegions tells whether the titles of a game in the table are of more than one region.
func (t TitleItem) MixedRegions() bool {
	for _, part := range t.Parts {
		if part.Region != "" && part.Region != t.Region {
			return true
		}
	}
	return false
}

// ShopDetails is what the table of Missing ones and of the Wishlist (#263) shows of a game one
// does not have, beyond its card: the newest update the titles database knows, the size of the
// game in the shop, whether it is out yet and when it was put on the wishlist.
type ShopDetails struct {
	LatestUpdate int
	Size         int64
	Upcoming     bool
	WishedAt     time.Time
}

// withMissingTableDetails gives the games of the shown page of Missing ones or of the Wishlist
// what the table shows of them: only the page, the list itself keeps its cards light.
func (web *Web) withMissingTableDetails(items []TitleItem, now time.Time) {
	switchDB, _ := web.state.get()
	wishedAt := map[string]time.Time{}
	for _, wish := range web.wishes().Wishes() {
		wishedAt[strings.ToUpper(wish.Id)] = wish.Added
	}
	today := dateNumber(now)
	for index := range items {
		item := &items[index]
		details := &ShopDetails{WishedAt: wishedAt[item.Id]}
		// a game without a date may be out or not: only one dated later than today is upcoming
		details.Upcoming = !item.ReleaseDate.IsZero() && dateNumber(item.ReleaseDate) > today
		if switchDB != nil {
			if prefix, err := db.TitleIDPrefix(item.Id); err == nil {
				if title := switchDB.TitlesMap[prefix]; title != nil {
					details.Size = int64(title.Attributes.Size)
					for version := range title.Updates {
						details.LatestUpdate = max(details.LatestUpdate, version)
					}
				}
			}
		}
		item.Shop = details
	}
}
