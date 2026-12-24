package web

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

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
// when an administrator chooses them in the tab Inbox of Organize. Nothing in it is ever deleted
// from there, and a file a check found damaged is not moved.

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
	Check string
	Notes []InboxNote
	// where it goes, below the library folder when it is there; "" for a file that cannot move
	NewName   string
	NewFolder string
	Ready     bool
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
	Files   []InboxFile
	// the files that can be moved, and the ones not checked yet
	Ready     int
	Unchecked int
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

// inboxTarget is the folder of the library the games of the inbox go to, "" for the library folder
// itself. One that is no longer in a folder of the library (the library was moved) counts for
// nothing.
func inboxTarget(s *settings.AppSettings) string {
	if s.InboxTarget == "" {
		return ""
	}
	target := filepath.Clean(s.InboxTarget)
	if inboxTargetError(target, s.InboxFolder, s, "") != "" || db.SameFolder(target, s.Folder) {
		return ""
	}
	return target
}

// inboxTargetError tells why the games of the inbox cannot go to a folder, translated; "" when
// they can. It need not be there yet: it is made for the first game.
func inboxTargetError(target string, inbox string, s *settings.AppSettings, lang string) string {
	inside := false
	for _, folder := range append([]string{s.Folder}, s.ScanFolders...) {
		inside = inside || (folder != "" && process.InsideFolder(target, folder))
	}
	if !inside {
		return i18n.Translatef(lang, "%v is not in the library: choose a folder inside it.", target)
	}
	if inbox != "" && process.InsideFolder(target, filepath.Clean(inbox)) {
		return i18n.Translatef(lang, "%v is in the inbox: choose another folder of the library.", target)
	}
	return ""
}

// inboxError tells why a folder cannot be the inbox of the library folders, translated; "" when
// it can. It may be inside one of them, never one of them nor around one.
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
		if db.FolderInside(folder, inbox) {
			return i18n.Translatef(lang, "%v is inside the inbox: choose a folder with only the new games.", folder)
		}
	}
	return ""
}

// inboxPlan gives where each file goes by what Organize would do with it, and why it stays for
// the ones that do not move.
func (web *Web) inboxPlan(paths []string) (map[string]string, map[string]string, error) {
	operations, err := web.organizeFiles(ORGANIZE_ACTION_INBOX, paths, true)
	if err != nil {
		return nil, nil, err
	}
	targets, stays := map[string]string{}, map[string]string{}
	for _, op := range operations {
		from := filepath.Clean(op.From)
		switch {
		case op.Error != "":
			stays[from] = op.Error
		case op.Kind == process.OP_SKIP:
			stays[from] = op.Reason
		case op.Kind == process.OP_MOVE:
			targets[from] = op.To
		}
	}
	return targets, stays, nil
}

