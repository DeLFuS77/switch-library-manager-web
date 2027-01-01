package web

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/diskfree"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The inbox (#266): a folder new games are left in. It is scanned as the folders of the library,
// so its games are known, checked and told what they miss, but Organize, the automations and the
// cleanup of empty folders leave its files where they are: they go to the library, renamed, only
// when an administrator chooses them in the tab Inbox of Organize. A file a check found damaged, or
// one the library has already, is not moved: it can be deleted from there (see inboxdelete.go).

// how the check of a file of the inbox stands
const (
	INBOX_CHECKED   = "checked"
	INBOX_UNCHECKED = "unchecked"
	INBOX_DAMAGED   = "damaged"
	INBOX_MODIFIED  = "modified"
)

// InboxNote is something to know of a file before it is moved, translated.
type InboxNote struct {
	Text string
	// the rest of it, shown on the ⓘ of the text
	Help string
}

// InboxFile is a file waiting in the inbox.
type InboxFile struct {
	Path string
	// its name and the folder below the inbox it came in, "" for the inbox itself
	Name   string
	Folder string
	Size   int64
	// the game it is of, "" when it holds several or none is known
	GameId string
	Game   string
	Cover  string
	// what it holds, translated: "Game", "Update", "DLC"
	Kinds []string
	// "ZIP", "RAR" or "7z" for an archive, whose games are not seen until it is extracted
	Archive string
	Check   string
	Notes   []InboxNote
	// where it goes, below the library folder when it is there; "" for a file that cannot move
	NewName   string
	NewFolder string
	Ready     bool
	// the modified files of the library whose place it takes: it is not chosen with the others
	Replaces []string
	// the modified file of the library it replaces, as it has its name (#274): once told, it goes to
	// the quarantine, or is deleted when that is off. "" when there is none
	Evicts string
	// why it can be deleted, translated, "" when it cannot; and what to know before it is
	Delete  string
	Caution string
}

// InboxPage is what the tab Inbox shows.
type InboxPage struct {
	Folder string
	// the folder of the library its games go to, when it is not the library folder
	Target string
	// the end of the paths of the inbox and of where its games go, as long ones do not fit
	Short, ShortLibrary string
	// the folder is not there now: its disk is unplugged, or it was deleted
	Missing bool
	// only the files right in it count, and the folders of the library, which make it so when one is
	// inside it
	Flat    bool
	Library []string
	// the games are renamed as they go to the library, and each gets a folder of its own
	Rename, GameFolders bool
	Files               []InboxFile
	// the files that can be moved, and the ones not checked yet
	Ready     int
	Unchecked int
	// copies of a same game not checked yet, of the library and of the inbox: to know before any is
	// moved or deleted
	UncheckedCopies bool
	// the files that can be deleted, and whether they can be put back then
	Deletable  int
	Quarantine bool
	// why the files cannot be planned, translated
	Problem string
}

// shortPath is a path as it fits in a line: the last two folders of a long one.
func shortPath(path string) string {
	if len([]rune(path)) <= 36 {
		return path
	}
	parent := filepath.Dir(path)
	return "\u2026" + string(filepath.Separator) + filepath.Join(filepath.Base(parent), filepath.Base(path))
}

// inboxFolder is the inbox when it can be read; "" with none, or while its disk is away: the
// scan then goes on without it, instead of failing as it does without a folder of the library.
func inboxFolder(s *settings.AppSettings) string {
	if s.InboxFolder == "" {
		return ""
	}
	if info, err := os.Stat(s.InboxFolder); err != nil || !info.IsDir() {
		return ""
	}
	return filepath.Clean(s.InboxFolder)
}

// inboxOf is the inbox as it counts now, without a folder when it cannot be read (see inboxFolder).
func inboxOf(s *settings.AppSettings) process.Inbox {
	folder := inboxFolder(s)
	if folder == "" {
		return process.Inbox{}
	}
	return process.Inbox{Folder: folder, Flat: flatInboxes.flat(folder, configuredFolders(s), s.InboxFlat)}
}

