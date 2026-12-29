package web

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The files that stay in the inbox (#266): the ones that are broken, and the ones the library has
// already. They can be deleted from there, by the rules of the Space page: a copy only once the one
// that stays was checked and is sound, and a NUP and an NSP or XCI never for each other. A file
// ready to go to the library is never one of them, nor any file out of the inbox.

// why a file of the inbox is deleted, in its task and in the quarantine
const (
	INBOX_DELETED_DAMAGED    = "deleted from the inbox: damaged"
	INBOX_DELETED_UNREADABLE = "deleted from the inbox: it cannot be read"
	INBOX_DELETED_DUPLICATE  = "deleted from the inbox: duplicate"
	INBOX_DELETED_OLD        = "deleted from the inbox: old update"
)

// a file the scan could not read is of no use only once it is not being written any more
const inboxQuiet = 10 * time.Minute

var (
	errInboxStale    = errorString("The files of the inbox have changed: open the page again.")
	errInboxInUse    = errorString("One of the files cannot be opened now: it may be in use.")
	errInboxModified = errorString("One of these files takes the place of a modified one: open the page again.")
)

// inboxLeftover is what is known of a file of the inbox that is broken, or that is there already.
type inboxLeftover struct {
	file db.ExtendedFileInfo
	note InboxNote
	// it does not go to the library
	stays bool
	// why it can be deleted, translated, "" when it cannot; and the reason of its task
	why    string
	reason string
	// what to know before it is deleted, translated: it is not chosen with the others
	caution string
}

// inboxLeftovers are the files of the inbox that are broken or there already, by clean path. stays is
// why Organize leaves files there (see planInbox), to know the ones a copy has the name of.
func (web *Web) inboxLeftovers(localDB *db.LocalSwitchFilesDB, inbox process.Inbox, stays map[string]string, lang string) map[string]inboxLeftover {
	leftovers := map[string]inboxLeftover{}
	if localDB == nil || inbox.Folder == "" {
		return leftovers
	}
	store := web.verifications()
	library := settings.ReadSettings(web.dataFolder).Folder
	inUse := process.FilesInUse(localDB)
	listed, _ := inboxGames(localDB, inbox)
	damaged := func(file db.ExtendedFileInfo, found inboxLeftover) inboxLeftover {
		// whatever else is known of it, a file found damaged by its contents is of no use
		if file.IsDir || !store.stillDamaged(checkPath(file)) {
			return found
		}
		found.file, found.stays, found.caution = file, true, ""
		found.why, found.reason = i18n.Translate(lang, "Damaged"), INBOX_DELETED_DAMAGED
		return found
	}
	for file, skipped := range localDB.Skipped {
		path := checkPath(file)
		if !inbox.HasFile(path) || skipped.ReasonCode == db.REASON_UNSUPPORTED_TYPE {
			continue
		}
		found := inboxLeftover{file: file}
		switch skipped.ReasonCode {
		case db.REASON_DUPLICATE, db.REASON_OTHER_FORMAT, db.REASON_OLD_UPDATE:
			// not one that also holds what the library keeps
			if inUse[path] {
				continue
			}
			found = web.inboxRepeat(file, skipped, inbox, library, listed[path] != nil, lang)
		case db.REASON_FILENAME_FALLBACK:
			// known by its name: only one cut short is broken for sure
			kind := ISSUE_TRUNCATED
			if !skipped.CutShort && !db.CutShort(nil, skipped.ReasonText) {
				if listed[path] != nil {
					continue
				}
				kind = ISSUE_FILENAME
			}
			found = inboxUnread(file, kind, skipped, lang)
		default:
			kind := ""
			if skipped.ReasonCode == db.REASON_MALFORMED_FILE {
				kind = kindOfIssue(skipped.ReasonText, skipped.CutShort)
			}
			found = inboxUnread(file, kind, skipped, lang)
		}
		leftovers[path] = damaged(file, found)
	}
	copies := inboxCopies(localDB, inbox)
	for _, title := range localDB.TitlesMap {
		for _, file := range process.TitleFiles(title) {
			path := checkPath(file)
			if _, known := leftovers[path]; known || title.IsSplit || !inbox.HasFile(path) {
				continue
			}
			found := inboxLeftover{}
			if reason := stays[path]; reason == process.REASON_DUPLICATE_AT_DESTINATION || reason == process.REASON_NAME_TAKEN_AT_DESTINATION {
				found = web.inboxNameTaken(file, copies[path], inbox, library, lang)
			}
			if found = damaged(file, found); found.stays {
				leftovers[path] = found
			}
		}
	}
	for path, found := range leftovers {
		if found.why != "" && (found.file.IsDir || linkedOut(path, inbox)) {
			found.why, found.caution = "", ""
			leftovers[path] = found
		}
	}
	return leftovers
}

// linkedOut tells whether a file of the inbox lies in fact out of it, in a folder a link of the inbox
// leads to: nothing is deleted there.
func linkedOut(path string, inbox process.Inbox) bool {
	folder, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return false
	}
	root, err := filepath.EvalSymlinks(inbox.Folder)
	return err == nil && !process.InsideFolder(folder, root)
}

