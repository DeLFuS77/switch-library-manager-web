package web

import (
	"encoding/hex"
	"maps"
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
// knowing in which of its titles. A copy of a file the library keeps aside (a duplicate, the same
// title in the other format, see db.KeptBy) is a file of the titles of the one it copies: what
// the checks found of it marks them too.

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
	// the user lets it be in Issues
	Ignored bool
}

// fileChecks are the results of the checks the marks are made from, by the clean path of each
// file.
type fileChecks struct {
	// the files found damaged and why, and the names of the NCA files not signed by Nintendo
	damaged  map[string]string
	unsigned map[string][]string
	// the size each file had for its last result of the hashes: a file of the library of another
	// size, or with no result of its hashes, is not checked yet (nil on the page of a game)
	hashed map[string]int64
	// of each file damaged or modified: the content IDs of all the titles it holds, and the
	// titles it holds (by title ID)
	contents map[string]map[string]bool
	titles   map[string]map[string]bool
	// the copies damaged or modified of each file of the library, by the clean path of the file
	// they copy (see keptCopies)
	copies map[string][]string
	// the issues the user lets be
	ignored *ignoredIssueStore
}

// letBe marks what was found in a file as ignored, when the user lets it be in Issues.
func (c *fileChecks) letBe(check TitleCheck, path string) TitleCheck {
	kind := map[string]string{CHECK_CORRUPTED: ISSUE_DAMAGED, CHECK_MODIFIED: ISSUE_UNSIGNED}[check.State]
	check.Ignored = c.ignored != nil && c.ignored.has(path, kind)
	return check
}

// keptCopies are the copies the library keeps aside of its files, by the clean path of the file
// each copies: the duplicates and the copies in the other format (see db.KeptBy). Only the copies
// takeCopy tells and the files takeKept tells, when not nil: the copy is told first, its reason
// read only then. An older version of an update or a DLC is another title, not a copy.
func keptCopies(localDB *db.LocalSwitchFilesDB, takeCopy func(path string) bool, takeKept func(path string) bool) map[string][]string {
	copies := map[string][]string{}
	if localDB == nil {
		return copies
	}
	for file, skipped := range localDB.Skipped {
		if skipped.ReasonCode != db.REASON_DUPLICATE && skipped.ReasonCode != db.REASON_OTHER_FORMAT {
			continue
		}
		path := checkPath(file)
		if takeCopy != nil && !takeCopy(path) {
			continue
		}
		kept := db.KeptBy(skipped.ReasonText)
		if kept == "" {
			continue
		}
		kept = filepath.Clean(kept)
		if takeKept == nil || takeKept(kept) {
			copies[kept] = append(copies[kept], path)
		}
	}
	return copies
}

// flagged tells whether the checks found a file damaged or modified.
func (c *fileChecks) flagged(path string) bool {
	if _, ok := c.damaged[path]; ok {
		return true
	}
	_, ok := c.unsigned[path]
	return ok
}

// libraryChecks takes the results of the checks once, for every game of the library: only the
// files damaged or modified are looked at on the disk.
func (web *Web) libraryChecks(localDB *db.LocalSwitchFilesDB) *fileChecks {
	store := web.verifications()
	checks := &fileChecks{damaged: map[string]string{}, unsigned: map[string][]string{}, ignored: web.ignoredIssues()}
	for path, reason := range store.damaged() {
		checks.damaged[filepath.Clean(path)] = reason
	}
	for path, names := range store.unsigned() {
		checks.unsigned[filepath.Clean(path)] = names
	}
	checks.hashed = store.checkedSizes()
	checks.index(localDB)
	return checks
}

// gameChecks takes the results of the checks of the files of one game, for its page: a file is
// looked at on the disk only when a check found it damaged or modified, once for all its titles.
func (web *Web) gameChecks(localDB *db.LocalSwitchFilesDB, local *db.SwitchGameFiles) *fileChecks {
	store := web.verifications()
	checks := &fileChecks{damaged: map[string]string{}, unsigned: map[string][]string{}, ignored: web.ignoredIssues()}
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
	// and the copies of these files the library keeps aside
	ofGame := maps.Clone(seen)
	for _, paths := range keptCopies(localDB, nil, func(kept string) bool { return ofGame[kept] }) {
		for _, path := range paths {
			look(db.ExtendedFileInfo{FileName: filepath.Base(path), BaseFolder: filepath.Dir(path)})
		}
	}
	checks.index(localDB)
	return checks
}

