package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/activity"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// Installing over the network: the library is listed for the installers of the console, so a
// user installs their own games on their own consoles without copying them to the SD card.
//
//   - /install/dbi/ lists folders and files as the directory listing of nginx, which DBI reads
//     as a source of the kind ApacheHTTP: Games, Updates, DLC and a folder per game.
//   - /install/tinfoil is the index of the kind of Tinfoil, which CyberFoil reads too.
//   - /install/ownfoil is the shop of the kind of Ownfoil, which Sphaira reads (netownfoil.go).
//   - /install/f/{id}/{name} is a file of the index.
//
// It is off until it is turned on in Settings, it needs users (never without a password) and it
// answers only on the local network unless allowed. A console signs in with an API key made
// for it, of the role Console, sent as the password: it can list and download, nothing else.
//
// The files in the experimental formats of NXPress (NCZSECT2, NCZSECT3), which the installers
// refuse, are given as a package they read, made while it is downloaded (see
// switchfs.InstallStream): the NCA of those NCZ decompressed, everything else as it is.

const (
	NET_INSTALL_PREFIX = "/install/"
	netInstallDbi      = NET_INSTALL_PREFIX + "dbi/"
	netInstallTinfoil  = NET_INSTALL_PREFIX + "tinfoil"
	netInstallFiles    = NET_INSTALL_PREFIX + "f/"
	// what the console will see, counted for Settings
	netInstallSummaryPath = "/settings/net-install/summary"
	// the longest message of the index
	maxNetInstallMessage = 200

	// the folders of the DBI listing
	netFolderGames   = "Games"
	netFolderUpdates = "Updates"
	netFolderDlc     = "DLC"
	netFolderByGame  = "By game"
)

// netInstallExtensions are the files an installer takes; a NUP is for emulators.
var netInstallExtensions = map[string]bool{".nsp": true, ".nsz": true, ".xci": true, ".xcz": true}

// netFile is a file of the library as an installer sees it.
type netFile struct {
	id   string
	path string
	// the name given: the name of the game, its title ID and version, and the extension of what
	// is given
	name    string
	size    int64
	kind    string
	game    string
	modTime time.Time
	// the package made for the installer, when the file holds an experimental NCZ
	stream *switchfs.InstallStream
	// for the catalog of NXDock: the game it belongs to (its key in the library), the title ID
	// and version of the file, the firmware it needs, the cover of the game and the name of a DLC
	gameKey, titleId, cover, dlcName string
	version, requiredSystem          int
	// the version the file shows (1.2.0), for the shop of Sphaira
	displayVersion string
	// how the file keeps its NCA files, as the library noted it (see switchfs.FileFacts.Storage):
	// "" when it is not known
	storage string
}

// netInstallEnabled tells whether the network install answers. The demo shows it on, with its
// made-up consoles (democonsoles.go), but its installers answer nothing (netInstallGate).
func netInstallEnabled(s *settings.AppSettings) bool {
	return s.NetInstall.Enabled || isDemoMode()
}

// consoleAllowed is what a key of the role Console may ask: reading the paths of /install/,
// telling the answer to an install sent from the web and what is installed on the console,
// uploading a save of a game, a game it dumped and a report of what went wrong, and what its
// queue does; the choices it makes for each game, and how far the check of all its games is.
func consoleAllowed(r *http.Request) bool {
	// and the shop of the kind of Ownfoil that Sphaira reads: its hello and its queries
	if netOwnfoilPath(r) {
		return true
	}
	if r.Method == http.MethodPost {
		return r.URL.Path == netInstallPushAnswer || r.URL.Path == netInstallInventory || netSaveUploadPath(r.URL.Path) ||
			r.URL.Path == netInstallQueue || r.URL.Path == netInstallQueueDone || r.URL.Path == netInstallReport ||
			// and the choices it makes for a game, and how far the check of all its games is
			r.URL.Path == netInstallPrefs || r.URL.Path == netInstallVerifyResult ||
			// and a game asked for with its parental controls on
			r.URL.Path == netInstallAsks ||
			// and which of its games have cheats: nothing is kept of it
			r.URL.Path == netInstallCheatsList
	}
	if r.Method == http.MethodPut {
		return netDumpUploadPath(r.URL.Path)
	}
	if r.Method == http.MethodDelete {
		// a save of its user, never a pinned one
		return netSaveDeletePath(r.URL.Path)
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return strings.HasPrefix(path.Clean(r.URL.Path)+"/", NET_INSTALL_PREFIX)
}

// netInstallStreams remembers what was read of the files with experimental NCZ, by path, size
// and time, so a listing does not open every NSZ again.
type netInstallStreams struct {
	mutex sync.Mutex
	known map[string]netStreamEntry
}

type netStreamEntry struct {
	size    int64
	modTime time.Time
	stream  *switchfs.InstallStream
}

func (c *netInstallStreams) get(path string, info os.FileInfo) *switchfs.InstallStream {
	c.mutex.Lock()
	if entry, ok := c.known[path]; ok && entry.size == info.Size() && entry.modTime.Equal(info.ModTime()) {
		c.mutex.Unlock()
		return entry.stream
	}
	c.mutex.Unlock()
	stream, err := switchfs.OpenInstallStream(path)
	if err != nil || stream.Translated == 0 {
		// a damaged file is served as it is: the installer tells what is wrong with it
		stream = nil
	}
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.known == nil || len(c.known) > 20000 {
		c.known = map[string]netStreamEntry{}
	}
	c.known[path] = netStreamEntry{size: info.Size(), modTime: info.ModTime(), stream: stream}
	return stream
}

// netFileId names a file in the addresses: the start of the hash of its path.
func netFileId(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:8])
}