// inboxUnread is a file the scan could not read. One cut short can go, and so can one that could
// not be read for another reason once the user looked at it; never one that asks for a key.
func inboxUnread(file db.ExtendedFileInfo, kind string, skipped db.SkippedFile, lang string) inboxLeftover {
	found := inboxLeftover{file: file, stays: true, note: InboxNote{Text: i18n.Translate(lang, "It cannot be read"), Help: i18n.TranslateIssue(lang, skipped.ReasonText)}}
	if kind != ISSUE_TRUNCATED && kind != ISSUE_UNREADABLE {
		return found
	}
	cause := issueCause(kind, skipped.ReasonText, lang)
	if cause != "" {
		found.note.Help = cause
	}
	if len(settledFiles([]db.ExtendedFileInfo{file}, inboxQuiet)) == 0 {
		found.note.Help = i18n.Translate(lang, "It changed a moment ago: it may still be being copied.")
		return found
	}
	found.why, found.reason = found.note.Text, INBOX_DELETED_UNREADABLE
	if cause != "" {
		found.why = cause
	}
	if kind == ISSUE_UNREADABLE {
		found.caution = i18n.Translate(lang, "It could not be read, but it may not be broken")
	}
	return found
}

// inboxRepeat is a file of the inbox another one stands for: a copy of what the library has, or an
// older version of it. listed tells that the library lists it, as it does each update of a game: it
// can go to the library when it is not of no use.
func (web *Web) inboxRepeat(file db.ExtendedFileInfo, skipped db.SkippedFile, inbox process.Inbox, library string, listed bool, lang string) inboxLeftover {
	found := inboxLeftover{file: file, stays: true}
	kept := keptBy(skipped.ReasonText)
	// the other one waits in the inbox too
	here := kept != "" && inbox.HasFile(kept)
	where := displayPath(library, kept)
	if here {
		where = displayPath(inbox.Folder, kept)
	}
	tell := func(text string, help string) {
		found.note = InboxNote{Text: i18n.Translate(lang, text), Help: where}
		if help != "" {
			found.note.Help = i18n.Translate(lang, help)
			if where != "" {
				found.note.Help += " (" + where + ")"
			}
		}
	}
	if listed && db.KeptInOtherFormat(file, skipped) {
		// an update of the other format, older than the one of the library: both stay, and it goes
		return inboxLeftover{file: file}
	}
	if skipped.OtherVersion {
		tell("The library has another version of it", "")
		return found
	}
	if db.KeptInOtherFormat(file, skipped) {
		tell("The library has it in another format", "A NUP and an NSP or XCI are never deleted for each other.")
		return found
	}
	refusal := web.cleanupRefusal(file, skipped)
	copies, _ := web.keptCopiesOf(file)
	copies = append(copies, kept)
	for _, other := range copies {
		if refusal == "" && process.SameFile(checkPath(file), other) {
			refusal = process.REASON_SAME_FILE
		}
	}
	_, modified := web.checkedSignatures(checkPath(file))
	if skipped.ReasonCode == db.REASON_OLD_UPDATE {
		text := "The library has a newer one"
		if here {
			text = "A newer one is here too"
		}
		if refusal != "" {
			// kept on purpose, or the newer one may not do for it: it goes to the library as before
			tell(text, refusal)
			found.stays = !listed
			return found
		}
		tell(text, "")
		if listed && updateKeyOf(file) != "" {
			tell(text, "To move it anyway, press Keep this update on the page of its game.")
		}
		found.why, found.reason = i18n.Translate(lang, text), INBOX_DELETED_OLD
	} else {
		text, changed := "The library has it already", false
		for _, other := range copies {
			_, modified := web.checkedSignatures(other)
			changed = changed || modified
		}
		switch {
		case here:
			text = "It is here twice"
		case changed:
			text = "The library has it already, modified"
		case refusal == NOTE_SPACE_VERIFY_KEPT:
			text = "The library has it already, not checked"
		}
		// never by itself, but the user may delete it once told, as on the Space page
		told := (refusal == NOTE_SPACE_KEPT_PARTIAL || refusal == NOTE_SPACE_KEPT_MODIFIED) && web.keptWithoutErrors(file, kept)
		if refusal != "" && !told {
			if refusal == NOTE_SPACE_VERIFY_KEPT && !here {
				refusal = "Check the files looks at the copy of the library too: once it is known to be sound, this one can be deleted."
			}
			tell(text, refusal)
			return found
		}
		tell(text, "")
		found.why, found.reason = i18n.Translate(lang, text), INBOX_DELETED_DUPLICATE
		if text == "The library has it already" && !told {
			found.why = i18n.Translate(lang, "The library has it already, checked and sound")
		}
		switch {
		case changed && !modified:
			if !here && inboxCheck(checkPath(file), web.verifications()) == INBOX_UNCHECKED {
				tell(text, "Check the files: an original can take the place of the modified one.")
			} else if !here {
				tell(text, "To move this one to the library, press Keep this one on the Issues page.")
			}
			found.caution = i18n.Translate(lang, "The one that stays is modified: this may be the only original")
			return found
		case told:
			found.caution = i18n.Translate(lang, "The one that stays could not be checked whole")
		}
	}
	if modified {
		found.caution = i18n.Translate(lang, "This one is modified: the one that stays may not be the same")
	}
	return found
}

