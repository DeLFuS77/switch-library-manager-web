package db

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/fileio"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"go.uber.org/zap"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	versionRegex = regexp.MustCompile(`\[[vV]?(?P<version>[0-9]{1,10})]`)
	titleIdRegex = regexp.MustCompile(`\[(?P<titleId>[A-Fa-f0-9]{16})]`)
)

const (
	DB_TABLE_FILE_SCAN_METADATA = "deep-scan"
	DB_TABLE_LOCAL_LIBRARY      = "local-library"

	REASON_UNSUPPORTED_TYPE = iota
	REASON_DUPLICATE
	REASON_OLD_UPDATE
	REASON_UNRECOGNISED
	REASON_MALFORMED_FILE
	REASON_FILENAME_FALLBACK
	// a copy of a title in the other format than the copy of the library (see OtherFormat): a NUP
	// for emulators next to an NSP or an XCI to install, or the other way round. It is no
	// duplicate and no issue, it is never deleted for the other, and it is a file the user has.
	// Last of the list: the cached libraries keep the numbers of the others.
	REASON_OTHER_FORMAT
)

const (
	// bump when the structure or keys of the cached local library change,
	// so caches written by older versions are rebuilt instead of misread
	LIBRARY_SCHEMA_VERSION = "4"
	DB_KEY_LIBRARY_SCHEMA  = "library_schema"
	// fingerprint of the keys the cached library was scanned with
	DB_KEY_LIBRARY_KEYS = "library_keys"
)

type LocalSwitchDBManager struct {
	db *PersistentDB
	// the titles database of the scan running, to tell the games it does not know
	titles *SwitchTitlesDB
	// the files the last scan found, for the progress of the next one
	lastFileCount int
	// the temporary files of the app the last walk of the folders found
	leftovers []LeftoverFile
	// the folders the last walk found with nothing in them but files of the system
	emptyFolders []string
	// CheckedPartly tells the copies the last check of the files could not check whole (a tool
	// rewrote their NCA files, and some sections cannot be checked on their own): a copy
	// checked whole is kept instead. Nil when nothing is known of the checks.
	CheckedPartly func(path string) bool
	// CheckedSignatures tells what the last check of a file found, while the file stays the same: an
	// original (checked whole and sound, and every NCA signed by Nintendo) or a modified one (an NCA
	// is not signed). Neither when nothing is known. Nil when nothing is known of the checks.
	CheckedSignatures func(path string) (original bool, modified bool)
	// MayBeEmpty tells the folders that are found empty without anything being wrong: the inbox,
	// and one the user says is empty (see emptied). Nil when there is none.
	MayBeEmpty func(folder string) bool
	// the files the app deleted since the last scan
	removed removedFiles
}

func NewLocalSwitchDBManager(dataFolder string) (*LocalSwitchDBManager, error) {
	return OpenLocalSwitchDBManager(dataFolder, time.Minute)
}

// OpenLocalSwitchDBManager opens the cache of the scan, waiting up to timeout for another
// program that holds it (see OpenPersistentDB).
func OpenLocalSwitchDBManager(dataFolder string, timeout time.Duration) (*LocalSwitchDBManager, error) {
	db, err := OpenPersistentDB(dataFolder, timeout)
	if err != nil {
		return nil, err
	}

	if schema := db.GetInternalValue(DB_KEY_LIBRARY_SCHEMA); schema != LIBRARY_SCHEMA_VERSION {
		// a new data folder has no schema yet, and nothing to rebuild
		if schema != "" {
			zap.S().Info("Local library cache was created by an older version, it will be rebuilt")
		}
		if err := db.ClearTable(DB_TABLE_LOCAL_LIBRARY); err != nil {
			db.Close()
			return nil, err
		}
		if err := db.SetInternalValue(DB_KEY_LIBRARY_SCHEMA, LIBRARY_SCHEMA_VERSION); err != nil {
			db.Close()
			return nil, err
		}
	}

	return &LocalSwitchDBManager{db: db}, nil
}

// KeysChanged reports whether the cached library was scanned with other keys than
// fingerprint, and records fingerprint for the next check.
func (ldb *LocalSwitchDBManager) KeysChanged(fingerprint string) bool {
	changed := ldb.db.GetInternalValue(DB_KEY_LIBRARY_KEYS) != fingerprint
	if changed {
		if err := ldb.db.SetInternalValue(DB_KEY_LIBRARY_KEYS, fingerprint); err != nil {
			zap.S().Warnf("Failed to save the keys fingerprint: %v", err)
		}
	}
	return changed
}

func (ldb *LocalSwitchDBManager) Close() {
	ldb.db.Close()
}

const (
	// files read before the found games are added to the library
	scanChunkSize = 1000
)

// how often a slow scan shows the games found so far; a variable for tests
var partialLibraryInterval = 5 * time.Second

// PartialLibraryReceiver is implemented by progress receivers that show the games of a
// slow scan before it ends. The maps are copies the receiver may keep.
type PartialLibraryReceiver interface {
	PartialLibrary(titles map[string]*SwitchGameFiles, skipped map[ExtendedFileInfo]SkippedFile, files int)
}

// copyTitles copies the games of a library that is still being built, so the copy does
// not change while the scan goes on.
func copyTitles(titles map[string]*SwitchGameFiles) map[string]*SwitchGameFiles {
	result := make(map[string]*SwitchGameFiles, len(titles))
	for prefix, title := range titles {
		copied := *title
		copied.Updates = make(map[int]SwitchFileInfo, len(title.Updates))
		for version, update := range title.Updates {
			copied.Updates[version] = update
		}
		copied.Dlc = make(map[string]SwitchFileInfo, len(title.Dlc))
		for id, dlc := range title.Dlc {
			copied.Dlc[id] = dlc
		}
		result[prefix] = &copied
	}
	return result
}

func copySkipped(skipped map[ExtendedFileInfo]SkippedFile) map[ExtendedFileInfo]SkippedFile {
	result := make(map[ExtendedFileInfo]SkippedFile, len(skipped))
	for file, reason := range skipped {
		result[file] = reason
	}
	return result
}

// NonGameFileTypes are the extensions of files that are found next to games and are never
// games: covers and screenshots of other tools, notes, checksums, downloads left halfway by
// a browser or a download client... Archives (zip, rar, 7z) and loose parts of games (nca)
// are not among them: they may hold games, and the Issues page lists them.
var NonGameFileTypes = []string{".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".ico", ".svg", ".txt", ".nfo", ".diz", ".md",
	".rtf", ".pdf", ".csv", ".json", ".xml", ".ini", ".cfg", ".url", ".lnk", ".html", ".htm", ".db", ".log", ".srt", ".m3u",
	".sfv", ".md5", ".sha1", ".sha256", ".sha512", ".crc", ".par2", ".torrent", ".ds_store",
	".part", ".partial", ".tmp", ".bak", ".crdownload", ".download", ".aria2", ".!qb", ".!ut"}

// IsGameFileType reports whether files with this extension (with its dot) are games, which
// can never be ignored. A NUP and a .nx hold decrypted games (see switchfs.ReadNup and ReadNx).
func IsGameFileType(extension string) bool {
	switch strings.ToLower(extension) {
	case ".nsp", ".nsz", ".xci", ".xcz", ".nup", ".nx":
		return true
	}
	return false
}

type ExtendedFileInfo struct {
	FileName   string
	BaseFolder string
	Size       int64
	IsDir      bool
}

type SwitchFileInfo struct {
	ExtendedInfo ExtendedFileInfo
	Metadata     *switchfs.ContentMetaAttributes
}

type SwitchGameFiles struct {
	File         SwitchFileInfo
	BaseExist    bool
	Updates      map[int]SwitchFileInfo
	Dlc          map[string]SwitchFileInfo
	MultiContent bool
	LatestUpdate int
	IsSplit      bool
	Icon         string
	Banner       string
}

// UpdateLevel is the version of the newest update the library holds for the game: its newest
// update file, or the game itself when it was rebuilt with its update in it and takes the
// version of that update (see SkippedFile.OtherVersion). LatestUpdate stays the key of the
// newest update file in Updates.
func (t *SwitchGameFiles) UpdateLevel() int {
	if t == nil {
		return 0
	}
	level := t.LatestUpdate
	if t.BaseExist && t.File.Metadata != nil && t.File.Metadata.Version > level {
		level = t.File.Metadata.Version
	}
	return level
}

type SkippedFile struct {
	ReasonCode     int
	ReasonText     string
	AdditionalInfo string
	// the file could not be read as it ends before its contents do (see CutShort): told by the
	// error of the reader, never by the text of the reason, which has the path of the file
	CutShort bool
	// a duplicate base game of another version than the copy kept: a game rebuilt with its update
	// in it, and the game as it was (see addBase). Both stay, neither is deleted for the other
	OtherVersion bool `json:",omitempty"`
}

// endsOfFile matches the text of an error of a reader that met the end of the file, at its end:
// the readers of switchfs give it as text inside their own errors, not wrapped.
var endsOfFile = regexp.MustCompile(`\bEOF[\])]*$`)

// CutShort tells an error of a reader that met the end of the file while the headers still
// asked for more: a file cut short (a copy or a download that stopped), not one that could not be
// opened. reason is the text of such an error, or of a reason that has it at its end, kept by
// an older version without the flag of SkippedFile.
func CutShort(err error, reason string) bool {
	if err != nil {
		return errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || endsOfFile.MatchString(err.Error())
	}
	return endsOfFile.MatchString(reason)
}