// netSafeName takes out of a name what a file system of the console or an address cannot hold.
func netSafeName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7F || strings.ContainsRune(`/\:*?"<>|#%`, r) {
			return -1
		}
		return r
	}, name)
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if len([]rune(cleaned)) > 120 {
		cleaned = string([]rune(cleaned)[:120])
	}
	return strings.TrimSpace(strings.Trim(cleaned, ". "))
}

// netFiles lists the files of the library an installer takes: every game, the newest update of
// each (or all of them) and every DLC.
func (web *Web) netFiles(options settings.NetInstallOptions) []netFile {
	_, localDB := web.state.get()
	return web.netFilesOf(localDB, options, nil)
}

// netFilesOf is netFiles of this library, telling progress (if not nil) how many games it has
// looked at, of how many, every few games.
func (web *Web) netFilesOf(localDB *db.LocalSwitchFilesDB, options settings.NetInstallOptions, progress func(seen, total int)) []netFile {
	switchDB, _ := web.state.get()
	files := []netFile{}
	if localDB == nil {
		return files
	}
	seen := map[string]bool{}
	add := func(file db.SwitchFileInfo, kind string, game string, dlcName string, gameKey string, cover string) {
		info := compressedSinceScan(file.ExtendedInfo)
		full := filepath.Join(info.BaseFolder, info.FileName)
		extension := strings.ToLower(filepath.Ext(info.FileName))
		if !netInstallExtensions[extension] || seen[full] || web.linksIntoData(full) {
			return
		}
		size, modTime := info.Size, time.Time{}
		stat, err := os.Stat(full)
		if !isDemoMode() {
			if err != nil || stat.IsDir() {
				return
			}
			size, modTime = stat.Size(), stat.ModTime()
		}
		seen[full] = true
		entry := netFile{id: netFileId(full), path: full, size: size, kind: kind, game: game, modTime: modTime,
			gameKey: gameKey, cover: cover, dlcName: dlcName}
		if file.Metadata != nil {
			entry.titleId, entry.version = strings.ToUpper(file.Metadata.TitleId), file.Metadata.Version
			entry.requiredSystem = int(file.Metadata.RequiredTitleVersion)
			entry.storage = file.Metadata.Storage
			if file.Metadata.Ncap != nil {
				entry.displayVersion = file.Metadata.Ncap.DisplayVersion
			}
		}
		if (extension == ".nsz" || extension == ".xcz") && !isDemoMode() {
			if stream := web.netStreams.get(full, stat); stream != nil {
				entry.stream, entry.size, extension = stream, stream.Size(), stream.Extension()
			}
		}
		name := netSafeName(strings.TrimSuffix(info.FileName, filepath.Ext(info.FileName)))
		if file.Metadata != nil {
			// the title ID and the version in the name, which Tinfoil needs and DBI shows
			base := netSafeName(game)
			if kind == netFolderDlc {
				// the name of the DLC, which usually starts with the one of its game
				base = netSafeName(dlcName)
				if base == "" {
					base = netSafeName(db.ParseTitleNameFromFileName(info.FileName))
				}
			}
			if base == "" {
				base = name
			}
			name = fmt.Sprintf("%s [%s][v%d]", base, strings.ToUpper(file.Metadata.TitleId), file.Metadata.Version)
		}
		if name == "" {
			name = entry.id
		}
		entry.name = name + extension
		files = append(files, entry)
	}
	total, seenTitles := len(localDB.TitlesMap), 0
	for key, title := range localDB.TitlesMap {
		seenTitles++
		if progress != nil && seenTitles%50 == 0 {
			progress(seenTitles, total)
		}
		if title.File.Metadata == nil && len(title.Updates) == 0 && len(title.Dlc) == 0 {
			continue
		}
		cover := ""
		if switchDB != nil {
			cover = gameIcon(switchDB, key, title)
		} else {
			cover = title.Icon
		}
		game := ""
		var known *db.SwitchTitle
		if title.File.Metadata != nil {
			if prefix, err := db.TitleIDPrefix(title.File.Metadata.TitleId); err == nil && switchDB != nil {
				known = switchDB.TitlesMap[prefix]
			}
			game = getLocalTitleName(known, title)
		}
		if game == "" {
			game = strings.TrimSpace(db.ParseTitleNameFromFileName(title.File.ExtendedInfo.FileName))
		}
		if game == "" && title.File.Metadata == nil {
			// only updates or DLC: the game is named by the titles database or by their files
			game, known = netNameWithoutBase(switchDB, title)
		}
		// the name given by hand on the page is the one the consoles show too (NXDock #25)
		if edited, _ := switchDB.EditedTitle(key + "000"); edited.Name != "" {
			game = edited.Name
		}
		if title.BaseExist && !title.IsSplit {
			add(title.File, netFolderGames, game, "", key, cover)
		}
		versions := make([]int, 0, len(title.Updates))
		for version := range title.Updates {
			versions = append(versions, version)
		}
		sort.Ints(versions)
		for _, version := range versions {
			if options.AllUpdates || version == title.LatestUpdate {
				add(title.Updates[version], netFolderUpdates, game, "", key, cover)
			}
		}
		for _, id := range sortedKeys(title.Dlc) {
			dlcName := ""
			if known != nil {
				if entry, ok := known.Dlc[id]; ok {
					dlcName = entry.Name
				}
			}
			add(title.Dlc[id], netFolderDlc, game, dlcName, key, cover)
		}
	}
	sort.SliceStable(files, func(i, j int) bool {
		if !strings.EqualFold(files[i].game, files[j].game) {
			return strings.ToLower(files[i].game) < strings.ToLower(files[j].game)
		}
		return files[i].name < files[j].name
	})
	return files
}