// namedInbox is inboxOf by the settings alone, without looking at the disk.
func namedInbox(s *settings.AppSettings) process.Inbox {
	if s.InboxFolder == "" {
		return process.Inbox{}
	}
	folder := filepath.Clean(s.InboxFolder)
	return process.Inbox{Folder: folder, Flat: inboxIsFlat(folder, configuredFolders(s), s.InboxFlat, db.FolderInsideName)}
}

// inboxIsFlat tells whether only the files right in the inbox are its own: when it was chosen so,
// and always with a folder of the library inside it, as the top of the drive the library is on. All
// that is in a folder of the library is the library's, so an inbox inside one is never flat.
func inboxIsFlat(inbox string, folders []string, chosen bool, inside func(inner, outer string) bool) bool {
	around := false
	for _, folder := range folders {
		if inside(inbox, folder) {
			return false
		}
		around = around || inside(folder, inbox)
	}
	return chosen || around
}

// flatInboxes remembers inboxIsFlat for a while: it is asked for each file of a list, and looks at
// each folder above the ones of the library.
var flatInboxes flatInboxCache

type flatInboxCache struct {
	mutex sync.Mutex
	key   string
	known bool
	at    time.Time
}

func (c *flatInboxCache) flat(inbox string, folders []string, chosen bool) bool {
	key := strings.Join(append([]string{inbox, strconv.FormatBool(chosen)}, folders...), "\x00")
	c.mutex.Lock()
	defer c.mutex.Unlock()
	if c.key != key || time.Since(c.at) > time.Minute {
		c.key, c.known, c.at = key, inboxIsFlat(inbox, folders, chosen, db.FolderInside), time.Now()
	}
	return c.known
}

// inboxTarget is the folder of the library the games of the inbox go to, "" for the library folder
// itself. One that is no longer in a folder of the library (the library was moved) counts for
// nothing.
func inboxTarget(s *settings.AppSettings) string {
	if s.InboxTarget == "" {
		return ""
	}
	target := filepath.Clean(s.InboxTarget)
	if inboxTargetError(target, inboxOf(s), s, "") != "" || db.SameFolder(target, s.Folder) {
		return ""
	}
	return target
}

// inboxTargetError tells why the games of the inbox cannot go to a folder, translated; "" when
// they can. It need not be there yet: it is made for the first game.
func inboxTargetError(target string, inbox process.Inbox, s *settings.AppSettings, lang string) string {
	inside := false
	for _, folder := range configuredFolders(s) {
		inside = inside || process.InsideFolder(target, folder)
	}
	// the quarantine is in a folder of the library, and never part of it
	for folder := target; inside && filepath.Dir(folder) != folder; folder = filepath.Dir(folder) {
		inside = !strings.EqualFold(filepath.Base(folder), QUARANTINE_FOLDER)
	}
	if !inside {
		return i18n.Translatef(lang, "%v is not in the library: choose a folder inside it.", target)
	}
	if inbox.HasFolder(target) {
		return i18n.Translatef(lang, "%v is in the inbox: choose another folder of the library.", target)
	}
	return ""
}

// inboxError tells why a folder cannot be the inbox of the library folders, translated; "" when
// it can. It may be inside one of them, or around one, and only its loose files count then (see
// inboxIsFlat); never one of them.
func inboxError(inbox string, folders []string, lang string) string {
	if !filepath.IsAbs(inbox) {
		return i18n.Translate(lang, "Write the whole path of the folder.")
	}
	if info, err := os.Stat(inbox); err != nil || !info.IsDir() {
		return i18n.Translatef(lang, "Folder not found: %v", inbox)
	}
	for _, folder := range folders {
		if folder == "" {
			continue
		}
		if db.SameFolder(inbox, folder) {
			return i18n.Translatef(lang, "%v is a folder of the library: the inbox has to be another one.", inbox)
		}
	}
	return ""
}

// inboxPlan is what Organize would do with files of the inbox, by the clean path of each.
type inboxPlan struct {
	// where it goes, or why it stays
	targets, stays map[string]string
	// the modified file of the library that goes for it, as it has its name (see inboxReplacements)
	evicts map[string]string
}