type LocalSwitchFilesDB struct {
	TitlesMap map[string]*SwitchGameFiles
	Skipped   map[ExtendedFileInfo]SkippedFile
	NumFiles  int
	// temporary files of the app found by the walk of the folders (see LeftoverFile)
	Leftovers []LeftoverFile
	// folders found by the walk with nothing in them but files Windows or macOS leave
	// (SystemFile): deleted by the cleanup with the folders it empties, when asked
	EmptyFolders []string
	// the ZIP files of mods found next to the games (see LibraryMod)
	Mods []LibraryMod
}

// LeftoverFile is a hidden temporary file the app writes next to a game before it takes its
// place (a compression, a conversion, a measure of the disk): one left behind by a task the
// app was stopped in the middle of, and that did not go on, takes space without being seen.
type LeftoverFile struct {
	Path    string
	Size    int64
	ModTime time.Time
}

// leftoverName matches the names of the temporary files of the app, and only those:
// ".<game>.nsz.tmp" and the like, and ".slm-measure-*.tmp"
var leftoverName = regexp.MustCompile(`(?i)^\..+\.(nsp|nsz|xci|xcz)\.tmp$|^\.slm-measure-.*\.tmp$`)

// CreateLocalSwitchFilesDB reads the games of the folders.
func (ldb *LocalSwitchDBManager) CreateLocalSwitchFilesDB(switchDB *SwitchTitlesDB, dataFolder string,
	folders []string, progress ProgressUpdater, recursive bool, ignoreCache bool) (*LocalSwitchFilesDB, error) {
	return ldb.ScanLibrary(switchDB, dataFolder, folders, "", progress, recursive, ignoreCache)
}

// ScanLibrary is CreateLocalSwitchFilesDB with the games right in one folder more, loose: one that
// is not of the library, as the top of a drive. Nothing else in it is read, nor told of.
func (ldb *LocalSwitchDBManager) ScanLibrary(switchDB *SwitchTitlesDB, dataFolder string,
	folders []string, loose string, progress ProgressUpdater, recursive bool, ignoreCache bool) (*LocalSwitchFilesDB, error) {

	titles := map[string]*SwitchGameFiles{}
	skipped := map[ExtendedFileInfo]SkippedFile{}
	files := []ExtendedFileInfo{}
	mods := []LibraryMod{}
	ldb.titles = switchDB

	if !ignoreCache {
		err := ldb.db.GetEntry(DB_TABLE_LOCAL_LIBRARY, "files", &files)
		if err == nil {
			err = ldb.db.GetEntry(DB_TABLE_LOCAL_LIBRARY, "skipped", &skipped)
		}
		if err == nil {
			err = ldb.db.GetEntry(DB_TABLE_LOCAL_LIBRARY, "titles", &titles)
		}
		if err == nil {
			err = ldb.db.GetEntry(DB_TABLE_LOCAL_LIBRARY, "mods", &mods)
		}
		if err != nil {
			zap.S().Warnf("Failed to read local library cache, rescanning - %v", err)
			titles = map[string]*SwitchGameFiles{}
			skipped = map[ExtendedFileInfo]SkippedFile{}
			files = []ExtendedFileInfo{}
			mods = []LibraryMod{}
		}
	}

	if len(titles) == 0 {
		// the folders are walked before the number of files is known: the last scan found
		// about as many, so the progress goes up to that number instead of staying unknown
		estimate := ldb.lastFileCount
		if estimate == 0 {
			var previous []ExtendedFileInfo
			if ldb.db.GetEntry(DB_TABLE_LOCAL_LIBRARY, "files", &previous) == nil {
				estimate = len(previous)
			}
		}

		// start from scratch, a cache without titles must not add its files a second time
		files = []ExtendedFileInfo{}
		skipped = map[ExtendedFileInfo]SkippedFile{}

		// a folder that cannot be reached (a share not mounted, a disk unplugged) fails the
		// scan, so the library is kept: scanned as empty, every game would count as deleted,
		// and as new when the folder is back, for the history, the notifications and the
		// automations
		for _, folder := range folders {
			if info, err := os.Stat(folder); err != nil || !info.IsDir() {
				if err == nil {
					err = errors.New("not a folder")
				}
				return nil, fmt.Errorf("the library folder %s cannot be reached: %w", folder, err)
			}
		}

		removed := ldb.removed.list()
		ldb.leftovers, ldb.emptyFolders = nil, nil
		unreadable := []string{}
		exclude := settings.ReadSettings(dataFolder).ExcludeFolders
		for _, folder := range distinctFolders(folders, recursive, exclude) {
			err := scanFolder(folder, recursive, exclude, &files, &ldb.leftovers, &ldb.emptyFolders, &unreadable, progress, estimate)
			if progress != nil {
				progress.UpdateProgress(-1, -1, "Scanned "+folder)
			}
			if err != nil {
				// read as empty, as a folder that cannot be reached
				return nil, fmt.Errorf("the library folder %s cannot be read: %w", folder, err)
			}
		}
		if emptied := ldb.emptied(folders, files, removed); len(emptied) > 0 {
			return nil, &EmptiedError{Folders: emptied}
		}
		if loose != "" {
			games, leftovers, err := looseGames(loose)
			if err != nil {
				// as with its disk away: the library goes on without them
				zap.S().Warnf("The games in %v cannot be read - %v", loose, err)
			}
			files = append(files, games...)
			ldb.leftovers = append(ldb.leftovers, leftovers...)
		}
		// a folder below that cannot be read (its owner changed, a disk of the array failed)
		// keeps the games the last scan found in it: what it holds now is not known, and taken
		// for gone they would count as deleted
		if len(unreadable) > 0 {
			var previous []ExtendedFileInfo
			if ldb.db.GetEntry(DB_TABLE_LOCAL_LIBRARY, "files", &previous) == nil {
				files = append(files, filesIn(previous, unreadable)...)
			}
		}

		files = distinctFiles(files)
		ldb.processLocalFiles(switchDB, dataFolder, files, progress, titles, skipped)
		mods = ldb.findLibraryMods(files, titles, skipped)

		if err := ldb.db.AddEntries(DB_TABLE_LOCAL_LIBRARY, map[string]interface{}{"files": files, "skipped": skipped, "titles": titles, "mods": mods}); err != nil {
			return nil, err
		}
		ldb.removed.forget(removed)
	}

	if progress != nil {
		progress.UpdateProgress(len(files), len(files), "Complete")
	}
	ldb.lastFileCount = len(files)

	return &LocalSwitchFilesDB{TitlesMap: titles, Skipped: skipped, NumFiles: len(files), Leftovers: ldb.leftovers, EmptyFolders: ldb.emptyFolders,
		Mods: mods}, nil
}

// looseGames are the games right in a folder, and the temporary files of the app next to them: its
// folders are never opened, and its other files (at the top of a drive, the ones of the system) are
// nobody's business.
func looseGames(folder string) ([]ExtendedFileInfo, []LeftoverFile, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, nil, err
	}
	base := filepath.Clean(folder)
	if !os.IsPathSeparator(base[len(base)-1]) {
		base += string(os.PathSeparator)
	}
	games, leftovers := []ExtendedFileInfo{}, []LeftoverFile{}
	for _, entry := range entries {
		name := entry.Name()
		leftover := leftoverName.MatchString(name)
		if !leftover && !IsLooseGame(name) {
			continue
		}
		// the size of a link is the one of its game
		info, err := os.Stat(base + name)
		if err != nil || info.IsDir() {
			continue
		}
		if leftover {
			leftovers = append(leftovers, LeftoverFile{Path: base + name, Size: info.Size(), ModTime: info.ModTime()})
			continue
		}
		games = append(games, ExtendedFileInfo{FileName: name, BaseFolder: base, Size: info.Size()})
	}
	return games, leftovers, nil
}

// IsLooseGame tells by its name a file that counts in a folder read for its games alone.
func IsLooseGame(name string) bool {
	return IsGameFileType(filepath.Ext(name)) && !strings.HasPrefix(name, "._")
}

// distinctFolders leaves out a folder listed twice and, when the folders are scanned with their
// subfolders, a folder inside another one listed: its files would be read twice, and each one
// would count as a duplicate of itself, offered to be deleted with its only copy. The folders
// are compared as they are on the disk too, written as they may be (see SameFolder). A folder
// inside a folder the scan leaves out (exclude) is read on its own: it was chosen.
func distinctFolders(folders []string, recursive bool, exclude []string) []string {
	cleaned := []string{}
	for _, folder := range folders {
		folder = filepath.Clean(folder)
		repeated := false
		for _, other := range cleaned {
			if SameFolder(folder, other) {
				repeated = true
				break
			}
		}
		if !repeated {
			cleaned = append(cleaned, folder)
		}
	}
	if !recursive {
		return cleaned
	}
	distinct := []string{}
	for i, folder := range cleaned {
		inside := false
		for j, other := range cleaned {
			if i != j && FolderInside(folder, other) && !excludedBelow(folder, other, exclude) {
				inside = true
				break
			}
		}
		if !inside {
			distinct = append(distinct, folder)
		}
	}
	return distinct
}

// excludedBelow tells a folder inside outer that the walk of outer does not reach: it, or a
// folder on the way down to it, is left out by its name (see settings.ExcludedFolder) or by the
// file settings.SKIP_MARKER in it.
func excludedBelow(inner, outer string, exclude []string) bool {
	outerInfo, _ := os.Stat(outer)
	for dir := filepath.Clean(inner); filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		if SameFolderName(dir, outer) {
			return false
		}
		if info, err := os.Stat(dir); err == nil && outerInfo != nil && os.SameFile(info, outerInfo) {
			return false
		}
		if settings.ExcludedFolder(exclude, filepath.Base(dir)) || settings.MarkedToSkip(dir) {
			return true
		}
	}
	return false
}