// netNameWithoutBase names a title of the library that has no game, only updates or DLC: the name
// the titles database has for the title ID of one of them (with that title, for the names of the
// DLC), else the name in the file name of one of them. The newest update first, then the DLC.
func netNameWithoutBase(switchDB *db.SwitchTitlesDB, title *db.SwitchGameFiles) (string, *db.SwitchTitle) {
	versions := make([]int, 0, len(title.Updates))
	for version := range title.Updates {
		versions = append(versions, version)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(versions)))
	files := make([]db.SwitchFileInfo, 0, len(versions)+len(title.Dlc))
	for _, version := range versions {
		files = append(files, title.Updates[version])
	}
	for _, id := range sortedKeys(title.Dlc) {
		files = append(files, title.Dlc[id])
	}
	fallback := ""
	for _, file := range files {
		if file.Metadata != nil && switchDB != nil {
			if prefix, err := db.TitleIDPrefix(file.Metadata.TitleId); err == nil {
				if known := switchDB.TitlesMap[prefix]; known != nil && usableName(known.Attributes.Name) {
					return known.Attributes.Name, known
				}
			}
		}
		if fallback == "" {
			name := strings.TrimSuffix(file.ExtendedInfo.FileName, filepath.Ext(file.ExtendedInfo.FileName))
			fallback = strings.TrimSpace(db.ParseTitleNameFromFileName(name))
		}
	}
	return fallback, nil
}

// The list of files is taken as it is until the library changes: replaced by a scan (which the
// watcher starts when files change in the folders), or changed by the app (see libraryStamp).
// Making the list looks at every file of the library, which on a NAS with a big library takes
// minutes the first time (each NSZ and XCZ is opened) and many seconds after, so it is not made
// again on a timer: an older list is still given at once, and made again behind it. A file given
// is checked on the disk when it is sent (netFileChanged).

// libraryStamp tells the library as it is: it changes when the library is replaced, and when the
// app changes what the cached results depend on (invalidateDerived).
type libraryStamp struct {
	state      uint64
	generation uint64
}

func (web *Web) libraryStamp() libraryStamp {
	state := web.state.Version()
	web.cache.mutex.Lock()
	defer web.cache.mutex.Unlock()
	return libraryStamp{state: state, generation: web.cache.generation}
}

// netCatalogWait is how long a console waits for a list that is being made before it is told to
// ask again: less than the time NXDock waits for an answer. A variable for the tests.
var netCatalogWait = 10 * time.Second