func (web *Web) planInbox(paths []string) (inboxPlan, error) {
	plan := inboxPlan{map[string]string{}, map[string]string{}, map[string]string{}}
	_, localDB := web.state.get()
	inbox := inboxOf(settings.ReadSettings(web.dataFolder))
	localDB, _ = web.inboxLibrary(localDB, inbox)
	operations, err := web.organizeInbox(paths, web.inboxReplacements(localDB, inbox), true)
	if err != nil {
		return plan, err
	}
	for _, op := range operations {
		from := filepath.Clean(op.From)
		switch {
		case op.Error != "":
			plan.stays[from] = op.Error
		case op.Kind == process.OP_SKIP:
			plan.stays[from] = op.Reason
		case op.Kind == process.OP_MOVE:
			plan.targets[from] = op.To
		case op.Kind == process.OP_DELETE:
			if file := keptBy(op.Reason); file != "" {
				plan.evicts[filepath.Clean(file)] = op.From
			}
		}
	}
	return plan, nil
}

// inboxGames are the keys of the games each file of the inbox holds something of, and what it
// holds, by clean path.
func inboxGames(localDB *db.LocalSwitchFilesDB, inbox process.Inbox) (map[string][]string, map[string]map[string]bool) {
	games, kinds := map[string][]string{}, map[string]map[string]bool{}
	for key, local := range localDB.TitlesMap {
		add := func(file db.SwitchFileInfo, kind string) {
			path := checkPath(file.ExtendedInfo)
			if !inbox.HasFile(path) {
				return
			}
			if kinds[path] == nil {
				kinds[path] = map[string]bool{}
			}
			kinds[path][kind] = true
			if known := games[path]; len(known) == 0 || known[len(known)-1] != key {
				games[path] = append(known, key)
			}
		}
		if local.BaseExist {
			add(local.File, "Game")
		}
		for _, update := range local.Updates {
			add(update, "Update")
		}
		for _, dlc := range local.Dlc {
			add(dlc, "DLC")
		}
	}
	return games, kinds
}

// inboxCheck is how the check of a file stands now: the files of an inbox are few, so each is
// looked at on the disk, and a result of before it changed does not count.
func inboxCheck(path string, store *verifyStore) string {
	path = filepath.Clean(path)
	if _, damaged, unsigned := store.flaggedNow(path); damaged {
		return INBOX_DAMAGED
	} else if len(unsigned) > 0 {
		return INBOX_MODIFIED
	}
	if info, err := os.Stat(path); err == nil {
		if _, ok := store.current(path, info); ok {
			return INBOX_CHECKED
		}
	}
	return INBOX_UNCHECKED
}