// inboxNameTaken is a file of the inbox the scan keeps instead of a copy of the library, as the
// smaller one for example (see db.PreferDuplicate), that cannot go there: a file has its name. It is
// one the library has already when one of those copies holds everything it does, by the rules of any
// other copy (#266). When that copy is modified, it tells how to make room for this one (#274), which
// can be no known original of the very same: that one takes its place (see inboxReplacements).
func (web *Web) inboxNameTaken(file db.ExtendedFileInfo, copies []string, inbox process.Inbox, library string, lang string) inboxLeftover {
	found := inboxLeftover{}
	for _, other := range copies {
		if !web.holdsAllOf(other, checkPath(file)) {
			continue
		}
		found = web.inboxRepeat(file, db.SkippedFile{ReasonCode: db.REASON_DUPLICATE, ReasonText: "duplicate file (" + other + ")"}, inbox, library, true, lang)
		if found.why != "" {
			if web.maybeOnlyOriginal(checkPath(file), other) && inboxCheck(checkPath(file), web.verifications()) != INBOX_UNCHECKED {
				found.note.Help = i18n.Translate(lang, "To move this one to the library, delete the modified one on the Space page first.") + " (" + displayPath(library, other) + ")"
			}
			break
		}
	}
	return found
}

// holdsAllOf tells whether a file holds every title another one does, of the same version; not when
// one of them cannot be read.
func (web *Web) holdsAllOf(path string, other string) bool {
	theirs, read := web.heldTitles(other)
	if !read || len(theirs) == 0 {
		return false
	}
	held, read := web.heldTitles(path)
	for _, title := range theirs {
		if !read || !slices.ContainsFunc(held, func(own heldTitle) bool {
			return own.version == title.version && strings.EqualFold(own.id, title.id)
		}) {
			return false
		}
	}
	return true
}

// keptWithoutErrors tells whether every copy that stays for a duplicate was checked without errors,
// though not whole (an update needs its game for that) or modified. The user may delete the duplicate
// then, as on the Space page.
func (web *Web) keptWithoutErrors(file db.ExtendedFileInfo, kept string) bool {
	copies, read := web.keptCopiesOf(file)
	if !read {
		return false
	}
	for _, other := range append(copies, kept) {
		entry := SpaceFile{Path: checkPath(file), KeptBy: other, Deletable: true}
		web.requireSoundKeptCopy(&entry)
		if (!entry.Deletable && !entry.OnRequest) || db.OtherFormat(entry.Path, other) {
			return false
		}
	}
	return true
}