// netFilesCache is the list of files given last, and the same files by id. One list is made at a
// time: the ones who ask for it meanwhile wait for that one.
type netFilesCache struct {
	mutex      sync.Mutex
	localDB    *db.LocalSwitchFilesDB
	allUpdates bool
	// the library the list was made for (see libraryStamp)
	stamp libraryStamp
	files []netFile
	byId  map[string]netFile
	// the covers the list names, which are the only images given to a console (with the covers
	// of these games in another language, see netCoverKnown)
	covers map[string]bool
	// the games of the list, by their key in the library
	games []string
	// the covers of the games of the list in the languages of the interface (see netCoverKnown):
	// made when a console asks for a cover the list does not name, for this titles database and
	// setting, and made again on a miss at most every netLanguageCoversAge, as a cover in a
	// language counts only once its image is downloaded (languageImageReady)
	langCovers         map[string]bool
	langCoversSwitchDB *db.SwitchTitlesDB
	langCoversSetting  bool
	langCoversMade     time.Time
	// grows each time the list is kept or forgotten: covers made for an older list are not kept
	listStamp int
	// generation grows when the list is forgotten: a list made before is not taken after
	generation int
	// the list being made, and for which library, options and generation
	making           chan struct{}
	makingLocalDB    *db.LocalSwitchFilesDB
	makingAllUpdates bool
	makingGeneration int
	// how many files of the library the list being made has looked at, and of how many
	makingDone, makingTotal int
}

// netFilesMake starts making the list for this library and these options, unless it is being
// made already, and gives what is closed when it is made. The cache is locked by the caller.
func (web *Web) netFilesMake(localDB *db.LocalSwitchFilesDB, options settings.NetInstallOptions) chan struct{} {
	cache := &web.netList
	if cache.making != nil && cache.makingLocalDB == localDB && cache.makingAllUpdates == options.AllUpdates &&
		cache.makingGeneration == cache.generation {
		return cache.making
	}
	done := make(chan struct{})
	cache.making, cache.makingLocalDB, cache.makingAllUpdates, cache.makingGeneration = done, localDB, options.AllUpdates, cache.generation
	cache.makingDone, cache.makingTotal = 0, 0
	generation := cache.generation
	web.backgroundWork.Add(1)
	go func() {
		defer web.backgroundWork.Add(-1)
		defer close(done)
		// taken before the files are looked at: a change meanwhile makes the list again
		stamp := web.libraryStamp()
		files := web.netFilesOf(localDB, options, func(seen, total int) {
			cache.mutex.Lock()
			if cache.making == done {
				cache.makingDone, cache.makingTotal = seen, total
			}
			cache.mutex.Unlock()
		})
		byId := make(map[string]netFile, len(files))
		covers := map[string]bool{}
		games, seenGames := []string{}, map[string]bool{}
		for _, file := range files {
			byId[file.id] = file
			if file.cover != "" {
				covers[file.cover] = true
			}
			if !seenGames[file.gameKey] {
				seenGames[file.gameKey] = true
				games = append(games, file.gameKey)
			}
		}
		cache.mutex.Lock()
		defer cache.mutex.Unlock()
		if cache.making == done {
			cache.making = nil
		}
		if generation != cache.generation {
			return
		}
		cache.localDB, cache.allUpdates, cache.stamp, cache.files, cache.byId = localDB, options.AllUpdates, stamp, files, byId
		cache.covers, cache.games = covers, games
		cache.langCovers = nil
		cache.listStamp++
	}()
	return done
}

// netFilesReady gives the list of this library and these options, waiting for it at most wait
// (forever when wait is 0). An older list of the same library is given at once and made again
// behind it. ok is false when the list was not made in time.
func (web *Web) netFilesReady(options settings.NetInstallOptions, wait time.Duration) ([]netFile, map[string]netFile, bool) {
	_, localDB := web.state.get()
	cache := &web.netList
	deadline := time.Now().Add(wait)
	for {
		stamp := web.libraryStamp()
		cache.mutex.Lock()
		if cache.files != nil && cache.localDB == localDB && cache.allUpdates == options.AllUpdates {
			files, byId := cache.files, cache.byId
			if cache.stamp != stamp {
				web.netFilesMake(localDB, options)
			}
			cache.mutex.Unlock()
			return files, byId, true
		}
		done := web.netFilesMake(localDB, options)
		cache.mutex.Unlock()
		if wait <= 0 {
			<-done
			continue
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, nil, false
		}
		select {
		case <-done:
			// made: taken on the next turn, unless it was forgotten meanwhile
		case <-time.After(left):
			return nil, nil, false
		}
	}
}

// netFilesKept is netFiles, kept: the same library and options give the same list.
func (web *Web) netFilesKept(options settings.NetInstallOptions) ([]netFile, map[string]netFile) {
	files, byId, _ := web.netFilesReady(options, 0)
	return files, byId
}