// inboxPage lists the files of the inbox, with where each would go and what to know of it.
func (web *Web) inboxPage(lang string) InboxPage {
	appSettings := settings.ReadSettings(web.dataFolder)
	page := InboxPage{Folder: appSettings.InboxFolder, Short: shortPath(appSettings.InboxFolder), ShortLibrary: shortPath(appSettings.Folder)}
	if target := inboxTarget(appSettings); target != "" {
		page.Target, page.ShortLibrary = target, shortPath(target)
	}
	inbox := inboxOf(appSettings)
	page.Flat = inbox.Flat
	page.Library = configuredFolders(appSettings)
	page.Rename, page.GameFolders = appSettings.InboxOptions()
	page.Quarantine = quarantineOn(appSettings.Quarantine)
	if inbox.Folder == "" {
		page.Missing, page.Flat = page.Folder != "", appSettings.InboxFlat
		return page
	}
	_, localDB := web.state.get()
	if localDB == nil {
		return page
	}
	localDB, _ = web.inboxLibrary(localDB, inbox)
	store := web.verifications()
	looks := web.netGameLooks(lang)
	plan := inboxPlan{}
	if paths := inbox.Files(localDB); len(paths) > 0 {
		var err error
		if plan, err = web.planInbox(paths); err != nil {
			page.Problem = i18n.Translate(lang, err.Error())
		}
	}
	row := func(path string, size int64) InboxFile {
		file := InboxFile{Path: path, Name: filepath.Base(path), Size: size, Check: inboxCheck(path, store)}
		if folder := displayPath(inbox.Folder, filepath.Dir(path)); folder != "." {
			file.Folder = folder
		}
		return file
	}
	look := func(file *InboxFile, key string) TitleItem {
		item := looks[key]
		file.GameId, file.Game = strings.ToUpper(key)+"000", item.Name
		if item.ImageUrl != "" {
			file.Cover = thumbUrl(item.ImageUrl)
		}
		return item
	}
	games, kinds := inboxGames(localDB, inbox)
	names := web.gamesInFiles()
	leftovers, rivals := web.inboxLeftovers(localDB, inbox, plan.stays, lang), inboxRivals(localDB, inbox)
	own, copies := web.inboxChecks(localDB, inbox)
	for _, path := range own {
		if games[path] == nil {
			copies = append(copies, path)
		}
	}
	if len(copies) > 0 {
		page.UncheckedCopies = !web.nothingToVerify(copies, tasklog.VERIFY_LEVEL_BOTH)
	}
	// what is told of a file that is broken or there already
	leftover := func(file *InboxFile, found inboxLeftover) {
		if found.note.Text != "" {
			file.Notes = append(file.Notes, found.note)
		}
		if found.stays {
			file.Ready, file.NewName, file.NewFolder = false, "", ""
			file.Delete, file.Caution = found.why, found.caution
		}
	}
	for path, keys := range games {
		sort.Strings(keys)
		size := int64(0)
		if info, err := os.Stat(path); err == nil {
			size = info.Size()
		}
		file := row(path, size)
		for _, kind := range []string{"Game", "Update", "DLC"} {
			if kinds[path][kind] {
				file.Kinds = append(file.Kinds, i18n.Translate(lang, kind))
			}
		}
		found, known := leftovers[path]
		if len(keys) == 1 {
			item := look(&file, keys[0])
			local := localDB.TitlesMap[keys[0]]
			// not when the reason it stays says so already
			if _, moves := plan.targets[path]; !local.BaseExist && (moves || plan.stays[path] == "") {
				file.Notes = append(file.Notes, InboxNote{Text: i18n.Translate(lang, "The base game is not in the library")})
			}
			if kinds[path]["Game"] {
				if item.UpdateAvailable {
					file.Notes = append(file.Notes, InboxNote{Text: i18n.Translate(lang, "A newer update is missing")})
				}
				if item.MissingDlcCount > 0 {
					file.Notes = append(file.Notes, InboxNote{Text: i18n.Translatef(lang, "%v DLC missing", item.MissingDlcCount)})
				}
			}
		} else {
			file.Game = strings.Join(names[path], ", ")
		}
		to, moves := plan.targets[path]
		if reason := plan.stays[path]; reason != "" {
			note := InboxNote{Text: i18n.Translate(lang, reason)}
			if len(keys) == 1 && !localDB.TitlesMap[keys[0]].BaseExist {
				note = InboxNote{Text: i18n.Translate(lang, "The base game is not in the library"), Help: note.Text}
			}
			if reason == process.REASON_DUPLICATE_AT_DESTINATION || reason == process.REASON_NAME_TAKEN_AT_DESTINATION {
				note = InboxNote{Text: i18n.Translate(lang, "Its name is taken in the library"), Help: note.Text}
			}
			file.Notes = append(file.Notes, note)
		}
		if moves {
			file.NewName, file.NewFolder = filepath.Base(to), displayPath(appSettings.Folder, filepath.Dir(to))
			if file.NewFolder == "." {
				file.NewFolder = appSettings.Folder
			}
		}
		file.Ready = moves && file.Check != INBOX_DAMAGED
		if known {
			if found.stays && file.Check != INBOX_DAMAGED {
				// what it lacks says nothing of a file that does not go to the library
				file.Notes = nil
			}
			leftover(&file, found)
		}
		if file.Ready {
			told := []string{}
			if evicted := plan.evicts[path]; evicted != "" {
				file.Evicts = displayPath(appSettings.Folder, evicted)
				told = append(told, file.Evicts)
			}
			for _, modified := range web.modifiedOnes(rivals[path]) {
				if modified != plan.evicts[path] {
					file.Replaces = append(file.Replaces, displayPath(appSettings.Folder, modified))
				}
			}
			if told = append(told, file.Replaces...); len(told) > 0 {
				file.Notes = append([]InboxNote{{Text: i18n.Translate(lang, "Takes the place of a modified file"), Help: strings.Join(told, " · ")}}, file.Notes...)
			}
		}
		page.Files = append(page.Files, file)
	}
	// what the scan left out: a copy of a game the library has, an old update, a file it cannot read
	prefixes := web.issueGamePrefixes()
	for skipped, why := range localDB.Skipped {
		path := checkPath(skipped)
		if !inbox.HasFile(path) || games[path] != nil || why.ReasonCode == db.REASON_UNSUPPORTED_TYPE {
			continue
		}
		file := row(path, skipped.Size)
		if prefix := issueGamePrefix(prefixes, path); prefix != "" {
			look(&file, prefix)
		}
		leftover(&file, leftovers[path])
		page.Files = append(page.Files, file)
	}
	for _, archive := range inboxArchives(localDB, inbox) {
		file := row(archive.Path, archive.Size)
		file.Archive, file.Game = archive.Kind, archive.Name
		file.Notes = []InboxNote{{Text: i18n.Translate(lang, "Extract it here first"), Help: i18n.Translate(lang, "The games inside a ZIP, RAR or 7z are not seen. Once extracted, look for new files.")}}
		page.Files = append(page.Files, file)
	}
	for i := range page.Files {
		if page.Files[i].Game == "" {
			page.Files[i].Game = strings.TrimSuffix(page.Files[i].Name, filepath.Ext(page.Files[i].Name))
		}
		if page.Files[i].Ready {
			page.Ready++
		}
		if page.Files[i].Delete != "" {
			page.Deletable++
		}
		if page.Files[i].Check == INBOX_UNCHECKED && len(page.Files[i].Kinds) > 0 {
			page.Unchecked++
		}
	}
	// the ones that can be moved first, by game
	sort.Slice(page.Files, func(i, j int) bool {
		a, b := page.Files[i], page.Files[j]
		if a.Ready != b.Ready {
			return a.Ready
		}
		if x, y := strings.ToLower(a.Game), strings.ToLower(b.Game); x != y {
			return x < y
		}
		return a.Path < b.Path
	})
	return page
}