// SameFolderName tells whether two paths are the same folder by their names alone.
func SameFolderName(a, b string) bool {
	return folderKey(filepath.Clean(a)) == folderKey(filepath.Clean(b))
}

// FolderInsideName tells whether the folder inner is below the folder outer by their names alone.
func FolderInsideName(inner, outer string) bool {
	rel, err := filepath.Rel(folderKey(filepath.Clean(outer)), folderKey(filepath.Clean(inner)))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// SameFolder tells whether two paths are the same folder: by their names, or on the disk, for
// one folder written in two ways (a drive of Windows and the share it maps, a path with \\?\ in
// front, two volumes of a container on one folder, a link to it).
func SameFolder(a, b string) bool {
	if SameFolderName(a, b) {
		return true
	}
	aInfo, err := os.Stat(a)
	if err != nil {
		return false
	}
	bInfo, err := os.Stat(b)
	return err == nil && os.SameFile(aInfo, bInfo)
}

// FolderInside tells whether the folder inner is below the folder outer: by their names, or
// on the disk, when a folder above inner is outer written in another way (see SameFolder).
func FolderInside(inner, outer string) bool {
	if FolderInsideName(inner, outer) {
		return true
	}
	inner, outer = filepath.Clean(inner), filepath.Clean(outer)
	outerInfo, err := os.Stat(outer)
	if err != nil {
		return false
	}
	for dir := filepath.Dir(inner); ; dir = filepath.Dir(dir) {
		if info, err := os.Stat(dir); err == nil && os.SameFile(info, outerInfo) {
			return true
		}
		if filepath.Dir(dir) == dir {
			return false
		}
	}
}

// folderKey compares folders the way the system does: Windows and macOS ignore the case.
func folderKey(folder string) string {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(folder)
	}
	return folder
}

// distinctFiles keeps each file once, by its path and by what it is on the disk: a folder
// reached by two paths the folders cannot tell apart (two volumes of a container on one folder,
// a link) shows its games twice, and each one would count as a duplicate of itself, deleted with
// its only copy. The game seen first stays, unless it is a link to the other one.
func distinctFiles(files []ExtendedFileInfo) []ExtendedFileInfo {
	seen := map[string]bool{}
	distinct := files[:0]
	for _, file := range files {
		key := folderKey(filepath.Join(file.BaseFolder, file.FileName))
		if seen[key] {
			continue
		}
		seen[key] = true
		distinct = append(distinct, file)
	}
	// only games of the same size can be one file: the others are never looked at on the disk
	bySize := map[int64][]int{}
	for i, file := range distinct {
		if !file.IsDir && (IsGameFileType(filepath.Ext(file.FileName)) || strings.HasSuffix(file.FileName, "00")) {
			bySize[file.Size] = append(bySize[file.Size], i)
		}
	}
	dropped := map[int]bool{}
	for _, indexes := range bySize {
		if len(indexes) < 2 {
			continue
		}
		infos := make([]os.FileInfo, len(indexes))
		for k, i := range indexes {
			infos[k], _ = os.Stat(fullPath(distinct[i]))
		}
		for a := range indexes {
			if infos[a] == nil || dropped[indexes[a]] {
				continue
			}
			for b := a + 1; b < len(indexes); b++ {
				if infos[b] == nil || dropped[indexes[b]] || !os.SameFile(infos[a], infos[b]) {
					continue
				}
				if isLink(fullPath(distinct[indexes[a]])) && !isLink(fullPath(distinct[indexes[b]])) {
					distinct[indexes[a]] = distinct[indexes[b]]
				}
				dropped[indexes[b]] = true
			}
		}
	}
	if len(dropped) == 0 {
		return distinct
	}
	kept := distinct[:0]
	for i, file := range distinct {
		if !dropped[i] {
			kept = append(kept, file)
		}
	}
	return kept
}

// filesIn are the files inside any of the folders, by their paths.
func filesIn(files []ExtendedFileInfo, folders []string) []ExtendedFileInfo {
	inside := []ExtendedFileInfo{}
	for _, file := range files {
		for _, folder := range folders {
			rel, err := filepath.Rel(folderKey(filepath.Clean(folder)), folderKey(filepath.Clean(file.BaseFolder)))
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				inside = append(inside, file)
				break
			}
		}
	}
	return inside
}

// isLink tells a path that is a link to another file (a symlink, a junction of Windows).
func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

// scanFolder adds the files of a folder; estimate is how many files the folders are thought
// to hold, for the progress, or 0 when unknown. The folder itself, or a link to one, must be
// read, or nothing is known of its games; the folders below that cannot be read are added to
// unreadable, when it is given. The folders below whose names are in exclude, or with the file
// settings.SKIP_MARKER in them, are left out with everything in them (see
// settings.ExcludedFolder), the folder itself never.
func scanFolder(folder string, recursive bool, exclude []string, files *[]ExtendedFileInfo, leftovers *[]LeftoverFile, emptyFolders *[]string, unreadable *[]string, progress ProgressUpdater, estimate int) error {
	rootInfo, err := os.Stat(folder)
	if err != nil {
		return err
	}
	// the folders below, and whether something else than files of the system is in them
	held := map[string]bool{}
	folders := []string{}
	// the folders with the file that leaves them out, and what this walk had found before
	marked := []string{}
	foundBefore, leftoversBefore, unreadableBefore := len(*files), 0, 0
	if leftovers != nil {
		leftoversBefore = len(*leftovers)
	}
	if unreadable != nil {
		unreadableBefore = len(*unreadable)
	}
	// the folders walked through links, as they are on the disk
	walked := []os.FileInfo{rootInfo}
	// walkedAlready tells a link to a folder walked already, or to a folder above it: walked
	// again, it would be walked again and again, or its games found twice
	walkedAlready := func(path string, target os.FileInfo) bool {
		for _, info := range walked {
			if os.SameFile(info, target) {
				return true
			}
		}
		for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
			if info, err := os.Stat(dir); err == nil && os.SameFile(info, target) {
				return true
			}
			if filepath.Dir(dir) == dir {
				return false
			}
		}
	}
	var walk func(root string) error
	walk = func(root string) error {
		// a folder that is a link (a symlink, a junction of Windows) is not walked by WalkDir,
		// which found no game in it: it is walked through its name with a separator at the end,
		// which follows the link, and its files keep the path the settings give
		start := root
		if info, err := os.Lstat(root); err == nil && !info.IsDir() {
			start = root + string(os.PathSeparator)
		}
		// WalkDir reads the entry types from the directory listing; only files are stat'ed
		return filepath.WalkDir(start, func(path string, entry fs.DirEntry, err error) error {
			if path == start {
				// the folder itself cannot be read: none of its games is known
				return err
			}
			if err != nil {
				zap.S().Warnf("A folder of the library cannot be read, the games found in it before are kept - %v", err)
				// a folder that cannot be read is never taken for an empty one
				held[path] = true
				held[filepath.Dir(path)] = true
				if unreadable != nil {
					*unreadable = append(*unreadable, path)
				}
				return nil
			}
			if entry.IsDir() && entry.Name() == QUARANTINE_FOLDER {
				return filepath.SkipDir
			}
			// a folder left out (a build folder, a cache) is never read, and the folder it is in
			// never taken for an empty one
			if entry.IsDir() && settings.ExcludedFolder(exclude, entry.Name()) {
				held[filepath.Dir(path)] = true
				return filepath.SkipDir
			}
			// a link to a folder (a symlink, a junction of Windows) is walked as the folder it is,
			// once, instead of being taken for a file that is no game
			if entry.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
				if target, err := os.Stat(path); err == nil && target.IsDir() {
					// never an empty folder to delete: deleting it would take the link only
					held[path] = true
					held[filepath.Dir(path)] = true
					if !recursive || entry.Name() == QUARANTINE_FOLDER || settings.ExcludedFolder(exclude, entry.Name()) || walkedAlready(path, target) {
						return nil
					}
					walked = append(walked, target)
					if err := walk(path); err != nil {
						zap.S().Warnf("A folder of the library cannot be read, the games found in it before are kept - %v", err)
						if unreadable != nil {
							*unreadable = append(*unreadable, path)
						}
					}
					return nil
				}
			}

			// the file that leaves a folder out: the rest of the folder is not read, and what was
			// found in it before the file is dropped once the walk ends; the folder chosen is
			// always read
			if !entry.IsDir() && settings.IsSkipMarker(entry.Name()) && filepath.Dir(path) != filepath.Clean(folder) {
				dir := filepath.Dir(path)
				marked = append(marked, dir)
				held[filepath.Dir(dir)] = true
				return filepath.SkipDir
			}
			if !SystemFile(entry) {
				held[filepath.Dir(path)] = true
			}
			if entry.IsDir() {
				if _, seen := held[path]; !seen {
					held[path] = false
				}
				folders = append(folders, path)
				return nil
			}

			// skip hidden files (including macOS "._" resource forks and the temporary files of the
			// app), but not a game whose name starts with a dot (".hack//G.U.", named so by an older
			// version or another tool): skipped, it was never in the library nor organized
			if name := entry.Name(); strings.HasPrefix(name, ".") {
				leftover := leftoverName.MatchString(name)
				if leftovers != nil && leftover {
					if info, err := entry.Info(); err == nil {
						*leftovers = append(*leftovers, LeftoverFile{Path: path, Size: info.Size(), ModTime: info.ModTime()})
					}
				}
				if leftover || strings.HasPrefix(name, "._") || !IsGameFileType(filepath.Ext(name)) {
					return nil
				}
			}
			info, err := entry.Info()
			if err == nil && entry.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
				// a link to a game: the size of the game, not the one of the link (the length of the
				// path it points to), which made the link the smaller copy to keep and the game the
				// duplicate to delete
				info, err = os.Stat(path)
			}
			if err != nil {
				// removed while scanning, or a link to nothing
				return nil
			}
			base := path[0 : len(path)-len(entry.Name())]
			if strings.TrimSuffix(base, string(os.PathSeparator)) != strings.TrimSuffix(folder, string(os.PathSeparator)) &&
				!recursive {
				return nil
			}
			if progress != nil {
				if found := len(*files) + 1; estimate > 0 {
					// never full before the walk ends: there may be more files than last time
					progress.UpdateProgress(min(found, estimate*99/100), estimate, "Found "+info.Name())
				} else {
					progress.UpdateProgress(-1, -1, "Found "+info.Name())
				}
			}
			*files = append(*files, ExtendedFileInfo{FileName: info.Name(), BaseFolder: base, Size: info.Size(), IsDir: info.IsDir()})

			return nil
		})
	}
	err = walk(folder)
	// what is inside the folders left out by the file: the folders that sort before the file
	// (#, ( or -) were read before it was found
	inMarked := func(path string) bool {
		path = strings.TrimSuffix(path, string(os.PathSeparator))
		for _, dir := range marked {
			if path == dir || strings.HasPrefix(path, dir+string(os.PathSeparator)) {
				return true
			}
		}
		return false
	}
	if len(marked) > 0 {
		kept := (*files)[:foundBefore]
		for _, file := range (*files)[foundBefore:] {
			if !inMarked(file.BaseFolder) {
				kept = append(kept, file)
			}
		}
		*files = kept
		if leftovers != nil {
			keptLeftovers := (*leftovers)[:leftoversBefore]
			for _, leftover := range (*leftovers)[leftoversBefore:] {
				if !inMarked(filepath.Dir(leftover.Path)) {
					keptLeftovers = append(keptLeftovers, leftover)
				}
			}
			*leftovers = keptLeftovers
		}
		if unreadable != nil {
			keptUnreadable := (*unreadable)[:unreadableBefore]
			for _, path := range (*unreadable)[unreadableBefore:] {
				if !inMarked(path) {
					keptUnreadable = append(keptUnreadable, path)
				}
			}
			*unreadable = keptUnreadable
		}
	}
	if emptyFolders != nil && recursive {
		for _, path := range folders {
			if !held[path] && !inMarked(path) {
				*emptyFolders = append(*emptyFolders, path)
			}
		}
	}
	return err
}