// netCoverKnown tells whether the list of files names this cover, without going through the list,
// or the catalog in a language does (netGameInLanguage): the cover of a game of the list in one
// of the languages of the interface. Nothing else. The covers in the languages are made once for
// the list (see netFilesCache.langCovers), not for each cover asked.
func (web *Web) netCoverKnown(options settings.NetInstallOptions, name string) bool {
	web.netFilesKept(options)
	cache := &web.netList
	cache.mutex.Lock()
	known, localDB, games, stamp := cache.covers[name], cache.localDB, cache.games, cache.listStamp
	if known || name == "" || localDB == nil {
		cache.mutex.Unlock()
		return known
	}
	switchDB, _ := web.state.get()
	if switchDB == nil {
		cache.mutex.Unlock()
		return false
	}
	setting := coversInLanguage.Load()
	if cache.langCovers != nil && cache.langCoversSwitchDB == switchDB && cache.langCoversSetting == setting &&
		(cache.langCovers[name] || time.Since(cache.langCoversMade) < netLanguageCoversAge) {
		known = cache.langCovers[name]
		cache.mutex.Unlock()
		return known
	}
	// noted before they are made, so the misses meanwhile do not make them again
	cache.langCoversMade = time.Now()
	cache.mutex.Unlock()
	covers := netLanguageCovers(switchDB, localDB, games)
	cache.mutex.Lock()
	if cache.listStamp == stamp {
		cache.langCovers, cache.langCoversSwitchDB, cache.langCoversSetting = covers, switchDB, setting
	}
	cache.mutex.Unlock()
	return covers[name]
}

// netLanguageCoversAge is how long the covers in the languages are taken as they are for a cover
// they do not have: one downloaded since counts after at most this long.
var netLanguageCoversAge = 10 * time.Second

// netLanguageCovers are the covers of the games of the list in each language of the interface.
func netLanguageCovers(switchDB *db.SwitchTitlesDB, localDB *db.LocalSwitchFilesDB, games []string) map[string]bool {
	covers := map[string]bool{}
	for _, key := range games {
		local := localDB.TitlesMap[key]
		if local == nil {
			continue
		}
		for _, lang := range i18n.SupportedLanguages {
			if cover := gameIconIn(switchDB, key, local, lang); cover != "" {
				covers[cover] = true
			}
		}
	}
	return covers
}

// netGameInLanguage is the name and the cover of the game of file in lang, for the catalog of a
// console that names its language; the ones of the list when the titles database is not loaded.
// The name is the one of the page: the one given by hand, else the one of the titles database in lang
// when it has one. Else it is the one of the list, which gives way to the one the game gives itself, or
// a game known from the Japanese store only would be in Japanese on any console (NXDock #25).
func netGameInLanguage(switchDB *db.SwitchTitlesDB, localDB *db.LocalSwitchFilesDB, lang string, file netFile) (string, string) {
	if switchDB == nil || localDB == nil {
		return file.game, file.cover
	}
	name, cover := file.game, file.cover
	titleId := strings.ToUpper(file.gameKey) + "000"
	if edited, _ := switchDB.EditedTitle(titleId); edited.Name != "" {
		name = edited.Name
	} else if localized, ok := switchDB.Localized[lang][titleId]; ok && usableName(localized.Name) {
		name = localized.Name
	} else {
		name = nameOfTheFiles(lang, titleId, name)
	}
	if local := localDB.TitlesMap[file.gameKey]; local != nil {
		cover = gameIconIn(switchDB, file.gameKey, local, lang)
	}
	return name, cover
}

// netFilesMaking tells how far the list being made is: the files looked at, and of how many.
func (web *Web) netFilesMaking() (int, int) {
	web.netList.mutex.Lock()
	defer web.netList.mutex.Unlock()
	return web.netList.makingDone, web.netList.makingTotal
}

// warmNetFiles makes the list of files after a scan, when installing over the network is on, so
// the first console that asks does not wait for it.
func (web *Web) warmNetFiles() {
	if isDemoMode() {
		return
	}
	options := settings.ReadSettings(web.dataFolder).NetInstall
	if !netInstallEnabled(settings.ReadSettings(web.dataFolder)) {
		return
	}
	_, localDB := web.state.get()
	if localDB == nil {
		return
	}
	web.netList.mutex.Lock()
	done := web.netFilesMake(localDB, options)
	web.netList.mutex.Unlock()
	<-done
}

// netFilesForget drops the kept list, so the next request makes it again.
func (web *Web) netFilesForget() {
	web.netList.mutex.Lock()
	web.netList.files, web.netList.byId, web.netList.covers, web.netList.games = nil, nil, nil, nil
	web.netList.langCovers = nil
	web.netList.listStamp++
	web.netList.generation++
	web.netList.mutex.Unlock()
}