// checkPath is the path of a file of the library as the results of the checks keep it.
func checkPath(file db.ExtendedFileInfo) string {
	return filepath.Clean(filepath.Join(file.BaseFolder, file.FileName))
}

// index notes the content IDs and the titles of each file damaged or modified, from every game
// of the library: a file can hold titles of several games (a collection). A copy the library
// keeps aside of a file holds the titles of that file.
func (c *fileChecks) index(localDB *db.LocalSwitchFilesDB) {
	c.contents, c.titles, c.copies = map[string]map[string]bool{}, map[string]map[string]bool{}, map[string][]string{}
	if len(c.damaged) == 0 && len(c.unsigned) == 0 || localDB == nil {
		return
	}
	c.copies = keptCopies(localDB, c.flagged, nil)
	note := func(path string, info db.SwitchFileInfo) {
		titles := c.titles[path]
		if titles == nil {
			titles = map[string]bool{}
			c.titles[path] = titles
		}
		key := checkPath(info.ExtendedInfo)
		if info.Metadata != nil {
			key = strings.ToUpper(info.Metadata.TitleId)
		}
		titles[key] = true
		ids := c.contents[path]
		if ids == nil {
			ids = map[string]bool{}
			c.contents[path] = ids
		}
		for id := range titleContents(info) {
			ids[id] = true
		}
	}
	add := func(info db.SwitchFileInfo) {
		path := checkPath(info.ExtendedInfo)
		if c.flagged(path) {
			note(path, info)
		}
		for _, copied := range c.copies[path] {
			note(copied, info)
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

// titleContents are the content IDs the metadata of a title lists, with its metadata NCA when it
// was noted, in lower case: none for a NUP or a .nx, whose metadata does not tell them.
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
	if id := strings.ToLower(info.Metadata.MetaId); id != "" {
		ids[id] = true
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

// title is what the checks found of one title of the library, by the file it is in and by the
// copies of that file the library keeps aside: damaged before modified, and what is the title's
// own before what is found in the file.
func (c *fileChecks) title(info db.SwitchFileInfo) TitleCheck {
	path := checkPath(info.ExtendedInfo)
	mine := titleContents(info)
	found := c.titleIn(path, mine)
	for _, copied := range c.copies[path] {
		if check := c.titleIn(copied, mine); checkRank(check) > checkRank(found) {
			found = check
		}
	}
	return found
}

// checkRank orders what the checks found of a title: corrupted, then modified, the title's own
// first.
func checkRank(check TitleCheck) int {
	rank := map[string]int{CHECK_CORRUPTED: 4, CHECK_MODIFIED: 2}[check.State]
	if rank > 0 && !check.InFile {
		rank++
	}
	return rank
}

// titleIn is what the checks found in one file of a title whose metadata lists the content IDs
// mine.
func (c *fileChecks) titleIn(path string, mine map[string]bool) TitleCheck {
	several := len(c.titles[path]) > 1
	if reason, ok := c.damaged[path]; ok {
		id := damagedContent(reason)
		switch {
		case id != "" && mine[id]:
			return c.letBe(TitleCheck{State: CHECK_CORRUPTED}, path)
		case id == "" || !c.contents[path][id]:
			return c.letBe(TitleCheck{State: CHECK_CORRUPTED, InFile: several}, path)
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
		return c.letBe(TitleCheck{State: CHECK_MODIFIED}, path)
	case unknown:
		return c.letBe(TitleCheck{State: CHECK_MODIFIED, InFile: several}, path)
	}
	return TitleCheck{}
}

// checked tells whether a file of the library has a result of its hashes, found when the file had
// the size it has: a check of the signatures alone does not read the data. A file the checks do
// not read (the parts of a split NSP or XCI, another type) has nothing left to check; the first
// part of a split NUP or .nx keeps the result of the whole file, whose size the library does not
// tell. Only the size is compared: the library does not keep the modification time of its files
// (db.ExtendedFileInfo), and looking at each on the disk would be too slow for the Library.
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
	if whole != path {
		return hasHashes
	}
	return hasHashes && hashed == file.Size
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