// systemFiles are the files Windows and macOS leave in the folders they show: thumbnails,
// settings of the view, and the "._" files of macOS on other disks.
var systemFiles = map[string]bool{"thumbs.db": true, "ehthumbs.db": true, "desktop.ini": true, ".ds_store": true}

// SystemFile tells a file Windows or macOS leaves in a folder it shows, which does not make
// the folder hold anything.
// QUARANTINE_FOLDER holds the files deleted that can still be put back (see the quarantine of
// the web interface): never part of the library.
const QUARANTINE_FOLDER = ".slm-quarantine"

func SystemFile(entry fs.DirEntry) bool {
	name := strings.ToLower(entry.Name())
	return !entry.IsDir() && (systemFiles[name] || strings.HasPrefix(name, "._"))
}

// SaveTitles stores the games of the library again, e.g. after their covers were
// downloaded, so the next start shows them right away.
func (ldb *LocalSwitchDBManager) SaveTitles(titles map[string]*SwitchGameFiles) error {
	return ldb.db.AddEntries(DB_TABLE_LOCAL_LIBRARY, map[string]interface{}{"titles": titles})
}

func (ldb *LocalSwitchDBManager) processLocalFiles(switchDB *SwitchTitlesDB, dataFolder string,
	files []ExtendedFileInfo,
	progress ProgressUpdater,
	titles map[string]*SwitchGameFiles,
	skipped map[ExtendedFileInfo]SkippedFile) {

	scan := newLibraryScan(ldb, switchDB, dataFolder, titles, skipped)
	candidates, isSplitFile := gameFiles(files, ignoredFileTypes(dataFolder), skipped)

	// the files are read and added in chunks: a big first scan shows its games while it
	// runs, and what was read is cached even if the app stops before the end
	results := make([]metadataResult, len(files))
	total := len(candidates)
	var read atomic.Int64
	partial, publishes := progress.(PartialLibraryReceiver)
	lastPublish := time.Now()
	for start := 0; start < len(candidates); start += scanChunkSize {
		chunk := candidates[start:min(start+scanChunkSize, len(candidates))]
		ldb.readFiles(dataFolder, files, chunk, results, func(name string) {
			if progress != nil {
				progress.UpdateProgress(int(read.Add(1)), total, "Reading "+name)
			}
		})

		// combine the results in the order of the files, so duplicates and old versions are
		// decided like in a sequential scan
		for _, i := range chunk {
			scan.addFile(files[i], isSplitFile[i], results[i])
		}

		// slow reads (a first scan) show what was found so far; fast ones (everything
		// cached) finish before anything is published
		if publishes && start+scanChunkSize < len(candidates) && time.Since(lastPublish) >= partialLibraryInterval {
			scan.covers = assignCachedCovers(dataFolder, scan.covers)
			partial.PartialLibrary(copyTitles(titles), copySkipped(skipped), start+len(chunk))
			lastPublish = time.Now()
		}
	}

	// covers not cached yet are downloaded after the scan, so a big library is shown
	// without waiting for thousands of downloads
	assignCachedCovers(dataFolder, scan.covers)
	resolveKeptChains(skipped)
	// one line for all the duplicates, each one listed in Issues and Space: a line each, on every
	// scan, left nothing else to read in the log
	duplicates := 0
	for _, file := range skipped {
		if file.ReasonCode == REASON_DUPLICATE {
			duplicates++
		}
	}
	if duplicates > 0 {
		zap.S().Infof("%d duplicate files found (listed in Issues and Space)", duplicates)
	}
}

// ignoredFileTypes are the extensions of the unsupported files not reported as issues: the ones
// that are never games (images, notes...) and the ones the user chose.
func ignoredFileTypes(dataFolder string) map[string]struct{} {
	ignoreFileTypes := map[string]struct{}{}
	for _, ext := range NonGameFileTypes {
		ignoreFileTypes[ext] = struct{}{}
	}
	for _, ext := range settings.ReadSettings(dataFolder).IgnoreFileTypes {
		ext = strings.ToLower(strings.TrimSpace(ext))
		if ext != "" {
			ignoreFileTypes["."+strings.TrimPrefix(ext, ".")] = struct{}{}
		}
	}
	return ignoreFileTypes
}

// gameFiles picks the game files, by their index, and tells which ones are the first part of a
// split file; the other files of a type not ignored are reported in skipped.
func gameFiles(files []ExtendedFileInfo, ignoreFileTypes map[string]struct{}, skipped map[ExtendedFileInfo]SkippedFile) ([]int, []bool) {
	candidates := []int{}
	isSplitFile := make([]bool, len(files))
	for i, file := range files {
		if file.IsDir {
			continue
		}

		fileName := strings.ToLower(file.FileName)
		isSplit := false

		if len(fileName) >= 2 {
			if partNum, err := strconv.Atoi(fileName[len(fileName)-2:]); err == nil {
				if partNum == 0 {
					isSplit = true
				} else {
					continue
				}
			}
		}

		//only handle NSZ and NSP files

		if !isSplit &&
			!strings.HasSuffix(fileName, "xci") &&
			!strings.HasSuffix(fileName, "nsp") &&
			!strings.HasSuffix(fileName, "nsz") &&
			!strings.HasSuffix(fileName, "xcz") &&
			!strings.HasSuffix(fileName, ".nup") &&
			!strings.HasSuffix(fileName, ".nx") {
			if _, ok := ignoreFileTypes[filepath.Ext(fileName)]; !ok {
				skipped[file] = SkippedFile{ReasonCode: REASON_UNSUPPORTED_TYPE, ReasonText: "file type is not supported"}
			}
			continue
		}
		isSplitFile[i] = isSplit
		candidates = append(candidates, i)
	}
	return candidates, isSplitFile
}

// readFiles reads the files of chunk in parallel, with a bounded number of workers so a big
// library does not saturate the disk, the network share or the CPU, telling read of each one,
// and caches the metadata newly read in one transaction, not one per file.
func (ldb *LocalSwitchDBManager) readFiles(dataFolder string, files []ExtendedFileInfo, chunk []int, results []metadataResult, read func(name string)) {
	jobs := make(chan int)
	var workers sync.WaitGroup
	for w := 0; w < ScanWorkers(dataFolder); w++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				results[i] = ldb.readGameMetadata(files[i])
				read(files[i].FileName)
			}
		}()
	}
	for _, i := range chunk {
		jobs <- i
	}
	close(jobs)
	workers.Wait()

	newEntries := map[string]interface{}{}
	for _, i := range chunk {
		if results[i].cacheKey != "" {
			newEntries[results[i].cacheKey] = results[i].metadata
		}
	}
	if len(newEntries) > 0 {
		if err := ldb.db.AddEntries(DB_TABLE_FILE_SCAN_METADATA, newEntries); err != nil {
			zap.S().Warnf("Failed to cache the metadata of %v files: %v", len(newEntries), err)
		}
	}
}