// chosenInboxFiles are the files of paths that wait in the inbox and can leave it: never a path of
// the request that is not one of them, nor a damaged file or one the library has already.
func (web *Web) chosenInboxFiles(paths []string) []string {
	_, localDB := web.state.get()
	inbox := inboxOf(settings.ReadSettings(web.dataFolder))
	if localDB == nil || inbox.Folder == "" {
		return nil
	}
	localDB, _ = web.inboxLibrary(localDB, inbox)
	wanted := pathKeys(paths)
	store := web.verifications()
	leftovers := web.inboxLeftovers(localDB, inbox, nil, "")
	chosen := []string{}
	for _, path := range inbox.Files(localDB) {
		if wanted[process.PathKey(path)] && inboxCheck(path, store) != INBOX_DAMAGED && !leftovers[path].stays {
			chosen = append(chosen, path)
		}
	}
	return chosen
}

// existingAbove is a folder, or the closest one above it that is there.
func existingAbove(folder string) string {
	for {
		if _, err := os.Stat(folder); err == nil || filepath.Dir(folder) == folder {
			return folder
		}
		folder = filepath.Dir(folder)
	}
}

// inboxHasRoom tells whether the disks the files go to have room for them: only the ones that
// change of disk take any.
func inboxHasRoom(targets map[string]string) bool {
	needed, folders := map[string]uint64{}, map[string]string{}
	for from, to := range targets {
		folder := existingAbove(filepath.Dir(to))
		volume := diskfree.Volume(folder)
		info, err := os.Stat(from)
		if err != nil || volume == diskfree.Volume(filepath.Dir(from)) {
			continue
		}
		needed[volume] += uint64(info.Size())
		folders[volume] = folder
	}
	for volume, size := range needed {
		// a disk that does not tell its room is tried
		if free, err := diskfree.Free(folders[volume]); err == nil && free < size {
			return false
		}
	}
	return true
}

