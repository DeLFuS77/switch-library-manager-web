package web

import (
	"encoding/hex"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// The marks of the file check on the games (#232): whether a title (the game, an update, a DLC)
// has an NCA not signed by Nintendo (modified) or damaged data (corrupted), from what the checks
// found and keep in verify.json; nothing is read again. A file holds one title or several (the
// game with its update and DLC, a NUP): an NCA is the title's whose metadata lists it. What
// cannot be told of one title (the metadata NCA of each title, the parts of a NUP or a .nx, a
// damage told without its NCA) marks every title of the file, as found in the file without
// knowing in which of its titles.

// the choices of the filter File check of the Library, and the marks of a title
const (
	CHECK_MODIFIED  = "modified"
	CHECK_CORRUPTED = "corrupted"
	CHECK_UNCHECKED = "unchecked"
)

// cleanCheck is the filter File check as the Library takes it: one of its choices, else "".
func cleanCheck(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value != CHECK_MODIFIED && value != CHECK_CORRUPTED && value != CHECK_UNCHECKED {
		return ""
	}
	return value
}

// TitleCheck is what the checks found of one title: CHECK_MODIFIED, CHECK_CORRUPTED or "", and
// whether it was found in the file the title is in without knowing in which of its titles.
type TitleCheck struct {
	State  string
	InFile bool
}

// fileChecks are the results of the checks the marks are made from, by the clean path of each
// file.
type fileChecks struct {
	// the files found damaged and why, and the names of the NCA files not signed by Nintendo
	damaged  map[string]string
	unsigned map[string][]string
	// the size each file had for its last result of the hashes and of the signatures: a file
	// of the library of another size is not checked yet (nil on the page of a game)
	hashed map[string]int64
	signed map[string]int64
	// of each file damaged or modified: the content IDs of all the titles it holds, and how many
	// titles it holds
	contents map[string]map[string]bool
	titles   map[string]int
}

// libraryChecks takes the results of the checks once, for every game of the library: only the
// files damaged or modified are looked at on the disk.
func (web *Web) libraryChecks(localDB *db.LocalSwitchFilesDB) *fileChecks {
	store := web.verifications()
	checks := &fileChecks{damaged: map[string]string{}, unsigned: map[string][]string{}}
	for path, reason := range store.damaged() {
		checks.damaged[filepath.Clean(path)] = reason
	}
	for path, names := range store.unsigned() {
		checks.unsigned[filepath.Clean(path)] = names
	}
	checks.hashed, checks.signed = store.checkedSizes()
	checks.index(localDB)
	return checks
}

// gameChecks takes the results of the checks of the files of one game, for its page: a file is
// looked at on the disk only when a check found it damaged or modified, once for all its titles.
func (web *Web) gameChecks(localDB *db.LocalSwitchFilesDB, local *db.SwitchGameFiles) *fileChecks {
	store := web.verifications()
	checks := &fileChecks{damaged: map[string]string{}, unsigned: map[string][]string{}}
	seen := map[string]bool{}
	look := func(file db.ExtendedFileInfo) {
		path := checkPath(file)
		if seen[path] {
			return
		}
		seen[path] = true
		reason, damaged, unsigned := store.flaggedNow(path)
		if damaged {
			checks.damaged[path] = reason
		}
		if len(unsigned) > 0 {
			checks.unsigned[path] = unsigned
		}
	}
	if local.BaseExist {
		look(local.File.ExtendedInfo)
	}
	for _, update := range local.Updates {
		look(update.ExtendedInfo)
	}
	for _, dlc := range local.Dlc {
		look(dlc.ExtendedInfo)
	}
	checks.index(localDB)
	return checks
}

// checkPath is the path of a file of the library as the results of the checks keep it.
func checkPath(file db.ExtendedFileInfo) string {
	return filepath.Clean(filepath.Join(file.BaseFolder, file.FileName))
}

// index notes the content IDs and the number of the titles of each file damaged or modified, from
// every game of the library: a file can hold titles of several games (a collection).
func (c *fileChecks) index(localDB *db.LocalSwitchFilesDB) {
	c.contents, c.titles = map[string]map[string]bool{}, map[string]int{}
	if len(c.damaged) == 0 && len(c.unsigned) == 0 || localDB == nil {
		return
	}
	add := func(info db.SwitchFileInfo) {
		path := checkPath(info.ExtendedInfo)
		if _, ok := c.damaged[path]; !ok {
			if _, ok := c.unsigned[path]; !ok {
				return
			}
		}
		c.titles[path]++
		ids := c.contents[path]
		if ids == nil {
			ids = map[string]bool{}
			c.contents[path] = ids
		}
		for id := range titleContents(info) {
			ids[id] = true
		}
	}
	for _, game := range localDB.TitlesMap {
		if game.BaseExist {
			add(game.File)
		}
		for _, update := range game.Updates {
			add(update)
		}
		for _, dlc := range game.Dlc {
			add(dlc)
		}
	}
}

// titleContents are the content IDs the metadata of a title lists, in lower case: none for a NUP
// or a .nx, whose metadata does not tell them.
func titleContents(info db.SwitchFileInfo) map[string]bool {
	ids := map[string]bool{}
	if info.Metadata == nil {
		return ids
	}
	for _, content := range info.Metadata.Contents {
		if id := strings.ToLower(content.ID); id != "" {
			ids[id] = true
		}
	}
	return ids
}

// ncaContentId is the content ID in the name of an NCA ("0123….ncz"), in lower case; "" when the
// name has none.
func ncaContentId(name string) string {
	id, _, _ := strings.Cut(strings.ToLower(filepath.Base(name)), ".")
	if len(id) != 32 {
		return ""
	}
	if _, err := hex.DecodeString(id); err != nil {
		return ""
	}
	return id
}

// damagedNcaPattern finds the first NCA a reason of a damaged file names
var damagedNcaPattern = regexp.MustCompile(`(?i)\b[0-9a-f]{32}(\.cnmt)?\.nc[az]\b`)

// damagedContent is the content ID of the NCA the reason of a damaged file names first; "" when
// it names none (a NUP, a file that ends too soon).
func damagedContent(reason string) string {
	return ncaContentId(damagedNcaPattern.FindString(reason))
}

// title is what the checks found of one title of the library, by the file it is in.
func (c *fileChecks) title(info db.SwitchFileInfo) TitleCheck {
	path := checkPath(info.ExtendedInfo)
	mine := titleContents(info)
	several := c.titles[path] > 1
	if reason, ok := c.damaged[path]; ok {
		id := damagedContent(reason)
		switch {
		case id != "" && mine[id]:
			return TitleCheck{State: CHECK_CORRUPTED}
		case id == "" || !c.contents[path][id]:
			return TitleCheck{State: CHECK_CORRUPTED, InFile: several}
		}
		// the damage is of another title of the file: this one may still be modified
	}
	own, unknown := false, false
	for _, name := range c.unsigned[path] {
		switch id := ncaContentId(name); {
		case id != "" && mine[id]:
			own = true
		case id == "" || !c.contents[path][id]:
			unknown = true
		}
	}
	switch {
	case own:
		return TitleCheck{State: CHECK_MODIFIED}
	case unknown:
		return TitleCheck{State: CHECK_MODIFIED, InFile: several}
	}
	return TitleCheck{}
}

// checked tells whether a file of the library has a result of its hashes or of its signatures,
// found when the file had the size it has. A file the checks do not read (the parts of a split NSP
// or XCI, another type) has nothing left to check; the first part of a split NUP or .nx keeps the
// result of the whole file, whose size the library does not tell.
func (c *fileChecks) checked(file db.ExtendedFileInfo) bool {
	path := checkPath(file)
	whole := path
	if switchfs.IsEmulatorFile(path) {
		whole = switchfs.WholeFile(path)
	}
	if !slices.Contains(verifyExtensions, strings.ToLower(filepath.Ext(whole))) {
		return true
	}
	hashed, hasHashes := c.hashed[path]
	signed, hasSignatures := c.signed[path]
	if whole != path {
		return hasHashes || hasSignatures
	}
	return hasHashes && hashed == file.Size || hasSignatures && signed == file.Size
}

// game tells whether a title of a game (the game, an update, a DLC) is modified or corrupted, and
// whether one of its files is not checked yet.
func (c *fileChecks) game(local *db.SwitchGameFiles) (modified bool, corrupted bool, unchecked bool) {
	look := func(info db.SwitchFileInfo) {
		switch c.title(info).State {
		case CHECK_MODIFIED:
			modified = true
		case CHECK_CORRUPTED:
			corrupted = true
		}
		if !c.checked(info.ExtendedInfo) {
			unchecked = true
		}
	}
	if local.BaseExist {
		look(local.File)
	}
	for _, update := range local.Updates {
		look(update)
	}
	for _, dlc := range local.Dlc {
		look(dlc)
	}
	return modified, corrupted, unchecked
}