// libraryScan puts the titles of the files read in the library: addFile, and addUpdate, addBase
// and addDlc for each kind, with keepInstead choosing the copy kept of a title found twice.
type libraryScan struct {
	ldb      *LocalSwitchDBManager
	switchDB *SwitchTitlesDB
	titles   map[string]*SwitchGameFiles
	skipped  map[ExtendedFileInfo]SkippedFile
	// the kind of copy kept of a title found twice, and the copies chosen in Issues
	keepDuplicate string
	chosen        map[string]bool
	// the number of titles of each file read, to tell the files with several titles
	titlesInFile map[ExtendedFileInfo]int
	// the covers of the games found
	covers []coverDownload
	// the best copy of each title found in each other format than the copy of the library (see
	// OtherFormat and addOtherFormat), by slot (a game, an update of a version, a DLC) and format
	otherFormat map[string]SwitchFileInfo
}

func newLibraryScan(ldb *LocalSwitchDBManager, switchDB *SwitchTitlesDB, dataFolder string, titles map[string]*SwitchGameFiles,
	skipped map[ExtendedFileInfo]SkippedFile) *libraryScan {
	organizeOptions := settings.ReadSettings(dataFolder).OrganizeOptions
	scan := &libraryScan{ldb: ldb, switchDB: switchDB, titles: titles, skipped: skipped, keepDuplicate: organizeOptions.KeepDuplicate,
		chosen: map[string]bool{}, titlesInFile: map[ExtendedFileInfo]int{}, covers: []coverDownload{}, otherFormat: map[string]SwitchFileInfo{}}
	for _, path := range organizeOptions.KeepFiles {
		scan.chosen[filepath.Clean(path)] = true
		// a copy chosen that the app compressed, decompressed or converted since is the file
		// that took its place, with the same name in the same folder: by its old name only, the
		// choice of the settings would decide again, and the Space page offer the copy chosen
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			for _, converted := range []string{switchfs.CompressedPath(path), switchfs.DecompressedPath(path), switchfs.ConvertedPath(path)} {
				scan.chosen[filepath.Clean(converted)] = true
			}
		}
	}
	return scan
}

// flagged tells whether a file is listed as an issue for another reason than being a copy
// (it was identified by its name only...)
func (s *libraryScan) flagged(file ExtendedFileInfo) bool {
	reason, ok := s.skipped[file]
	return ok && reason.ReasonCode != REASON_DUPLICATE && reason.ReasonCode != REASON_OLD_UPDATE && reason.ReasonCode != REASON_OTHER_FORMAT
}

func (s *libraryScan) partly(file ExtendedFileInfo) bool {
	return s.ldb.CheckedPartly != nil && s.ldb.CheckedPartly(fullPath(file))
}

// originalOver tells which of two copies the last check of the files settles: an original over a
// modified one (#274). known is false when it does not, as with a copy never checked.
func (s *libraryScan) originalOver(file ExtendedFileInfo, found ExtendedFileInfo) (better bool, known bool) {
	if s.ldb.CheckedSignatures == nil {
		return false, false
	}
	original, modified := s.ldb.CheckedSignatures(fullPath(file))
	foundOriginal, foundModified := s.ldb.CheckedSignatures(fullPath(found))
	better = original && foundModified
	return better, better || modified && foundOriginal
}

// keepInstead tells whether file is kept instead of the copy found first, as chosen in
// the settings; a file with an issue is never preferred to one without, and one without
// takes the place of one with an issue (a copy that could not be read, found first, kept
// the sound one out of the library)
func (s *libraryScan) keepInstead(found ExtendedFileInfo, file ExtendedFileInfo) bool {
	// a copy chosen in Issues wins
	if s.chosen[fullPath(file)] != s.chosen[fullPath(found)] {
		return s.chosen[fullPath(file)]
	}
	if s.flagged(file) != s.flagged(found) {
		return s.flagged(found)
	}
	if s.keepDuplicate == settings.KEEP_AUTO {
		if better, known := s.originalOver(file, found); known {
			return better
		}
	}
	// a copy the check vouched for whole wins over one it checked only partly, which keeps
	// the cleanup from deleting the other copies, unless the settings ask for a kind of file
	if s.keepDuplicate != settings.KEEP_NSP && s.keepDuplicate != settings.KEEP_XCI && s.partly(file) != s.partly(found) {
		return s.partly(found)
	}
	return PreferDuplicate(s.keepDuplicate, found, s.titlesInFile[found], file, s.titlesInFile[file])
}

// addFile puts the titles a file holds in the library, or lists it as an issue when it could
// not be read.
func (s *libraryScan) addFile(file ExtendedFileInfo, isSplit bool, result metadataResult) {
	if result.skip != nil {
		s.skipped[file] = *result.skip
	}
	contentMap, err := result.metadata, result.err

	if err != nil {
		if _, ok := s.skipped[file]; !ok {
			s.skipped[file] = SkippedFile{ReasonText: "unable to determine title-Id / version - " + err.Error(), ReasonCode: REASON_UNRECOGNISED}
		}
		return
	}

	s.titlesInFile[file] = len(contentMap)
	for _, metadata := range contentMap {

		id := strings.ToLower(metadata.TitleId)
		idPrefix, prefixErr := titleIDPrefix(id)
		if prefixErr != nil {
			s.skipped[file] = SkippedFile{ReasonText: "unable to determine title-Id / version - " + prefixErr.Error(), ReasonCode: REASON_UNRECOGNISED}
			continue
		}
		metadata.TitleId = id

		multiContent := len(contentMap) > 1
		switchTitle := &SwitchGameFiles{
			MultiContent: multiContent,
			Updates:      map[int]SwitchFileInfo{},
			Dlc:          map[string]SwitchFileInfo{},
			BaseExist:    false,
			IsSplit:      isSplit,
			LatestUpdate: 0,
		}
		if t, ok := s.titles[idPrefix]; ok {
			switchTitle = t
		}
		s.titles[idPrefix] = switchTitle

		switch kind, _ := metadataKind(metadata); kind {
		case KIND_UPDATE:
			s.addUpdate(switchTitle, file, metadata)
		case KIND_BASE:
			s.addBase(switchTitle, idPrefix, file, metadata)
		default:
			//not an update, and not main TitleAttributes, so treat it as a DLC
			s.addDlc(switchTitle, file, metadata)
		}
	}
}

// addUpdate puts an update in its game, the newest of its copies kept, and the older updates
// listed as such. A copy in the other format (see OtherFormat) is neither a duplicate nor an
// older update of the copy of the library.
func (s *libraryScan) addUpdate(switchTitle *SwitchGameFiles, file ExtendedFileInfo, metadata *switchfs.ContentMetaAttributes) {
	metadata.Type = "Update"
	found := SwitchFileInfo{ExtendedInfo: file, Metadata: metadata}

	if update, ok := switchTitle.Updates[metadata.Version]; ok {
		slot := "update|" + metadata.TitleId + "|" + strconv.Itoa(metadata.Version)
		kept := update
		if OtherFormat(fullPath(update.ExtendedInfo), fullPath(file)) {
			kept = s.addOtherFormat(slot, update, found, func(held, file SwitchFileInfo) bool {
				return s.keepInstead(held.ExtendedInfo, file.ExtendedInfo)
			}, s.competeUpdate)
		} else {
			kept = s.competeUpdate(update, found)
		}
		switchTitle.Updates[metadata.Version] = kept
		if kept.ExtendedInfo != update.ExtendedInfo {
			s.keptChanged(slot, kept.ExtendedInfo)
		}
		return
	}
	switchTitle.Updates[metadata.Version] = found
	if metadata.Version > switchTitle.LatestUpdate {
		if switchTitle.LatestUpdate != 0 {
			s.markOlder(switchTitle.Updates[switchTitle.LatestUpdate].ExtendedInfo, file)
		}
		switchTitle.LatestUpdate = metadata.Version
	} else {
		s.markOlder(file, switchTitle.Updates[switchTitle.LatestUpdate].ExtendedInfo)
	}
}

// markOlder lists an update older than the one the library keeps, or, of the other format (see
// OtherFormat), as kept next to it: a NUP and an NSP or XCI may not hold the same version, and
// neither is deleted for the other.
func (s *libraryScan) markOlder(older ExtendedFileInfo, newer ExtendedFileInfo) {
	if OtherFormat(fullPath(older), fullPath(newer)) {
		s.markOtherFormat(older, newer)
		return
	}
	s.skipped[older] = SkippedFile{ReasonCode: REASON_OLD_UPDATE, ReasonText: "old update file, newer update exist locally (" + fullPath(newer) + ")"}
}

// competeUpdate tells which of two copies of an update of the same version and format stays,
// the other listed as its duplicate.
func (s *libraryScan) competeUpdate(held SwitchFileInfo, file SwitchFileInfo) SwitchFileInfo {
	if s.keepInstead(held.ExtendedInfo, file.ExtendedInfo) {
		s.skipped[held.ExtendedInfo] = SkippedFile{ReasonCode: REASON_DUPLICATE, ReasonText: "duplicate update file (" + fullPath(file.ExtendedInfo) + ")"}
		return file
	}
	s.skipped[file.ExtendedInfo] = SkippedFile{ReasonCode: REASON_DUPLICATE, ReasonText: "duplicate update file (" + fullPath(held.ExtendedInfo) + ")"}
	zap.S().Debugf("-->Duplicate update file found [%v] and [%v]", held.ExtendedInfo.FileName, file.ExtendedInfo.FileName)
	return held
}