func (web *Web) handleInbox() {
	// the folder of the inbox: empty turns it off, and its files stay where they are
	web.router.HandleFunc("/organize/inbox/folder", func(w http.ResponseWriter, r *http.Request) {
		lang := web.requestLanguage(r)
		folder := strings.TrimSpace(r.PostFormValue("folder"))
		current := settings.ReadSettings(web.dataFolder)
		target := strings.TrimSpace(r.PostFormValue("target"))
		flat := r.PostFormValue("flat") == "true"
		inbox := process.Inbox{}
		if folder != "" {
			folder = filepath.Clean(folder)
			library := configuredFolders(current)
			if message := inboxError(folder, library, lang); message != "" {
				writeGlobalError(w, http.StatusBadRequest, lang, message)
				return
			}
			inbox = process.Inbox{Folder: folder, Flat: inboxIsFlat(folder, library, flat, db.FolderInside)}
			if flat && !inbox.Flat {
				writeGlobalError(w, http.StatusBadRequest, lang, "The inbox is inside the library, where its folders count too: untick the box, or choose a folder outside it.")
				return
			}
		}
		if target != "" {
			if !filepath.IsAbs(target) {
				target = filepath.Join(current.Folder, target)
			}
			target = filepath.Clean(target)
			if message := inboxTargetError(target, inbox, current, lang); message != "" {
				writeGlobalError(w, http.StatusBadRequest, lang, message)
				return
			}
			// by their names alone: inboxTarget looks at the disk each time it is used
			if db.SameFolderName(target, current.Folder) {
				target = ""
			}
		}
		// one that was not changed goes on as it was: as Organize does, when it was never chosen
		chosen := func(field string, now bool, saved **bool) {
			if value := r.PostFormValue(field); value != "" && (value == "true") != now {
				now = !now
				*saved = &now
			}
		}
		if _, err := settings.TryUpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
			rename, gameFolders := s.InboxOptions()
			chosen("rename", rename, &s.InboxRename)
			chosen("game_folders", gameFolders, &s.InboxGameFolders)
			// as it counts now, and not only as asked: the top of a drive stays with its loose files
			// alone once the library in it is moved elsewhere
			s.InboxFolder, s.InboxTarget, s.InboxFlat = folder, target, inbox.Flat
		}); err != nil {
			writeGlobalError(w, http.StatusInternalServerError, lang, i18n.Translatef(lang, "The settings could not be saved: %v", err))
			return
		}
		web.invalidateDerived()
		web.watchFoldersAgain()
		web.Rescan(tasklog.TRIGGER_SETTINGS)
		writeJSON(w, http.StatusOK, map[string]any{"folder": folder, "target": target})
	}).Methods("POST")

	// looks for new files, without downloading the titles database
	web.router.HandleFunc("/organize/inbox/scan", func(w http.ResponseWriter, r *http.Request) {
		web.Rescan(tasklog.TRIGGER_MANUAL)
		writeJSON(w, http.StatusAccepted, map[string]any{"started": true})
	}).Methods("POST")

	// moves the files chosen to the library, renamed as Organize does
	web.router.HandleFunc("/organize/inbox/move", func(w http.ResponseWriter, r *http.Request) {
		lang := web.requestLanguage(r)
		_ = r.ParseForm()
		if !web.holdScan() {
			writeGlobalError(w, http.StatusConflict, lang, "A synchronization is running, try again when it has finished.")
			return
		}
		paths := web.chosenInboxFiles(r.PostForm["path"])
		if len(paths) == 0 {
			web.releaseScan("")
			writeGlobalError(w, http.StatusBadRequest, lang, "None of these files can be moved now: open the page again.")
			return
		}
		plan, err := web.planInbox(paths)
		if err == nil && !inboxHasRoom(plan.targets) {
			err = errInboxNoRoom
		}
		if err == nil && web.inboxTakesPlaces(paths, plan, r.PostForm["warned"], r.PostForm["replace"]) {
			// found modified since the page was drawn: told before it is moved
			err = errInboxModified
		}
		if err == nil && len(plan.evicts) > 0 && !quarantineOn(settings.ReadSettings(web.dataFolder).Quarantine) && r.PostFormValue("forever") != "true" {
			err = errRemoveForGood
		}
		if err != nil {
			web.releaseScan("")
			status := http.StatusConflict
			if err == errRemoveForGood {
				status = http.StatusBadRequest
			}
			writeGlobalError(w, status, lang, err.Error())
			return
		}
		// only what the user was told of
		replaces := map[string][]string{}
		for path, evicted := range plan.evicts {
			replaces[path] = []string{evicted}
		}
		operations, err := web.runOrganizing(ORGANIZE_ACTION_INBOX, tasklog.TRIGGER_MANUAL, func() ([]process.Operation, error) { return web.organizeInbox(paths, replaces, false) })
		if err != nil {
			web.releaseScan("")
			writeGlobalError(w, http.StatusBadRequest, lang, err.Error())
			return
		}
		web.releaseScan(tasklog.TRIGGER_ORGANIZE)
		moved, failed := inboxResult(operations, paths, lang)
		writeJSON(w, http.StatusOK, map[string]any{"moved": moved, "failed": failed})
	}).Methods("POST")
	web.handleInboxDelete()
}