// inboxGames are the keys of the games each file of the inbox holds something of, and what it
// holds, by clean path.
func inboxGames(localDB *db.LocalSwitchFilesDB, inbox string) (map[string][]string, map[string]map[string]bool) {
	games, kinds := map[string][]string{}, map[string]map[string]bool{}
	for key, local := range localDB.TitlesMap {
		add := func(file db.SwitchFileInfo, kind string) {
			path := checkPath(file.ExtendedInfo)
			if !process.InsideFolder(path, inbox) {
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
	inbox := inboxFolder(appSettings)
	if inbox == "" {
		page.Missing = page.Folder != ""
		return page
	}
	_, localDB := web.state.get()
	if localDB == nil {
		return page
	}
	store := web.verifications()
	looks := web.netGameLooks(lang)
	targets, stays := map[string]string{}, map[string]string{}
	if paths := process.InboxFiles(localDB, inbox); len(paths) > 0 {
		var err error
		if targets, stays, err = web.inboxPlan(paths); err != nil {
			page.Problem = i18n.Translate(lang, err.Error())
		}
	}
	row := func(path string, size int64) InboxFile {
		file := InboxFile{Path: path, Name: filepath.Base(path), Size: size, Check: inboxCheck(path, store)}
		if folder := displayPath(inbox, filepath.Dir(path)); folder != "." {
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
		if len(keys) == 1 {
			item := look(&file, keys[0])
			local := localDB.TitlesMap[keys[0]]
			// not when the reason it stays says so already
			if _, moves := targets[path]; !local.BaseExist && (moves || stays[path] == "") {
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
		to, moves := targets[path]
		if reason := stays[path]; reason != "" {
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
		page.Files = append(page.Files, file)
	}
	// what the scan left out: a copy of a game the library has, an old update, a file it cannot read
	prefixes := web.issueGamePrefixes()
	for skipped, why := range localDB.Skipped {
		path := checkPath(skipped)
		if !process.InsideFolder(path, inbox) || games[path] != nil || why.ReasonCode == db.REASON_UNSUPPORTED_TYPE {
			continue
		}
		file := row(path, skipped.Size)
		if prefix := issueGamePrefix(prefixes, path); prefix != "" {
			look(&file, prefix)
		}
		note := InboxNote{Text: i18n.Translate(lang, "It cannot be read"), Help: i18n.TranslateIssue(lang, why.ReasonText)}
		switch why.ReasonCode {
		case db.REASON_DUPLICATE, db.REASON_OTHER_FORMAT:
			note = InboxNote{Text: i18n.Translate(lang, "The library has it already")}
			if kept := keptBy(why.ReasonText); kept != "" {
				note.Help = displayPath(appSettings.Folder, kept)
			}
		case db.REASON_OLD_UPDATE:
			note = InboxNote{Text: i18n.Translate(lang, "The library has a newer one")}
		}
		file.Notes = append(file.Notes, note)
		page.Files = append(page.Files, file)
	}
	for i := range page.Files {
		if page.Files[i].Game == "" {
			page.Files[i].Game = strings.TrimSuffix(page.Files[i].Name, filepath.Ext(page.Files[i].Name))
		}
		if page.Files[i].Ready {
			page.Ready++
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
// the request that is not one of them, nor a damaged file.
func (web *Web) chosenInboxFiles(paths []string) []string {
	_, localDB := web.state.get()
	inbox := inboxFolder(settings.ReadSettings(web.dataFolder))
	if localDB == nil || inbox == "" {
		return nil
	}
	wanted := map[string]bool{}
	for _, path := range paths {
		wanted[process.PathKey(path)] = true
	}
	store := web.verifications()
	chosen := []string{}
	for _, path := range process.InboxFiles(localDB, inbox) {
		if wanted[process.PathKey(path)] && inboxCheck(path, store) != INBOX_DAMAGED {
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
		if folder != "" {
			folder = filepath.Clean(folder)
			if message := inboxError(folder, append([]string{current.Folder}, current.ScanFolders...), lang); message != "" {
				writeGlobalError(w, http.StatusBadRequest, lang, message)
				return
			}
		}
		if target != "" {
			if !filepath.IsAbs(target) {
				target = filepath.Join(current.Folder, target)
			}
			target = filepath.Clean(target)
			if message := inboxTargetError(target, folder, current, lang); message != "" {
				writeGlobalError(w, http.StatusBadRequest, lang, message)
				return
			}
			if db.SameFolder(target, current.Folder) {
				target = ""
			}
		}
		if _, err := settings.TryUpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
			s.InboxFolder, s.InboxTarget = folder, target
		}); err != nil {
			writeGlobalError(w, http.StatusInternalServerError, lang, i18n.Translatef(lang, "The settings could not be saved: %v", err))
			return
		}
		web.invalidateDerived()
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
		targets, _, err := web.inboxPlan(paths)
		if err == nil && !inboxHasRoom(targets) {
			err = errInboxNoRoom
		}
		if err != nil {
			web.releaseScan("")
			writeGlobalError(w, http.StatusConflict, lang, err.Error())
			return
		}
		operations, err := web.runOrganizeFiles(ORGANIZE_ACTION_INBOX, paths, tasklog.TRIGGER_MANUAL)
		if err != nil {
			web.releaseScan("")
			writeGlobalError(w, http.StatusBadRequest, lang, err.Error())
			return
		}
		web.releaseScan(tasklog.TRIGGER_ORGANIZE)
		moved, failed := inboxResult(operations, paths, lang)
		writeJSON(w, http.StatusOK, map[string]any{"moved": moved, "failed": failed})
	}).Methods("POST")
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