// addBase puts the base file of a game in the library, one copy of it kept, with the covers the
// titles database has of it. A copy in the other format (see OtherFormat) is no duplicate of it.
func (s *libraryScan) addBase(switchTitle *SwitchGameFiles, idPrefix string, file ExtendedFileInfo, metadata *switchfs.ContentMetaAttributes) {
	metadata.Type = "Base"
	found := SwitchFileInfo{ExtendedInfo: file, Metadata: metadata}
	if switchTitle.BaseExist {
		slot := "base|" + idPrefix
		held := switchTitle.File
		kept := held
		if OtherFormat(fullPath(held.ExtendedInfo), fullPath(file)) {
			kept = s.addOtherFormat(slot, held, found, s.newerOrKept, s.competeBase)
		} else {
			kept = s.competeBase(held, found)
		}
		switchTitle.File = kept
		if kept.ExtendedInfo != held.ExtendedInfo {
			s.keptChanged(slot, kept.ExtendedInfo)
		}
		return
	}
	switchTitle.File = found
	switchTitle.BaseExist = true

	if s.switchDB == nil {
		return
	}

	if title, ok := s.switchDB.TitlesMap[idPrefix]; ok {
		if title.Attributes.IconUrl != "" {
			s.covers = append(s.covers, coverDownload{title: switchTitle, url: title.Attributes.IconUrl, icon: true})
		}
		if title.Attributes.BannerUrl != "" {
			s.covers = append(s.covers, coverDownload{title: switchTitle, url: title.Attributes.BannerUrl})
		}
	}
}

// competeBase tells which of two copies of a game of the same format stays, the other listed as
// its duplicate. A game rebuilt with its update in it takes the version of the update, while the
// game as it was is version 0: they are not copies of each other, both stay, and the newer is the
// game of the library, the update it holds counted as its update.
func (s *libraryScan) competeBase(held SwitchFileInfo, file SwitchFileInfo) SwitchFileInfo {
	skipped := s.skipped
	if held.Metadata != nil && held.Metadata.Version != file.Metadata.Version {
		if file.Metadata.Version > held.Metadata.Version {
			skipped[held.ExtendedInfo] = SkippedFile{ReasonCode: REASON_DUPLICATE, ReasonText: "base file of another version (" + fullPath(file.ExtendedInfo) + ")", OtherVersion: true}
			return file
		}
		skipped[file.ExtendedInfo] = SkippedFile{ReasonCode: REASON_DUPLICATE, ReasonText: "base file of another version (" + fullPath(held.ExtendedInfo) + ")", OtherVersion: true}
		return held
	}
	if s.keepInstead(held.ExtendedInfo, file.ExtendedInfo) {
		skipped[held.ExtendedInfo] = SkippedFile{ReasonCode: REASON_DUPLICATE, ReasonText: "duplicate base file (" + fullPath(file.ExtendedInfo) + ")"}
		return file
	}
	skipped[file.ExtendedInfo] = SkippedFile{ReasonCode: REASON_DUPLICATE, ReasonText: "duplicate base file (" + fullPath(held.ExtendedInfo) + ")"}
	zap.S().Debugf("-->Duplicate base file found [%v] and [%v]", file.ExtendedInfo.FileName, held.ExtendedInfo.FileName)
	return held
}

// newerOrKept tells whether file takes the place of held, a copy of the same game or DLC: the
// newer version, or for the same version the copy the settings keep.
func (s *libraryScan) newerOrKept(held SwitchFileInfo, file SwitchFileInfo) bool {
	if held.Metadata != nil && file.Metadata != nil && held.Metadata.Version != file.Metadata.Version {
		return file.Metadata.Version > held.Metadata.Version
	}
	return s.keepInstead(held.ExtendedInfo, file.ExtendedInfo)
}

// addDlc puts a DLC in its game, the newest of its copies kept, and the older versions listed as
// such. A copy in the other format (see OtherFormat) is neither a duplicate nor an older version
// of the copy of the library.
func (s *libraryScan) addDlc(switchTitle *SwitchGameFiles, file ExtendedFileInfo, metadata *switchfs.ContentMetaAttributes) {
	found := SwitchFileInfo{ExtendedInfo: file, Metadata: metadata}
	held, ok := switchTitle.Dlc[metadata.TitleId]
	if !ok {
		metadata.Type = "DLC"
		switchTitle.Dlc[metadata.TitleId] = found
		return
	}
	slot := "dlc|" + metadata.TitleId
	kept := held
	if OtherFormat(fullPath(held.ExtendedInfo), fullPath(file)) {
		kept = s.addOtherFormat(slot, held, found, s.newerOrKept, s.competeDlc)
	} else {
		kept = s.competeDlc(held, found)
	}
	if kept.ExtendedInfo == file || s.otherFormat[formatSlot(slot, file.FileName)].ExtendedInfo == file {
		metadata.Type = "DLC"
	}
	switchTitle.Dlc[metadata.TitleId] = kept
	if kept.ExtendedInfo != held.ExtendedInfo {
		s.keptChanged(slot, kept.ExtendedInfo)
	}
}

// competeDlc tells which of two copies of a DLC of the same format stays: the newer version, the
// older listed as such, or for the same version the copy the settings keep, the other listed as
// its duplicate.
func (s *libraryScan) competeDlc(held SwitchFileInfo, file SwitchFileInfo) SwitchFileInfo {
	skipped := s.skipped
	switch {
	case file.Metadata.Version < held.Metadata.Version:
		skipped[file.ExtendedInfo] = SkippedFile{ReasonCode: REASON_OLD_UPDATE, ReasonText: "old DLC file, newer version exist locally (" + fullPath(held.ExtendedInfo) + ")"}
		zap.S().Warnf("-->Old DLC file found [%v] and [%v]", file.ExtendedInfo.FileName, held.ExtendedInfo.FileName)
		return held
	case file.Metadata.Version == held.Metadata.Version && s.keepInstead(held.ExtendedInfo, file.ExtendedInfo):
		skipped[held.ExtendedInfo] = SkippedFile{ReasonCode: REASON_DUPLICATE, ReasonText: "duplicate DLC file (" + fullPath(file.ExtendedInfo) + ")"}
		return file
	case file.Metadata.Version == held.Metadata.Version:
		skipped[file.ExtendedInfo] = SkippedFile{ReasonCode: REASON_DUPLICATE, ReasonText: "duplicate DLC file (" + fullPath(held.ExtendedInfo) + ")"}
		zap.S().Debugf("-->Duplicate DLC file found [%v] and [%v]", file.ExtendedInfo.FileName, held.ExtendedInfo.FileName)
		return held
	}
	// the older version stays listed, like an old update, instead of vanishing
	if held.ExtendedInfo != file.ExtendedInfo {
		skipped[held.ExtendedInfo] = SkippedFile{ReasonCode: REASON_OLD_UPDATE, ReasonText: "old DLC file, newer version exist locally (" + fullPath(file.ExtendedInfo) + ")"}
	}
	return file
}

// addOtherFormat files a copy of a title in the other format than kept, the copy of the library
// (see OtherFormat): a NUP never competes with an NSP or an XCI, only with the other NUP files of
// the title, and the other way round. The best copy of the other format stays next to the copy
// of the library, listed with REASON_OTHER_FORMAT, never as a duplicate or an older version of
// it; the others of its format are its duplicates or older versions, as always. replaces tells
// whether the first copy of the other format takes the place of kept in the library, and compete
// which of two copies of the same format stays, listing the other. It gives the copy of the
// library, kept or file.
func (s *libraryScan) addOtherFormat(slot string, kept SwitchFileInfo, file SwitchFileInfo,
	replaces func(held, file SwitchFileInfo) bool, compete func(held, file SwitchFileInfo) SwitchFileInfo) SwitchFileInfo {
	if s.otherFormat == nil {
		s.otherFormat = map[string]SwitchFileInfo{}
	}
	fileSlot, keptSlot := formatSlot(slot, fullPath(file.ExtendedInfo)), formatSlot(slot, fullPath(kept.ExtendedInfo))
	held, ok := s.otherFormat[fileSlot]
	if !ok {
		if _, taken := s.otherFormat[keptSlot]; !taken && replaces(kept, file) {
			s.otherFormat[keptSlot] = kept
			s.markOtherFormat(kept.ExtendedInfo, file.ExtendedInfo)
			return file
		}
		s.otherFormat[fileSlot] = file
		s.markOtherFormat(file.ExtendedInfo, kept.ExtendedInfo)
		return kept
	}
	if winner := compete(held, file); winner.ExtendedInfo == file.ExtendedInfo {
		s.otherFormat[fileSlot] = file
		s.markOtherFormat(file.ExtendedInfo, kept.ExtendedInfo)
	}
	return kept
}

// formatSlot is the key of a slot for the copies of one format (see fileFormat).
func formatSlot(slot string, path string) string {
	return slot + "|" + fileFormat(path)
}

// keptChanged names the new copy of the library in the reason of the copies of the other formats
// of its slot (see addOtherFormat).
func (s *libraryScan) keptChanged(slot string, kept ExtendedFileInfo) {
	for _, format := range []string{formatInstall, formatNup, formatNx} {
		held, ok := s.otherFormat[slot+"|"+format]
		if !ok {
			continue
		}
		if reason, listed := s.skipped[held.ExtendedInfo]; listed && reason.ReasonCode == REASON_OTHER_FORMAT {
			s.skipped[held.ExtendedInfo] = otherFormatReason(kept)
		}
	}
}