// netFileChanged tells a kept file that is no longer what it was on disk: gone, or written again.
func netFileChanged(file netFile) bool {
	stat, err := os.Stat(file.path)
	if err != nil || !stat.ModTime().Equal(file.modTime) {
		return true
	}
	return file.stream == nil && stat.Size() != file.size
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// netInstallGate answers a request the network install does not take, and tells whether it
// takes it: turned on, with users (never without a password, but for a console on a USB cable), and
// from the local network unless allowed.
func (web *Web) netInstallGate(w http.ResponseWriter, r *http.Request) (settings.NetInstallOptions, bool) {
	appSettings := settings.ReadSettings(web.dataFolder)
	if !netInstallEnabled(appSettings) || isDemoMode() {
		http.NotFound(w, r)
		return appSettings.NetInstall, false
	}
	if !web.auth.Enabled() && !overCable(r) {
		http.Error(w, "installing over the network needs a user with a password", http.StatusForbidden)
		return appSettings.NetInstall, false
	}
	if !appSettings.NetInstall.Remote && !isLocalRequest(r) {
		http.Error(w, "installing over the network answers only on the local network", http.StatusForbidden)
		return appSettings.NetInstall, false
	}
	return appSettings.NetInstall, true
}

// netInstallMessage is the message of the index, on one line and not too long.
func netInstallMessage(message string) string {
	message = strings.Join(strings.Fields(message), " ")
	if runes := []rune(message); len(runes) > maxNetInstallMessage {
		message = string(runes[:maxNetInstallMessage])
	}
	return message
}

// NetInstallSummary is what the console will see, for Settings.
type NetInstallSummary struct {
	Games      int `json:"games"`
	Updates    int `json:"updates"`
	Dlc        int `json:"dlc"`
	Translated int `json:"translated"`
}

// handleNetInstallSummary counts what the console will see, with the settings as they are saved:
// the list the consoles are given, made once for both.
func (web *Web) handleNetInstallSummary(w http.ResponseWriter, r *http.Request) {
	summary := NetInstallSummary{}
	files, _ := web.netFilesKept(settings.ReadSettings(web.dataFolder).NetInstall)
	for _, file := range files {
		switch file.kind {
		case netFolderGames:
			summary.Games++
		case netFolderUpdates:
			summary.Updates++
		case netFolderDlc:
			summary.Dlc++
		}
		if file.stream != nil {
			summary.Translated++
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(summary)
}

// HandleNetInstall answers the installers of the console.
func (web *Web) HandleNetInstall() {
	web.router.HandleFunc(netInstallSummaryPath, web.handleNetInstallSummary).Methods(http.MethodGet)
	web.router.PathPrefix(netInstallDbi).HandlerFunc(web.handleNetDbi).Methods(http.MethodGet, http.MethodHead)
	web.router.HandleFunc(strings.TrimSuffix(netInstallDbi, "/"), func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, netInstallDbi, http.StatusMovedPermanently)
	}).Methods(http.MethodGet, http.MethodHead)
	web.router.HandleFunc(netInstallTinfoil, web.handleNetTinfoil).Methods(http.MethodGet, http.MethodHead)
	web.router.PathPrefix(netInstallFiles).HandlerFunc(web.handleNetFile).Methods(http.MethodGet, http.MethodHead)
	web.router.PathPrefix(netInstallBase).HandlerFunc(web.handleNetBase).Methods(http.MethodGet)
	web.router.HandleFunc(netInstallSpeedTest, web.handleNetSpeedTest).Methods(http.MethodGet, http.MethodHead)
	web.handleNetPairing()
	web.router.HandleFunc(netInstallCatalog, web.handleNetCatalog).Methods(http.MethodGet, http.MethodHead)
	web.router.PathPrefix(netInstallCover).HandlerFunc(web.handleNetCover).Methods(http.MethodGet, http.MethodHead)
	web.handleNetPush()
	web.handleNetSaves()
	web.handleNetDumps()
	web.handleNetCheatsPaths()
	web.handleNetQueuePaths()
	web.handleNetOwnfoilPaths()
	web.handleNetReportsPaths()
	web.handleNetModsPaths()
}

// netDbiFolders are the folders of the DBI listing and their files.
func netDbiFolders(files []netFile) map[string][]netFile {
	folders := map[string][]netFile{netFolderGames: {}, netFolderUpdates: {}, netFolderDlc: {}}
	for _, file := range files {
		folders[file.kind] = append(folders[file.kind], file)
		game := netSafeName(file.game)
		if game == "" {
			game = "Unknown"
		}
		key := netFolderByGame + "/" + game
		folders[key] = append(folders[key], file)
	}
	return folders
}

// netUniqueNames gives each file of a folder a name of its own.
func netUniqueNames(files []netFile) []netFile {
	used := map[string]bool{}
	out := make([]netFile, len(files))
	for i, file := range files {
		name := file.name
		if used[strings.ToLower(name)] {
			extension := filepath.Ext(name)
			name = strings.TrimSuffix(name, extension) + " (" + file.id[:6] + ")" + extension
		}
		used[strings.ToLower(name)] = true
		file.name = name
		out[i] = file
	}
	return out
}

// handleNetDbi lists a folder, or gives a file of it.
func (web *Web) handleNetDbi(w http.ResponseWriter, r *http.Request) {
	options, ok := web.netInstallGate(w, r)
	if !ok {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, netInstallDbi)
	if strings.Contains(rest, "..") || strings.Contains(rest, "\\") {
		http.NotFound(w, r)
		return
	}
	kept, _ := web.netFilesKept(options)
	folders := netDbiFolders(kept)
	isFolder := rest == "" || strings.HasSuffix(rest, "/")
	folder := strings.TrimSuffix(rest, "/")
	if isFolder {
		entries := []netListEntry{}
		switch folder {
		case "":
			for _, name := range []string{netFolderGames, netFolderUpdates, netFolderDlc, netFolderByGame} {
				entries = append(entries, netListEntry{name: name + "/", size: -1})
			}
		case netFolderByGame:
			for key := range folders {
				if game, ok := strings.CutPrefix(key, netFolderByGame+"/"); ok {
					entries = append(entries, netListEntry{name: game + "/", size: -1})
				}
			}
			sort.Slice(entries, func(i, j int) bool { return strings.ToLower(entries[i].name) < strings.ToLower(entries[j].name) })
		default:
			files, ok := folders[folder]
			if !ok {
				http.NotFound(w, r)
				return
			}
			for _, file := range netUniqueNames(files) {
				entries = append(entries, netListEntry{name: file.name, size: file.size, modTime: file.modTime})
			}
		}
		writeNginxListing(w, r, entries)
		return
	}
	parent, name := path.Split(folder)
	find := func(folders map[string][]netFile) (netFile, bool) {
		for _, file := range netUniqueNames(folders[strings.TrimSuffix(parent, "/")]) {
			if file.name == name {
				return file, true
			}
		}
		return netFile{}, false
	}
	file, ok := find(folders)
	if ok && netFileChanged(file) {
		// written again since the list was made: make it again
		web.netFilesForget()
		kept, _ = web.netFilesKept(options)
		file, ok = find(netDbiFolders(kept))
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	web.serveNetFile(w, r, file)
}

// netListEntry is a line of a listing; a folder has size -1 and a name that ends with "/".
type netListEntry struct {
	name    string
	size    int64
	modTime time.Time
}

// writeNginxListing writes a listing as the autoindex of nginx does, which DBI reads.
func writeNginxListing(w http.ResponseWriter, r *http.Request, entries []netListEntry) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	title := html.EscapeString(r.URL.Path)
	var b strings.Builder
	fmt.Fprintf(&b, "<html>\r\n<head><title>Index of %s</title></head>\r\n<body>\r\n<h1>Index of %s</h1><hr><pre><a href=\"../\">../</a>\r\n", title, title)
	for _, entry := range entries {
		href := (&url.URL{Path: entry.name}).EscapedPath()
		// a name with a colon would be read as a scheme
		if strings.Contains(strings.SplitN(href, "/", 2)[0], ":") {
			href = "./" + href
		}
		shown := entry.name
		if len([]rune(shown)) > 50 {
			shown = string([]rune(shown)[:47]) + "..>"
		}
		size, when := "-", "-"
		if entry.size >= 0 {
			size = fmt.Sprintf("%d", entry.size)
		}
		if !entry.modTime.IsZero() {
			when = entry.modTime.UTC().Format("02-Jan-2006 15:04")
		} else {
			when = time.Now().UTC().Format("02-Jan-2006 15:04")
		}
		padding := max(1, 51-len([]rune(shown)))
		fmt.Fprintf(&b, "<a href=\"%s\">%s</a>%s%s %19s\r\n", html.EscapeString(href), html.EscapeString(shown), strings.Repeat(" ", padding), when, size)
	}
	b.WriteString("</pre><hr></body>\r\n</html>\r\n")
	if r.Method == http.MethodHead {
		return
	}
	w.Write([]byte(b.String()))
}

// netTinfoilIndex is the index of the kind of Tinfoil.
type netTinfoilIndex struct {
	Files   []netTinfoilFile `json:"files"`
	Success string           `json:"success,omitempty"`
}

type netTinfoilFile struct {
	Url  string `json:"url"`
	Size int64  `json:"size"`
}

// handleNetTinfoil gives the index of the kind of Tinfoil, with the addresses of the files.
func (web *Web) handleNetTinfoil(w http.ResponseWriter, r *http.Request) {
	options, ok := web.netInstallGate(w, r)
	if !ok {
		return
	}
	scheme := "http"
	if isHttps(r) {
		scheme = "https"
	}
	index := netTinfoilIndex{Files: []netTinfoilFile{}, Success: strings.TrimSpace(options.Message)}
	kept, _ := web.netFilesKept(options)
	for _, file := range kept {
		address := url.URL{Scheme: scheme, Host: r.Host, Path: netInstallFiles + file.id + "/" + file.name, Fragment: file.name}
		index.Files = append(index.Files, netTinfoilFile{Url: address.String(), Size: file.size})
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(index)
}

// handleNetFile gives a file of the index by its id; the name after it is only for the installer.
func (web *Web) handleNetFile(w http.ResponseWriter, r *http.Request) {
	options, ok := web.netInstallGate(w, r)
	if !ok {
		return
	}
	id, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, netInstallFiles), "/")
	_, byId := web.netFilesKept(options)
	file, ok := byId[id]
	if ok && netFileChanged(file) {
		// written again since the list was made: make it again
		web.netFilesForget()
		_, byId = web.netFilesKept(options)
		file, ok = byId[id]
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	web.serveNetFile(w, r, file)
}

// netInstallNoteEvery is how often the same file sent to the same console is noted: an installer
// that tries again asks for its start once more.
const netInstallNoteEvery = 10 * time.Minute

// netInstallNotes are the files noted last, by console and file, so a retry is not noted again.
type netInstallNotes struct {
	mutex sync.Mutex
	last  map[string]time.Time
}

// noteNetInstall notes in the activity that a file starts going to a console: the user, the name
// of the key of the console and the file.
func (web *Web) noteNetInstall(r *http.Request, file netFile) {
	principal := principalFrom(r)
	web.sugarLogger.Infof("Network install: %s sent to a console of %s", file.name, principal.Name)
	if isDemoMode() {
		return
	}
	now := time.Now()
	key := principal.Name + "|" + principal.KeyName + "|" + file.id
	web.netNotes.mutex.Lock()
	if web.netNotes.last == nil || len(web.netNotes.last) > 1000 {
		web.netNotes.last = map[string]time.Time{}
	}
	if last, ok := web.netNotes.last[key]; ok && now.Sub(last) < netInstallNoteEvery {
		web.netNotes.mutex.Unlock()
		return
	}
	web.netNotes.last[key] = now
	web.netNotes.mutex.Unlock()
	detail := file.name
	if principal.KeyName != "" {
		detail = quotedKeyName(principal.KeyName) + ": " + file.name
	}
	web.activities().Add(activity.Entry{Time: now, User: principal.Name, Action: activity.ACTION_NET_INSTALL, Detail: detail, IP: clientIp(r)})
}

// serveNetFile gives a file with range requests: as it is, or the package made for the
// installer when it holds an experimental NCZ.
func (web *Web) serveNetFile(w http.ResponseWriter, r *http.Request, file netFile) {
	// a download over the Wi-Fi of the console takes long
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Accept-Ranges", "bytes")
	if r.Method == http.MethodGet && (r.Header.Get("Range") == "" || strings.HasPrefix(r.Header.Get("Range"), "bytes=0-")) {
		web.noteNetInstall(r, file)
	}
	raw := r.URL.Query().Get("raw") == "1"
	// what is sent is counted, for the Tasks page: a file given as it is, by its size on disk
	counted := file
	if file.stream != nil && raw {
		if stat, err := os.Stat(file.path); err == nil {
			counted.size = stat.Size()
		}
	}
	w = web.netSendCounted(w, r, counted)
	if file.stream != nil && !raw {
		reader := file.stream.Reader()
		defer reader.Close()
		http.ServeContent(w, r, "", file.modTime, reader)
		return
	}
	source, err := os.Open(file.path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer source.Close()
	// a game with recovery data is checked as it is sent, and rebuilt first when damaged
	if stat, err := source.Stat(); err == nil {
		repair := func() error { return repairNetFile(r.Context(), file.path) }
		if checked := newCheckedReader(source, file.path, stat.Size(), repair, func(text string) { web.sugarLogger.Info(text) }); checked != nil {
			http.ServeContent(w, r, "", file.modTime, checked)
			return
		}
	}
	http.ServeContent(w, r, "", file.modTime, source)
}