// inboxRivals are the files of the library that lose their place to a file of the inbox once it is
// moved, by its clean path: the copy of the library becomes the duplicate, or the older version. No
// file is written over, but Space and the cleanups may delete them from then on.
func inboxRivals(localDB *db.LocalSwitchFilesDB, inbox process.Inbox) map[string][]string {
	rivals := map[string][]string{}
	if localDB == nil || inbox.Folder == "" {
		return rivals
	}
	// the updates of the library an own newer one stood for already
	older := map[string]bool{}
	for _, title := range localDB.TitlesMap {
		newest := -1
		for version, update := range title.Updates {
			if version > newest && !inbox.HasFile(checkPath(update.ExtendedInfo)) {
				newest = version
			}
		}
		for version, update := range title.Updates {
			if version < newest {
				older[checkPath(update.ExtendedInfo)] = true
			}
		}
	}
	for file, skipped := range localDB.Skipped {
		path := checkPath(file)
		if kept := keptInInbox(file, skipped, inbox); kept != "" && !older[path] {
			rivals[kept] = append(rivals[kept], path)
		}
	}
	for _, paths := range rivals {
		sort.Strings(paths)
	}
	return rivals
}

// keptInInbox is the file of the inbox the scan keeps instead of a file of the library, its copy or
// an older version of it, by its clean path; "" when there is none.
func keptInInbox(file db.ExtendedFileInfo, skipped db.SkippedFile, inbox process.Inbox) string {
	if (skipped.ReasonCode != db.REASON_DUPLICATE && skipped.ReasonCode != db.REASON_OLD_UPDATE) || inbox.HasFile(checkPath(file)) {
		return ""
	}
	kept := keptBy(skipped.ReasonText)
	if kept == "" || !inbox.HasFile(kept) || skipped.OtherVersion || db.OtherFormat(checkPath(file), kept) {
		return ""
	}
	return filepath.Clean(kept)
}

// inboxCopies are the copies of the library, of the same version, of each file of the inbox the scan
// keeps instead, by its clean path.
func inboxCopies(localDB *db.LocalSwitchFilesDB, inbox process.Inbox) map[string][]string {
	copies := map[string][]string{}
	for file, skipped := range localDB.Skipped {
		if kept := keptInInbox(file, skipped, inbox); kept != "" && skipped.ReasonCode == db.REASON_DUPLICATE {
			copies[kept] = append(copies[kept], checkPath(file))
		}
	}
	for _, paths := range copies {
		sort.Strings(paths)
	}
	return copies
}

// inboxLibrary is the library as the inbox goes by it: an original that waits there is the copy kept
// instead of a modified one of the very same, whatever kind of copy the settings keep, as the scan does
// when it chooses by itself (#274). over is the modified one of each of them, by its clean path. Not
// when that one was chosen with "Keep this one": it stays. The library itself does not change.
func (web *Web) inboxLibrary(localDB *db.LocalSwitchFilesDB, inbox process.Inbox) (library *db.LocalSwitchFilesDB, over map[string]string) {
	over = map[string]string{}
	if localDB == nil || inbox.Folder == "" {
		return localDB, over
	}
	chosen := pathKeys(settings.ReadSettings(web.dataFolder).OrganizeOptions.KeepFiles)
	originals := map[string]db.ExtendedFileInfo{}
	for file, skipped := range localDB.Skipped {
		path, kept := checkPath(file), filepath.Clean(keptBy(skipped.ReasonText))
		if skipped.ReasonCode != db.REASON_DUPLICATE || skipped.OtherVersion || file.IsDir || !inbox.HasFile(path) || inbox.HasFile(kept) ||
			chosen[process.PathKey(kept)] || db.KeptInOtherFormat(file, skipped) {
			continue
		}
		if original, _ := web.checkedSignatures(path); !original {
			continue
		}
		if _, modified := web.checkedSignatures(kept); !modified || !web.holdsAllOf(path, kept) || !web.holdsAllOf(kept, path) {
			continue
		}
		// of two of them, always the same one
		if other, ok := originals[kept]; !ok || path < checkPath(other) {
			originals[kept] = file
		}
	}
	if len(originals) == 0 {
		return localDB, over
	}
	view := *localDB
	view.TitlesMap, view.Skipped = maps.Clone(localDB.TitlesMap), maps.Clone(localDB.Skipped)
	for key, title := range localDB.TitlesMap {
		if title.IsSplit || !slices.ContainsFunc(process.TitleFiles(title), func(file db.ExtendedFileInfo) bool { _, ok := originals[checkPath(file)]; return ok }) {
			continue
		}
		instead := func(file db.SwitchFileInfo) db.SwitchFileInfo {
			if original, ok := originals[checkPath(file.ExtendedInfo)]; ok {
				view.Skipped[file.ExtendedInfo] = db.SkippedFile{ReasonCode: db.REASON_DUPLICATE, ReasonText: "duplicate file (" + checkPath(original) + ")"}
				delete(view.Skipped, original)
				over[checkPath(original)] = checkPath(file.ExtendedInfo)
				file.ExtendedInfo = original
			}
			return file
		}
		changed := *title
		changed.Updates, changed.Dlc = maps.Clone(title.Updates), maps.Clone(title.Dlc)
		if title.BaseExist {
			changed.File = instead(title.File)
		}
		for version, update := range title.Updates {
			changed.Updates[version] = instead(update)
		}
		for id, dlc := range title.Dlc {
			changed.Dlc[id] = instead(dlc)
		}
		view.TitlesMap[key] = &changed
	}
	// the other copies of the same are copies of the original then
	for file, skipped := range view.Skipped {
		if original, ok := originals[filepath.Clean(keptBy(skipped.ReasonText))]; ok && skipped.ReasonCode == db.REASON_DUPLICATE && !skipped.OtherVersion {
			skipped.ReasonText = "duplicate file (" + checkPath(original) + ")"
			view.Skipped[file] = skipped
		}
	}
	return &view, over
}