// markOtherFormat lists file as the copy in the other format of kept, the copy of the library
// (see OtherFormat). A reason it has already stays: it was read by its name only, or it is a
// duplicate as the copy of another title it holds.
func (s *libraryScan) markOtherFormat(file ExtendedFileInfo, kept ExtendedFileInfo) {
	if reason, listed := s.skipped[file]; listed && reason.ReasonCode != REASON_OTHER_FORMAT {
		return
	}
	s.skipped[file] = otherFormatReason(kept)
}

// otherFormatReason is the reason of a copy of a title in the other format than kept, the copy
// of the library. Its text ends with the path of kept in parentheses, and has no other ones
// (see KeptBy).
func otherFormatReason(kept ExtendedFileInfo) SkippedFile {
	return SkippedFile{ReasonCode: REASON_OTHER_FORMAT,
		ReasonText: "same game in the other format, a NUP for emulators and an NSP or XCI to install: both kept (" + fullPath(kept) + ")"}
}

// the formats a game may be in side by side, never deleted for each other (see OtherFormat)
const (
	formatInstall = "install"
	formatNup     = "nup"
	formatNx      = "nx"
)

// fileFormat is the format of a file of games: a NUP, a .nx, or an NSP, NSZ, XCI or XCZ. A file
// split in parts is told by its path: its first part ("00") is in a folder named like the file.
func fileFormat(name string) string {
	switch {
	case switchfs.IsNupFile(name):
		return formatNup
	case switchfs.IsNxFile(name):
		return formatNx
	}
	return formatInstall
}

// OtherFormat tells two copies of a game in different formats: a NUP, a .nx, an NSP or XCI. A NUP
// and a .nx hold the game decrypted, for emulators, each with its own reader, an NSP or an XCI
// holds it to be installed, and they may not hold the same version: the same game in two of them
// is kept in both, and neither is ever deleted as a duplicate of the other.
func OtherFormat(a string, b string) bool {
	return fileFormat(a) != fileFormat(b)
}

// KeptInOtherFormat tells a duplicate whose copy kept is of the other format (see OtherFormat),
// or a base game of another version than the copy kept (see SkippedFile.OtherVersion): neither
// is deleted for the other. The scan lists a copy of the other format as REASON_OTHER_FORMAT, never
// as a duplicate; a library cached by an older version may still list it so.
func KeptInOtherFormat(file ExtendedFileInfo, skipped SkippedFile) bool {
	if skipped.ReasonCode == REASON_OTHER_FORMAT {
		return true
	}
	if skipped.ReasonCode != REASON_DUPLICATE {
		return false
	}
	if skipped.OtherVersion {
		return true
	}
	kept := KeptBy(skipped.ReasonText)
	return kept != "" && OtherFormat(fullPath(file), kept)
}

// PreferDuplicate tells whether the copy file is kept instead of found, the copy of the same
// title found first, by the choice of the settings (keep). A file with several titles holds
// other content too: it is never deleted while it holds anything the library keeps, so
// letting the app choose keeps it and makes the separate copy the duplicate. An original goes
// before a modified copy then, which the scan looks at first (see originalOver).
func PreferDuplicate(keep string, found ExtendedFileInfo, foundTitles int, file ExtendedFileInfo, fileTitles int) bool {
	cartridge := func(f ExtendedFileInfo) bool {
		name := strings.ToLower(f.FileName)
		return strings.HasSuffix(name, ".xci") || strings.HasSuffix(name, ".xcz")
	}
	switch keep {
	case settings.KEEP_NSP:
		return cartridge(found) && !cartridge(file)
	case settings.KEEP_XCI:
		return !cartridge(found) && cartridge(file)
	case settings.KEEP_AUTO:
		if (foundTitles > 1) != (fileTitles > 1) {
			return fileTitles > 1
		}
		return file.Size > 0 && file.Size < found.Size
	}
	return false
}

// metadataResult is what reading one file found. Workers fill it in parallel; it is applied
// to the library afterwards, in the order of the files.
type metadataResult struct {
	metadata map[string]*switchfs.ContentMetaAttributes
	// why the file is listed as an issue, even if it was identified
	skip *SkippedFile
	err  error
	// set when the metadata was read from the file and should be cached under this key
	cacheKey string
}

// needsAttributes tells cached data of a game the titles database does not know, read before
// the app read the attributes of games or every language of their names apart: only the game
// itself can tell its name and that it is a demo, so it is read again, once.
func (ldb *LocalSwitchDBManager) needsAttributes(metadata map[string]*switchfs.ContentMetaAttributes) bool {
	if ldb.titles == nil {
		return false
	}
	for _, meta := range metadata {
		if meta == nil || meta.Ncap == nil || (meta.Ncap.AttributesRead && meta.Ncap.NamesRead && meta.Ncap.PublishersRead) {
			continue
		}
		// read before the names were read apart and left without any name: the Simplified
		// Chinese one was lost, whatever the titles database knows of the game
		if !meta.Ncap.NamesRead && !hasName(meta.Ncap) {
			return true
		}
		if prefix, err := TitleIDPrefix(meta.TitleId); err == nil {
			if _, known := ldb.titles.TitlesMap[prefix]; !known {
				return true
			}
		}
	}
	return false
}

// needsNames tells cached data whose names may have been read wrongly: older versions read the
// names of control data that keeps them compressed shifted, in other languages and always
// without a publisher. Only data without any publisher can be such: it is read again, once.
func needsNames(metadata map[string]*switchfs.ContentMetaAttributes) bool {
	for _, meta := range metadata {
		if meta != nil && meta.Ncap != nil && !meta.Ncap.CompressedNamesRead && !hasPublisher(meta.Ncap) {
			return true
		}
	}
	return false
}

// hasPublisher tells whether control data names its publisher in any language.
func hasPublisher(nacp *switchfs.Nacp) bool {
	for _, title := range nacp.TitleName {
		if strings.TrimSpace(title.Publisher) != "" {
			return true
		}
	}
	return false
}

// needsNacp tells cached data of a game or an update read without its NACP (its names and its
// version) with keys of an older generation than the ones loaded, or cached before that was
// noted: the keys may have lacked its generation, so it is read again, once per generation. Data
// read before the NACP was looked for with the title key of the ticket of the package is read
// again, once.
func needsNacp(metadata map[string]*switchfs.ContentMetaAttributes, generation int) bool {
	for _, meta := range metadata {
		if meta != nil && meta.Ncap == nil && (meta.Type == "BASE" || meta.Type == "UPD") && (meta.NacpTriedKeys < generation+1 || !meta.NacpTitleKeys) {
			return true
		}
	}
	return false
}

// needsNcaLz4 tells cached data of an NSP read before the app looked whether the program of its
// game or update is stored with the LZ4 of its NCA (see ContentMetaAttributes.NcaLz4): it is
// read again, once.
func needsNcaLz4(fileName string, metadata map[string]*switchfs.ContentMetaAttributes) bool {
	if !strings.HasSuffix(strings.ToLower(fileName), ".nsp") {
		return false
	}
	for _, meta := range metadata {
		if meta != nil && !meta.NcaLz4Read {
			if kind, _ := metadataKind(meta); kind != KIND_DLC {
				return true
			}
		}
	}
	return false
}

// needsMetaId tells cached data of an NSP or an XCI holding several titles read before the
// library noted the metadata NCA of each title (see ContentMetaAttributes.MetaId): the checks
// could not tell which title a modified metadata NCA is of. It is read again, once.
func needsMetaId(fileName string, metadata map[string]*switchfs.ContentMetaAttributes) bool {
	name := strings.ToLower(fileName)
	if len(metadata) < 2 || !(strings.HasSuffix(name, ".nsp") || strings.HasSuffix(name, ".nsz") || strings.HasSuffix(name, ".xci") || strings.HasSuffix(name, ".xcz")) {
		return false
	}
	for _, meta := range metadata {
		if meta != nil && !meta.MetaIdRead {
			return true
		}
	}
	return false
}

// needsStorage tells cached data of a file read before the library noted how the file keeps its
// NCA files (see ContentMetaAttributes.Storage).
func needsStorage(metadata map[string]*switchfs.ContentMetaAttributes) bool {
	for _, meta := range metadata {
		if meta != nil && meta.Storage == "" {
			return true
		}
	}
	return false
}

// noteStorage notes in the data of a file how it keeps its NCA files, the same for each of its
// titles, from the headers of its NCZ files; it reports whether they could be read. A file that
// cannot be read is left without it, and tried again on the next scan.
func noteStorage(filePath string, metadata map[string]*switchfs.ContentMetaAttributes) bool {
	storage, err := switchfs.ReadStorage(filePath)
	if err != nil {
		zap.S().Debugf("[file:%v] how it is stored could not be read [reason: %v]", filepath.Base(filePath), err)
		return false
	}
	for _, meta := range metadata {
		if meta != nil {
			meta.Storage = storage
		}
	}
	return true
}

// noteNacpTried notes in the data of a file just read the generation of the keys its games and
// updates without a NACP were read with.
func noteNacpTried(metadata map[string]*switchfs.ContentMetaAttributes, generation int) {
	for _, meta := range metadata {
		if meta != nil && meta.Ncap == nil && (meta.Type == "BASE" || meta.Type == "UPD") {
			meta.NacpTriedKeys = generation + 1
			meta.NacpTitleKeys = true
		}
	}
}