// inboxTakesPlaces tells whether a file of paths takes the place of a modified one of the library
// and the user was not told so: warned are the ones they were told of when the modified one stays on
// the disk, and replace when it goes, as it has the name.
func (web *Web) inboxTakesPlaces(paths []string, plan inboxPlan, warned []string, replace []string) bool {
	_, localDB := web.state.get()
	inbox := inboxOf(settings.ReadSettings(web.dataFolder))
	localDB, _ = web.inboxLibrary(localDB, inbox)
	rivals := inboxRivals(localDB, inbox)
	told, replaced := pathKeys(warned), pathKeys(replace)
	for _, path := range paths {
		key, path := process.PathKey(path), filepath.Clean(path)
		if plan.evicts[path] != "" && !replaced[key] {
			return true
		}
		for _, modified := range web.modifiedOnes(rivals[path]) {
			if modified != plan.evicts[path] && !told[key] {
				return true
			}
		}
	}
	return false
}

// pathKeys are the keys of some paths of a request, to look them up.
func pathKeys(paths []string) map[string]bool {
	keys := map[string]bool{}
	for _, path := range paths {
		keys[process.PathKey(path)] = true
	}
	return keys
}

// errInboxNoRoom is returned before a move that would fill the disk of the library.
var errInboxNoRoom = errorString("There is not enough room on the disk of the library for these files.")

// inboxResult counts the files moved and tells the ones that were not, with why.
func inboxResult(operations []process.Operation, paths []string, lang string) (int, []string) {
	chosen := map[string]bool{}
	for _, path := range paths {
		chosen[process.PathKey(path)] = true
	}
	moved, failed := 0, []string{}
	for _, op := range operations {
		if !chosen[process.PathKey(op.From)] {
			// a note or an image that goes with its game, or a folder
			continue
		}
		name := filepath.Base(op.From)
		switch {
		case op.Error != "":
			failed = append(failed, name+": "+i18n.Translate(lang, op.Error))
		case op.Kind == process.OP_SKIP:
			failed = append(failed, name+": "+i18n.Translate(lang, op.Reason))
		case op.Kind == process.OP_MOVE:
			moved++
		}
	}
	return moved, failed
}