// keepOriginals keeps the originals the inbox moved to the library as the copy kept, when a modified
// one stays on the disk that the settings would keep instead (over, see inboxLibrary): as with "Keep
// this one", or the next scan would make the original the duplicate.
func (web *Web) keepOriginals(operations []process.Operation, over map[string]string) {
	for _, op := range operations {
		modified := over[filepath.Clean(op.From)]
		if op.Kind != process.OP_MOVE || op.Error != "" || modified == "" || process.SameFile(op.To, modified) {
			continue
		}
		if _, err := os.Stat(modified); err != nil {
			continue
		}
		settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
			s.OrganizeOptions.KeepFiles = keptChoices(s.OrganizeOptions.KeepFiles, op.To, modified)
		})
	}
}

// inboxReplacements are the modified copies of the library that an original of the inbox may take the
// name of, by its clean path (#274): both were checked and hold the very same, and the copy is one the
// Space page would let go for it. Nothing is done with them until the user is told.
func (web *Web) inboxReplacements(localDB *db.LocalSwitchFilesDB, inbox process.Inbox) map[string][]string {
	replaces := map[string][]string{}
	if localDB == nil || inbox.Folder == "" {
		return replaces
	}
	inUse := process.FilesInUse(localDB)
	for file, skipped := range localDB.Skipped {
		path, original := checkPath(file), keptInInbox(file, skipped, inbox)
		if original == "" || skipped.ReasonCode != db.REASON_DUPLICATE || file.IsDir || inUse[path] || linkedOut(original, inbox) {
			continue
		}
		isOriginal, _ := web.checkedSignatures(original)
		_, modified := web.checkedSignatures(path)
		if isOriginal && modified && web.holdsAllOf(original, path) && web.holdsAllOf(path, original) && web.cleanupRefusal(file, skipped) == "" {
			replaces[original] = append(replaces[original], path)
		}
	}
	return replaces
}

// modifiedOnes are the files of paths a check found with an NCA not signed by Nintendo, as they are
// now: with mods added, for example.
func (web *Web) modifiedOnes(paths []string) []string {
	modified := []string{}
	for _, path := range paths {
		if _, _, unsigned := web.verifications().flaggedNow(path); len(unsigned) > 0 {
			modified = append(modified, path)
		}
	}
	return modified
}

// inboxChecks are the files the check of the inbox reads: its files, its copies of what the library
// has, and the files of the library to know before any of them is moved or deleted (others).
func (web *Web) inboxChecks(localDB *db.LocalSwitchFilesDB, inbox process.Inbox) (own []string, others []string) {
	if localDB == nil || inbox.Folder == "" {
		return nil, nil
	}
	seen := map[string]bool{}
	add := func(path string) {
		if path = filepath.Clean(path); seen[path] {
			return
		}
		seen[path] = true
		if inbox.HasFile(path) {
			own = append(own, path)
		} else {
			others = append(others, path)
		}
	}
	for _, path := range inbox.Files(localDB) {
		add(path)
	}
	for file, skipped := range localDB.Skipped {
		if skipped.ReasonCode != db.REASON_DUPLICATE || skipped.OtherVersion || !inbox.HasFile(checkPath(file)) || db.KeptInOtherFormat(file, skipped) {
			continue
		}
		add(checkPath(file))
		copies, _ := web.keptCopiesOf(file)
		for _, kept := range append(copies, keptBy(skipped.ReasonText)) {
			if kept != "" {
				add(kept)
			}
		}
	}
	for _, paths := range inboxRivals(localDB, inbox) {
		for _, path := range paths {
			add(path)
		}
	}
	sort.Strings(own)
	sort.Strings(others)
	return own, others
}