// hasName tells whether a game gives itself a name in any language.
func hasName(nacp *switchfs.Nacp) bool {
	for _, title := range nacp.TitleName {
		if strings.Trim(title.Title, " -_.?·") != "" {
			return true
		}
	}
	return false
}

// readGameMetadata identifies a file: from the cache, by reading it with the keys (a NUP,
// which is not encrypted, without them), or from its name. It is safe to call from several
// goroutines.
func (ldb *LocalSwitchDBManager) readGameMetadata(file ExtendedFileInfo) metadataResult {
	result := metadataResult{}
	filePath := filepath.Join(file.BaseFolder, file.FileName)
	keys, _ := settings.SwitchKeys()
	fileKey := filePath + "|" + file.FileName + "|" + strconv.Itoa(int(file.Size))

	if switchfs.IsEmulatorFile(filePath) {
		nx := switchfs.IsNxFile(filePath)
		// read again when the reader of the NUP or .nx files tells more of them, and when the file
		// changed without changing its size (a tool that edits its name or icon in place, a .nx
		// given an update or a DLC)
		if nx {
			fileKey += "|nx" + strconv.Itoa(switchfs.NxReaderVersion)
		} else {
			fileKey += "|nup" + strconv.Itoa(switchfs.NupReaderVersion)
		}
		if info, err := os.Stat(filePath); err == nil {
			fileKey += "|" + strconv.FormatInt(info.ModTime().UnixNano(), 10)
		}
		// split in parts: the first one alone does not tell when the others change
		if switchfs.WholeFile(filePath) != filePath {
			if size, err := switchfs.WholeSize(filePath); err == nil {
				fileKey += "|" + strconv.FormatInt(size, 10)
			}
		}
		var metadata map[string]*switchfs.ContentMetaAttributes
		if err := ldb.db.GetEntry(DB_TABLE_FILE_SCAN_METADATA, fileKey, &metadata); err != nil {
			zap.S().Warnf("%v", err)
		}
		// what a NUP or a .nx tells does not depend on the keys: what was read once stays true
		if metadata != nil {
			result.metadata = metadata
			return result
		}
		read, kind := switchfs.ReadNupMetadata, "NUP"
		if nx {
			read, kind = switchfs.ReadNxMetadata, ".nx"
		}
		metadata, err := read(filePath)
		if err == nil && len(metadata) == 0 {
			err = errors.New("no title ID in the file")
		}
		if err == nil {
			result.metadata = metadata
			result.cacheKey = fileKey
			return result
		}
		reason := readErrorText(kind, err)
		if !nx && switchfs.NupEmulatorsRefuse(err) {
			reason += "; " + switchfs.NupEmulatorsRefuseToo
		}
		result.skip = &SkippedFile{ReasonCode: REASON_MALFORMED_FILE, ReasonText: reason, CutShort: CutShort(err, "")}
		zap.S().Warnf("[file:%v] failed to read %v [reason: %v]", file.FileName, kind, err)
	} else if keys != nil && keys.GetKey("header_key") != "" {
		_, _, generation := settings.KeysSummary()
		var metadata map[string]*switchfs.ContentMetaAttributes
		if err := ldb.db.GetEntry(DB_TABLE_FILE_SCAN_METADATA, fileKey, &metadata); err != nil {
			zap.S().Warnf("%v", err)
		}
		if metadata != nil && !ldb.needsAttributes(metadata) && !needsNacp(metadata, generation) && !needsNcaLz4(file.FileName, metadata) && !needsMetaId(file.FileName, metadata) && !needsNames(metadata) {
			result.metadata = metadata
			// data cached before the storage was noted: only the headers of the NCZ are read,
			// and the data is cached again with it
			if needsStorage(metadata) && noteStorage(filePath, metadata) {
				result.cacheKey = fileKey
			}
			return result
		}

		var err error
		fileName := strings.ToLower(file.FileName)
		kind := ""
		if strings.HasSuffix(fileName, "nsp") ||
			strings.HasSuffix(fileName, "nsz") {
			kind = "NSP"
			metadata, err = switchfs.ReadNspMetadata(filePath)
		} else if strings.HasSuffix(fileName, "xci") ||
			strings.HasSuffix(fileName, "xcz") {
			kind = "XCI"
			metadata, err = switchfs.ReadXciMetadata(filePath)
		} else if strings.HasSuffix(fileName, "00") {
			kind = "split files"
			metadata, err = fileio.ReadSplitFileMetadata(filePath)
		}
		if err == nil && len(metadata) == 0 && kind != "" {
			// a file without content metadata cannot be identified: report it
			metadata = nil
			err = errors.New("no content metadata found")
		}
		if err != nil {
			result.skip = &SkippedFile{ReasonCode: REASON_MALFORMED_FILE, ReasonText: readErrorText(kind, err), CutShort: CutShort(err, "")}
			zap.S().Warnf("[file:%v] failed to read %v [reason: %v]", file.FileName, kind, err)
		}
		if metadata != nil {
			noteNacpTried(metadata, generation)
			noteStorage(filePath, metadata)
			result.metadata = metadata
			result.cacheKey = fileKey
			return result
		}
	}

	//fallback to parse data from filename; a file split in parts by the name of its folder
	name := filepath.Base(switchfs.WholeFile(filePath))
	titleId, _ := parseTitleIdFromFileName(name)
	version, _ := parseVersionFromFileName(name)

	if titleId == nil || version == nil {
		result.err = errors.New("unable to determine titleId / version")
		return result
	}
	result.metadata = map[string]*switchfs.ContentMetaAttributes{*titleId: {TitleId: *titleId, Version: *version}}

	// the file is still listed in the library, so explain why it also appears as an issue
	if result.skip != nil && result.skip.ReasonCode == REASON_MALFORMED_FILE {
		result.skip.ReasonCode = REASON_FILENAME_FALLBACK
		result.skip.ReasonText = "identified by file name only, " + result.skip.ReasonText
	}

	return result
}

func parseVersionFromFileName(fileName string) (*int, error) {
	res := versionRegex.FindStringSubmatch(fileName)
	if len(res) != 2 {
		return nil, errors.New("failed to parse name - no version id found")
	}
	ver, err := strconv.Atoi(res[1])
	if err != nil {
		return nil, errors.New("failed to parse name - no version id found")
	}
	return &ver, nil
}

func parseTitleIdFromFileName(fileName string) (*string, error) {
	res := titleIdRegex.FindStringSubmatch(fileName)

	if len(res) != 2 {
		return nil, errors.New("failed to parse name - no title id found")
	}
	titleId := strings.ToLower(res[1])
	return &titleId, nil
}

func ParseTitleNameFromFileName(fileName string) string {
	ind := strings.Index(fileName, "[")
	if ind != -1 {
		return fileName[:ind]
	}
	return fileName
}

// fileNameVersion is the version a dump or a file name may end with: "_v1.1.0", " v1.0.2",
// "Resortv1.1.0". A number with no dot ("FIFA 23", "Game 2") is part of the name.
var fileNameVersion = regexp.MustCompile(`[\s_.-]*[vV]?\d+(?:\.\d+)+$`)

// camelBreak is where a name written without spaces changes from a small letter to a capital.
var camelBreak = regexp.MustCompile(`(\p{Ll})(\p{Lu})`)

// ReadableTitleName is a name taken from a file or dump name made readable, for a game whose
// files give no name of their own: underscores are spaces, a version at its end goes, and a
// name of three words or more written together ("NintendoSwitchSportsResort") is parted into
// its words. A name with spaces keeps its letters as they are ("McPixel", "eBaseball").
func ReadableTitleName(name string) string {
	name = strings.TrimSpace(name)
	clean := strings.TrimSpace(fileNameVersion.ReplaceAllString(strings.ReplaceAll(name, "_", " "), ""))
	if !strings.ContainsAny(clean, " \t") && len(camelBreak.FindAllStringIndex(clean, -1)) >= 2 {
		clean = camelBreak.ReplaceAllString(clean, "$1 $2")
	}
	clean = strings.Join(strings.Fields(clean), " ")
	if clean == "" {
		return name
	}
	return clean
}

func fullPath(file ExtendedFileInfo) string {
	return filepath.Join(file.BaseFolder, file.FileName)
}

// Path is the path of the file; for a file split in parts, of its first part (see
// switchfs.WholeFile).
func (file ExtendedFileInfo) Path() string {
	return fullPath(file)
}

// readErrorText explains why a file could not be read, with a hint for missing keys.
func readErrorText(kind string, err error) string {
	var missingKey *switchfs.MissingKeyError
	if errors.As(err, &missingKey) {
		return fmt.Sprintf("failed to read %v: prod.keys has no %v. The title needs keys from a newer firmware: "+
			"update prod.keys, or add [TitleID][vVersion] to the file name", kind, missingKey.KeyName)
	}
	return fmt.Sprintf("failed to read %v [reason: %v]", kind, err)
}

// metadataKind is the kind of a content read from its metadata, which names it exactly,
// else from its title ID.
func metadataKind(metadata *switchfs.ContentMetaAttributes) (string, error) {
	switch strings.ToUpper(metadata.Type) {
	case "BASE":
		return KIND_BASE, nil
	case "UPD", "UPDATE":
		return KIND_UPDATE, nil
	case "DLC":
		return KIND_DLC, nil
	}
	return ContentKind(metadata.TitleId)
}
