package db

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/internal/modzip"
	"go.uber.org/zap"
)

// LibraryMod is a ZIP file of a mod kept next to the games in the library (#220), found by the
// scan: NXDock installs it as one uploaded to the data folder. The scan only lists the ZIP files
// that are mods of a game for NXDock (see modzip), each with the game it goes to.
type LibraryMod struct {
	// the title ID of the game, 16 hexadecimal digits in capitals
	TitleId string
	Path    string
	Size    int64
	ModTime int64
	// the files that go to the game, and the issues of the ZIP (see modzip.Result.Warnings)
	Files    int
	Warnings []string
}

// modZipCacheVersion changes when the checks of modzip change, so the ZIP files are read again.
const modZipCacheVersion = "1"

// isZip tells a ZIP file by its name.
func isZip(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".zip")
}

// modSummary reads what a ZIP file of the library holds, from the cache when it did not change:
// by its path, its size and the time it was last written.
func (ldb *LocalSwitchDBManager) modSummary(path string, info os.FileInfo, newEntries map[string]interface{}) modzip.Summary {
	key := "modzip" + modZipCacheVersion + "|" + path + "|" + strconv.FormatInt(info.Size(), 10) + "|" +
		strconv.FormatInt(info.ModTime().UnixNano(), 10)
	var cached cachedModZip
	if err := ldb.db.GetEntry(DB_TABLE_FILE_SCAN_METADATA, key, &cached); err == nil && cached.Read {
		return cached.Summary
	}
	summary := modzip.ReadFile(path)
	newEntries[key] = cachedModZip{Read: true, Summary: summary}
	return summary
}

// cachedModZip is what a ZIP file holds, as cached: Read tells a ZIP read, whose summary may be
// empty (a ZIP without a mod).
type cachedModZip struct {
	Read    bool
	Summary modzip.Summary
}

// libraryFolders are the games each folder of the library holds a file of (the game, an update
// or a DLC), by the first 13 digits of the title ID: in the folder itself (at), and in it or any
// folder below it (below).
type libraryFolders struct {
	at, below map[string]map[string]bool
}

// gamesByFolder finds the games of each folder of the library (see libraryFolders).
func gamesByFolder(titles map[string]*SwitchGameFiles) libraryFolders {
	folders := libraryFolders{at: map[string]map[string]bool{}, below: map[string]map[string]bool{}}
	put := func(games map[string]map[string]bool, key string, prefix string) {
		if games[key] == nil {
			games[key] = map[string]bool{}
		}
		games[key][prefix] = true
	}
	add := func(folder string, prefix string) {
		if folder == "" {
			return
		}
		folder = filepath.Clean(folder)
		put(folders.at, folderKey(folder), prefix)
		for dir := folder; ; dir = filepath.Dir(dir) {
			put(folders.below, folderKey(dir), prefix)
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	for prefix, title := range titles {
		if title.BaseExist {
			add(title.File.ExtendedInfo.BaseFolder, prefix)
		}
		for _, update := range title.Updates {
			add(update.ExtendedInfo.BaseFolder, prefix)
		}
		for _, dlc := range title.Dlc {
			add(dlc.ExtendedInfo.BaseFolder, prefix)
		}
	}
	return folders
}

// folderGame is the title ID of the game of the folder of a mod: the only game of the folder
// the ZIP is in or, when that folder has none, of the folder above it ("Game/Mods/HD.zip"). A
// folder without a file of a game itself takes the only game of the folders below it: the
// folder of a game whose files are in subfolders ("Game/Base/", "Game/Mods/HD.zip"), as Organize
// leaves it (#220). "" when the games of the folder cannot tell which one it is.
func folderGame(folders libraryFolders, folder string) string {
	folder = filepath.Clean(folder)
	only := func(games map[string]bool) string {
		for prefix := range games {
			return strings.ToUpper(prefix) + "000"
		}
		return ""
	}
	for _, dir := range []string{folder, filepath.Dir(folder)} {
		key := folderKey(dir)
		games := folders.at[key]
		if len(games) == 0 {
			games = folders.below[key]
		}
		switch {
		case len(games) > 1:
			return ""
		case len(games) == 1:
			return only(games)
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return ""
}

// modTitle chooses the game a mod goes to: the title ID in the paths of its files, or the game of
// its folder. With files for several games, the one of the folder when it is among them.
func modTitle(summary modzip.Summary, folderTitle string) string {
	titles := summary.TitleIds()
	switch {
	case len(titles) == 1:
		return titles[0]
	case len(titles) > 1:
		for _, title := range titles {
			if title == folderTitle {
				return title
			}
		}
		return ""
	}
	return folderTitle
}

// findLibraryMods looks at the ZIP files of the library: the mods of a game NXDock can install
// are listed with their game, and taken off the files of a type not supported. A ZIP with the
// files of a mod whose game cannot be told (a folder with several games and no title ID in the
// ZIP) is not listed and not reported either: it is a mod, not a file that went wrong. The other
// ZIP files stay reported as they were.
func (ldb *LocalSwitchDBManager) findLibraryMods(files []ExtendedFileInfo, titles map[string]*SwitchGameFiles,
	skipped map[ExtendedFileInfo]SkippedFile) []LibraryMod {
	mods := []LibraryMod{}
	var folders *libraryFolders
	newEntries := map[string]interface{}{}
	unknown := 0
	for _, file := range files {
		if file.IsDir || !isZip(file.FileName) {
			continue
		}
		path := fullPath(file)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		summary := ldb.modSummary(path, info, newEntries)
		if !summary.LooksLikeMod() {
			continue
		}
		if folders == nil {
			found := gamesByFolder(titles)
			folders = &found
		}
		title := modTitle(summary, folderGame(*folders, file.BaseFolder))
		if skip, ok := skipped[file]; ok && skip.ReasonCode == REASON_UNSUPPORTED_TYPE {
			delete(skipped, file)
		}
		if title == "" {
			unknown++
			continue
		}
		result := summary.Check(title)
		if !result.Valid() {
			unknown++
			continue
		}
		mods = append(mods, LibraryMod{TitleId: title, Path: path, Size: info.Size(), ModTime: info.ModTime().Unix(),
			Files: result.Files, Warnings: result.Warnings()})
	}
	if len(newEntries) > 0 {
		if err := ldb.db.AddEntries(DB_TABLE_FILE_SCAN_METADATA, newEntries); err != nil {
			zap.S().Warnf("Failed to cache the contents of %v ZIP files: %v", len(newEntries), err)
		}
	}
	if unknown > 0 {
		zap.S().Infof("%d ZIP files with mods whose game cannot be told from their folder are left out", unknown)
	}
	sort.Slice(mods, func(i, j int) bool { return mods[i].Path < mods[j].Path })
	return mods
}