// inboxDeletable are the files of the inbox that can be deleted, by the key of their path.
func (web *Web) inboxDeletable(localDB *db.LocalSwitchFilesDB, inbox process.Inbox, stays map[string]string) map[string]inboxLeftover {
	byKey := map[string]inboxLeftover{}
	for path, found := range web.inboxLeftovers(localDB, inbox, stays, "") {
		if found.stays && found.why != "" {
			byKey[process.PathKey(path)] = found
		}
	}
	return byKey
}

// deleteFromInbox deletes the files of the inbox chosen, each only if it is still broken or there
// already, and the folders of the inbox they leave empty. warned are the ones the user was told
// something of before choosing them.
func (web *Web) deleteFromInbox(paths []string, warned []string, forGood bool) (deleted int, freed int64, asked int, err error) {
	settingsObj := settings.ReadSettings(web.dataFolder)
	_, localDB := web.state.get()
	inbox := inboxOf(settingsObj)
	localDB, _ = web.inboxLibrary(localDB, inbox)
	byKey := web.inboxDeletable(localDB, inbox, nil)
	for _, path := range paths {
		if _, ok := byKey[process.PathKey(path)]; !ok && localDB != nil && inbox.Folder != "" {
			// a copy may have its name in the library, which only Organize tells
			if plan, planErr := web.planInbox(inbox.Files(localDB)); planErr == nil {
				byKey = web.inboxDeletable(localDB, inbox, plan.stays)
			}
			break
		}
	}
	chosen, told := map[string]bool{}, pathKeys(warned)
	files, reasons := []db.ExtendedFileInfo{}, []string{}
	for _, path := range paths {
		key := process.PathKey(path)
		if chosen[key] {
			continue
		}
		found, ok := byKey[key]
		if !ok || (found.caution != "" && !told[key]) {
			// moved, or found modified, since the page was drawn
			return 0, 0, 0, errInboxStale
		}
		chosen[key] = true
		files, reasons = append(files, found.file), append(reasons, found.reason)
	}
	switch {
	case len(files) == 0:
		return 0, 0, 0, errRemoveNone
	case !quarantineOn(settingsObj.Quarantine) && !forGood:
		return 0, 0, 0, errRemoveForGood
	}
	for _, file := range files {
		// a disk that dropped, or a file in use, is never taken for a broken one
		if !readsNow(checkPath(file)) {
			return 0, 0, 0, errInboxInUse
		}
	}
	sizes := map[string]int64{}
	for _, file := range files {
		sizes[checkPath(file)] = file.Size
	}
	gone := []string{}
	_, _, err = web.removeFilesAsTaskThen(files, reasons, func(removed []process.Operation) {
		for _, op := range removed {
			if op.Kind == process.OP_DELETE && op.Error == "" {
				gone = append(gone, op.From)
				freed += sizes[filepath.Clean(op.From)]
			}
		}
		process.DeleteEmptied(gone, append(scanFolders(settingsObj), settingsObj.InboxTarget))
	})
	return len(gone), freed, len(files), err
}

func (web *Web) handleInboxDelete() {
	web.router.HandleFunc("/organize/inbox/delete", func(w http.ResponseWriter, r *http.Request) {
		lang := web.requestLanguage(r)
		_ = r.ParseForm()
		deleted, freed, asked, err := web.deleteFromInbox(r.PostForm["path"], r.PostForm["warned"], r.PostFormValue("forever") == "true")
		if err != nil {
			status := http.StatusConflict
			if err == errRemoveNone || err == errRemoveForGood {
				status = http.StatusBadRequest
			}
			writeGlobalError(w, status, lang, err.Error())
			return
		}
		web.sugarLogger.Infof("[Deleted from the inbox: %d files, %d bytes]", deleted, freed)
		web.Rescan(tasklog.TRIGGER_ORGANIZE)
		writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "failed": asked - deleted, "freed": freed})
	}).Methods("POST")
}
