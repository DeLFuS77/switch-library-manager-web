package web

import (
	"encoding/json"
	"errors"
	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/dtrunk90/switch-library-manager-web/internal/awake"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

const (
	ORGANIZE_ACTION_ORGANIZE = "organize"
	ORGANIZE_ACTION_CLEANUP  = "cleanup"
	// the new files only, into the folders of their games: the ones of the automation, or the
	// loose files in the library folders
	ORGANIZE_ACTION_NEW = "new"
	// the files chosen in the inbox, into the library (see inbox.go)
	ORGANIZE_ACTION_INBOX = "inbox"
)

type OrganizePageData struct {
	GlobalPageData
	// the languages the names can be written in, by code
	NameLanguages []string
	Settings      *settings.AppSettings
	// the runs of Organize that can be undone, the newest first
	UndoRuns []UndoRunRow
	// the files the scan could not read, by kind: Organize leaves them out (see unreadableCounts)
	Unreadable []IssueKindCount
	Inbox      InboxPage
}

// unreadableKinds are the kinds of issue of the files the scan could not read, which Organize
// leaves out, as it knows nothing of them: the keys first, as newer keys bring those back.
var unreadableKinds = []string{ISSUE_KEYS, ISSUE_UNREADABLE, ISSUE_TRUNCATED}

// unreadableCounts are the files Organize leaves out as it cannot read them, by kind, for the
// notice at the top of its page: empty when it reads them all.
func (web *Web) unreadableCounts() []IssueKindCount {
	counts := map[string]IssueKindCount{}
	for _, count := range web.issueKindCounts() {
		counts[count.Kind] = count
	}
	result := []IssueKindCount{}
	for _, kind := range unreadableKinds {
		if count, found := counts[kind]; found {
			result = append(result, count)
		}
	}
	return result
}

type OrganizeForm struct {
	CreateFolderPerGame        bool   `in:"form=create_folder_per_game"`
	FolderNameTemplate         string `in:"form=folder_name_template"`
	RenameFiles                bool   `in:"form=rename_files"`
	NameLanguage               string `in:"form=name_language"`
	FileNameTemplate           string `in:"form=file_name_template"`
	BaseFileNameTemplate       string `in:"form=base_file_name_template"`
	UpdateFileNameTemplate     string `in:"form=update_file_name_template"`
	DlcFileNameTemplate        string `in:"form=dlc_file_name_template"`
	ShortDlcNames              bool   `in:"form=short_dlc_names"`
	SwitchSafeFileNames        bool   `in:"form=switch_safe_file_names"`
	KeepColons                 bool   `in:"form=keep_colons"`
	KeepNamesWithId            bool   `in:"form=keep_names_with_id"`
	DlcFolder                  string `in:"form=dlc_folder"`
	UpdatesFolder              string `in:"form=updates_folder"`
	BaseFolder                 string `in:"form=base_folder"`
	KeepGameFolders            bool   `in:"form=keep_game_folders"`
	FoldersWithIds             bool   `in:"form=folders_with_ids"`
	DlcOwnFolders              bool   `in:"form=dlc_own_folders"`
	ProcessWhenMissingBaseGame bool   `in:"form=process_when_missing_base_game"`
	MoveExtraFiles             bool   `in:"form=move_extra_files"`
	OrganizeMods               bool   `in:"form=organize_mods"`
	ModsFolder                 string `in:"form=mods_folder"`
	DeleteEmptyFolders         bool   `in:"form=delete_empty_folders"`
	DeleteDuplicateFiles       bool   `in:"form=delete_duplicate_files"`
	KeepDuplicate              string `in:"form=keep_duplicate"`
	KeepUpdatesWithCheats      bool   `in:"form=keep_updates_with_cheats"`
	SetAsideFailed             bool   `in:"form=set_aside_failed"`
	SetAsideModified           bool   `in:"form=set_aside_modified"`
}

// duplicatesChanging counts the duplicates whose other copy is kept with the choice keep,
// from the library as it is: with the first one found, the order of the scan decides.
func (web *Web) duplicatesChanging(keep string) int {
	_, localDB := web.state.get()
	if localDB == nil || keep == settings.KEEP_FIRST_FOUND {
		return 0
	}
	files := map[string]db.ExtendedFileInfo{}
	titles := map[string]int{}
	add := func(file db.ExtendedFileInfo) {
		path := filepath.Join(file.BaseFolder, file.FileName)
		files[path] = file
		titles[path]++
	}
	for _, local := range localDB.TitlesMap {
		if local.BaseExist {
			add(local.File.ExtendedInfo)
		}
		for _, update := range local.Updates {
			add(update.ExtendedInfo)
		}
		for _, dlc := range local.Dlc {
			add(dlc.ExtendedInfo)
		}
	}
	count := 0
	for file, skipped := range localDB.Skipped {
		// a base game of another version stays whatever copy the settings keep
		if skipped.ReasonCode != db.REASON_DUPLICATE || skipped.OtherVersion {
			continue
		}
		kept, ok := files[keptBy(skipped.ReasonText)]
		path := filepath.Join(file.BaseFolder, file.FileName)
		if ok && keep == settings.KEEP_AUTO {
			// an original goes before a modified copy, as in the scan
			original, modified := web.checkedSignatures(path)
			keptOriginal, keptModified := web.checkedSignatures(keptBy(skipped.ReasonText))
			if original && keptModified {
				count++
				continue
			}
			if modified && keptOriginal {
				continue
			}
		}
		if ok && db.PreferDuplicate(keep, kept, titles[keptBy(skipped.ReasonText)], file, max(titles[path], 1)) {
			count++
		}
	}
	return count
}

func (f *OrganizeForm) toOptions(current settings.OrganizeOptions) settings.OrganizeOptions {
	current.CreateFolderPerGame = f.CreateFolderPerGame
	current.FolderNameTemplate = strings.TrimSpace(f.FolderNameTemplate)
	current.RenameFiles = f.RenameFiles
	current.FileNameTemplate = strings.TrimSpace(f.FileNameTemplate)
	current.NameLanguage = nameLanguage(f.NameLanguage)
	current.BaseFileNameTemplate = strings.TrimSpace(f.BaseFileNameTemplate)
	current.UpdateFileNameTemplate = strings.TrimSpace(f.UpdateFileNameTemplate)
	current.DlcFileNameTemplate = strings.TrimSpace(f.DlcFileNameTemplate)
	current.WholeDlcNames = !f.ShortDlcNames
	current.SwitchSafeFileNames = f.SwitchSafeFileNames
	// with the names for the Switch the switch is off and not sent: the choice stays for later
	if !f.SwitchSafeFileNames {
		current.KeepColons = f.KeepColons
	}
	current.KeepNamesWithId = f.KeepNamesWithId
	current.DlcFolder = strings.TrimSpace(f.DlcFolder)
	current.UpdatesFolder = strings.TrimSpace(f.UpdatesFolder)
	current.BaseFolder = strings.TrimSpace(f.BaseFolder)
	current.KeepGameFolders = f.KeepGameFolders
	current.FoldersWithIds = f.FoldersWithIds
	current.DlcInOneFolder = !f.DlcOwnFolders
	current.ProcessWhenMissingBaseGame = f.ProcessWhenMissingBaseGame
	current.LeaveExtraFiles = !f.MoveExtraFiles
	current.OrganizeMods = f.OrganizeMods
	current.ModsFolder = strings.TrimSpace(f.ModsFolder)
	current.DeleteEmptyFolders = f.DeleteEmptyFolders
	current.DeleteDuplicateFiles = f.DeleteDuplicateFiles
	current.DeleteUpdatesWithCheats = !f.KeepUpdatesWithCheats
	current.SetAsideFailed = f.SetAsideFailed
	current.SetAsideModified = f.SetAsideFailed && f.SetAsideModified
	current.KeepDuplicate = settings.KEEP_FIRST_FOUND
	for _, choice := range settings.KeepDuplicateChoices {
		if f.KeepDuplicate == choice {
			current.KeepDuplicate = choice
		}
	}
	return current
}

// nameLanguage is a language the names of the files can be written in, "" for the usual one.
func nameLanguage(value string) string {
	if value == i18n.DEFAULT_LANGUAGE {
		return ""
	}
	return i18n.SupportedLanguage(value)
}

type ApiOperation struct {
	Kind   string `json:"kind"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Reason string `json:"reason,omitempty"`
	Error  string `json:"error,omitempty"`
	// the group of the preview it goes in (process.GROUP_*), which a run can leave out (#250)
	Group string `json:"group,omitempty"`
}

// operationGroup is the group of the preview a change goes in, as a run that applies only some
// groups tells them apart (see process.MoveGroup).
func operationGroup(op process.Operation) string {
	switch op.Kind {
	case process.OP_MOVE:
		if op.Reason != "" {
			// moved with a reason: renamed in its folder as its place was taken
			return process.GROUP_REVIEW
		}
		return process.MoveGroup(op.From, op.To)
	case process.OP_DELETE:
		if op.Reason == process.REASON_EMPTY_FOLDER {
			return process.GROUP_CLEANUP
		}
		return process.GROUP_DELETE
	case process.OP_CLEANUP:
		return process.GROUP_CLEANUP
	case process.OP_ASIDE:
		return process.GROUP_ASIDE
	}
	return ""
}

type OrganizeResponse struct {
	DryRun        bool           `json:"dryRun"`
	LibraryFolder string         `json:"libraryFolder"`
	Operations    []ApiOperation `json:"operations"`
	Changes       int            `json:"changes"`
	Errors        int            `json:"errors"`
	// files kept because the copy that stays was not checked yet
	NeedsVerify int `json:"needsVerify,omitempty"`
}

// displayPath shortens paths inside the library folder to keep the preview readable.
func displayPath(libraryFolder string, path string) string {
	if path == "" || libraryFolder == "" {
		return path
	}
	if rel, err := filepath.Rel(libraryFolder, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rel
	}
	return path
}

func newOrganizeResponse(operations []process.Operation, dryRun bool, libraryFolder string, lang string) OrganizeResponse {
	response := OrganizeResponse{DryRun: dryRun, Operations: []ApiOperation{}, LibraryFolder: libraryFolder}
	for _, op := range operations {
		apiOp := ApiOperation{Kind: op.Kind, Group: operationGroup(op)}
		apiOp.From = displayPath(libraryFolder, op.From)
		apiOp.To = displayPath(libraryFolder, op.To)
		apiOp.Error = i18n.Translate(lang, op.Error)
		apiOp.Reason = i18n.Translate(lang, op.Reason)
		response.Operations = append(response.Operations, apiOp)
		if op.Reason == NOTE_SPACE_VERIFY_KEPT || op.Reason == NOTE_SPACE_VERIFY {
			response.NeedsVerify++
		}
		if op.Error != "" {
			response.Errors++
		} else if op.Kind != process.OP_SKIP && op.Kind != process.OP_CLEANUP {
			response.Changes++
		}
	}
	return response
}

// errNamesNotLoaded is returned while the names of the games in the language chosen are missing.
var errNamesNotLoaded = errorString("The names of the games in the language chosen are not downloaded yet. Try again in a moment; if it goes on, synchronize.")

// organize plans (dryRun) or performs an organize action on the current library.
func (web *Web) organize(action string, dryRun bool) ([]process.Operation, error) {
	return web.organizeFiles(action, nil, dryRun)
}

// looseFiles are the files of the library that lie in a library folder itself, outside the
// folders of the games: the ones uploaded or copied there.
func looseFiles(localDB *db.LocalSwitchFilesDB, roots []string) []string {
	isRoot := map[string]bool{}
	for _, root := range roots {
		isRoot[filepath.Clean(root)] = true
	}
	paths := []string{}
	add := func(file db.ExtendedFileInfo) {
		if isRoot[filepath.Clean(file.BaseFolder)] {
			paths = append(paths, filepath.Join(file.BaseFolder, file.FileName))
		}
	}
	for _, local := range localDB.TitlesMap {
		if local.BaseExist {
			add(local.File.ExtendedInfo)
		}
		for _, update := range local.Updates {
			add(update.ExtendedInfo)
		}
		for _, dlc := range local.Dlc {
			add(dlc.ExtendedInfo)
		}
	}
	return paths
}

// organizeFiles is organize; the new files action takes paths, or the loose files when nil.
func (web *Web) organizeFiles(action string, paths []string, dryRun bool) ([]process.Operation, error) {
	return web.organizeGroups(action, paths, nil, dryRun)
}

// organizeOptions are the options of Organize with what the settings and the checks tell of the
// library; an error when the names of the language chosen are missing.
func (web *Web) organizeOptions(settingsObj *settings.AppSettings, inbox process.Inbox, target string) (settings.OrganizeOptions, error) {
	options := settingsObj.OrganizeOptions
	options.ExcludeFolders = settingsObj.ExcludeFolders
	// the names the pages show: the ones of the game files too, with their setting (#266)
	options.NamesOfFiles = settingsObj.NacpNamesFirst
	// the watcher has the folders open, which keeps Windows from renaming them (#266)
	if w := web.watcher.Load(); w != nil {
		options.ReleaseFolder = w.release
	}
	// the files of the inbox stay in it until they are chosen there
	options.Inbox, options.InboxFlat, options.InboxTarget = inbox.Folder, inbox.Flat, target
	// the files the last check found modified, for {MODIFIED} (#255)
	if options.UsesModified() {
		for path := range web.verifications().unsigned() {
			options.Modified = append(options.Modified, path)
		}
	}
	// without the names of the language chosen every file would be renamed back to the usual one
	switchDB, _ := web.state.get()
	if language := options.NameLanguage; language != "" && switchDB != nil && switchDB.Localized[language] == nil {
		web.noteLanguage(language)
		return options, errNamesNotLoaded
	}
	return options, nil
}

// organizeGroups is organizeFiles applying only the groups of the preview given (see
// process.GROUP_REVIEW), all of them when nil: the files of the others stay as they are (#250).
func (web *Web) organizeGroups(action string, paths []string, groups []string, dryRun bool) ([]process.Operation, error) {
	switchDB, localDB := web.state.get()
	if localDB == nil {
		return nil, errors.New("the library has not been scanned yet")
	}

	settingsObj := settings.ReadSettings(web.dataFolder)
	options, err := web.organizeOptions(settingsObj, inboxOf(settingsObj), inboxTarget(settingsObj))
	if err != nil && action != ORGANIZE_ACTION_CLEANUP {
		return nil, err
	}
	options.Groups = groups
	// the files that failed a check stay where they are when the run does not set them aside:
	// they are never organized with the others
	setAside := func(only []string) []process.Operation {
		if groups != nil && !slices.Contains(groups, process.GROUP_ASIDE) {
			web.setAsideFailed(settingsObj, localDB, only, true, &options)
			return nil
		}
		return web.setAsideFailed(settingsObj, localDB, only, dryRun, &options)
	}
	// a preview shows no progress: it would take over the one of a scan running meanwhile
	var progress db.ProgressUpdater = web
	if dryRun {
		progress = nil
	}

	switch action {
	case ORGANIZE_ACTION_ORGANIZE:
		aside := setAside(nil)
		// every library folder is one: an extra one is no game's own folder
		operations, err := process.OrganizeLibrary(settingsObj.Folder, scanFolders(settingsObj), localDB, switchDB, options, dryRun, progress)
		return append(aside, operations...), err
	case ORGANIZE_ACTION_NEW:
		roots := scanFolders(settingsObj)
		if paths == nil {
			paths = looseFiles(localDB, roots)
		}
		aside := setAside(paths)
		operations, err := process.OrganizeNewFiles(settingsObj.Folder, roots, paths, localDB, switchDB, options, dryRun, progress)
		return append(aside, operations...), err
	case ORGANIZE_ACTION_CLEANUP:
		// of two copies the compressed one stays, when it was checked and is sound
		return process.CleanupLibrary(web.discard, settingsObj.Folder, scanFolders(settingsObj), web.preferCompressed(localDB), options, dryRun, progress, web.cleanupRefusal), nil
	default:
		return nil, errors.New("unknown action")
	}
}

// organizeInbox moves files of the inbox to the library, or tells what it would do. replaces are the
// files of the library whose place they may take, by the clean path of each one (see
// inboxReplacements): only the ones the user was told of, when it moves them.
func (web *Web) organizeInbox(paths []string, replaces map[string][]string, dryRun bool) ([]process.Operation, error) {
	switchDB, localDB := web.state.get()
	if localDB == nil {
		return nil, errors.New("the library has not been scanned yet")
	}
	settingsObj := settings.ReadSettings(web.dataFolder)
	options, err := web.organizeOptions(settingsObj, inboxOf(settingsObj), inboxTarget(settingsObj))
	if err != nil {
		return nil, err
	}
	if options.Inbox == "" {
		return nil, errors.New("there is no inbox folder")
	}
	localDB, over := web.inboxLibrary(localDB, inboxOf(settingsObj))
	// the inbox has its own say in the names and the folders (#266)
	options.RenameFiles, options.CreateFolderPerGame = settingsObj.InboxOptions()
	var progress db.ProgressUpdater = web
	if dryRun {
		progress = nil
	}
	operations, err := process.OrganizeInbox(settingsObj.Folder, scanFolders(settingsObj), paths, localDB, switchDB, options, process.Replacing{Files: replaces, Discard: web.discardReplaced}, dryRun, progress)
	if !dryRun {
		web.keepOriginals(operations, over)
	}
	return operations, err
}

// runOrganizeAction organizes the files or deletes the old updates as a task. The caller holds
// the synchronization (startSync), so no scan moves files at the same time, and rescans after.
func (web *Web) runOrganizeAction(action string, trigger string) ([]process.Operation, error) {
	return web.runOrganizeFiles(action, nil, trigger)
}

// runOrganizeFiles is runOrganizeAction with the paths of the new files action.
func (web *Web) runOrganizeFiles(action string, paths []string, trigger string) (operations []process.Operation, err error) {
	return web.runOrganizeGroups(action, paths, nil, trigger)
}

// runOrganizeGroups is runOrganizeFiles applying only the groups of the preview given, all of
// them when nil (#250).
func (web *Web) runOrganizeGroups(action string, paths []string, groups []string, trigger string) ([]process.Operation, error) {
	return web.runOrganizing(action, trigger, func() ([]process.Operation, error) { return web.organizeGroups(action, paths, groups, false) })
}

// runOrganizing runs what moves or renames files as a task, and lets what knows the files by their
// path follow them.
func (web *Web) runOrganizing(action string, trigger string, run func() ([]process.Operation, error)) (operations []process.Operation, err error) {
	kind := tasklog.TASK_ORGANIZE
	if action == ORGANIZE_ACTION_CLEANUP {
		kind = tasklog.TASK_CLEANUP
	}
	// files are moved or deleted: no compression, conversion, pack or check may start
	// meanwhile, and none may be running
	if !web.organizing.CompareAndSwap(false, true) {
		return nil, errOrganizeBusy
	}
	defer func() {
		web.organizing.Store(false)
		web.watchReleased()
		// the files are free: the next task of the queue
		go web.runQueue()
	}()
	if web.compressionRunning() || web.measuring.Load() {
		return nil, errOrganizeBusy
	}
	// moving the files to another disk can take long: the computer stays awake meanwhile
	defer awake.Keep().Release()
	taskId := web.startTask(kind, trigger)
	var failure *tasklog.Note
	// ends however it ends: a panic on a strange file makes the task fail, instead of leaving it
	// running and the scan held for good
	defer func() {
		if recovered := recover(); recovered != nil {
			failure = web.crashed(kind, recovered)
			err = errors.New(failure.Detail)
		}
		web.finishTask(taskId, failure)
	}()
	operations, err = run()
	web.verifications().follow(operations)
	web.uncompressible().follow(operations)
	web.ignoredIssues().follow(operations)
	web.moves.record(operations)
	web.followKeptChoices(operations)
	// what it moved and renamed can be put back (see organizeundo.go)
	if action != ORGANIZE_ACTION_CLEANUP {
		if err := web.organizeRuns().add(action, operations); err != nil {
			web.sugarLogger.Warnf("Failed to keep what Organize moved, to undo it: %v", err)
		}
	}
	if err == nil {
		web.taskLog().SetResult(taskId, 0, web.noteOrganized(taskId, operations))
	} else {
		failure = &tasklog.Note{Text: tasklog.NOTE_ORGANIZE_FAILED, Detail: err.Error()}
	}
	return operations, err
}

// organizeNotesShown is how many files left out are told one by one in Tasks; the others are
// counted, and the preview of Organize lists them all.
const organizeNotesShown = 30

// noteOrganized tells in the task the files that could not be changed and the ones left as they
// are, each with why, and gives how many were changed.
func (web *Web) noteOrganized(taskId int64, operations []process.Operation) int {
	appSettings := settings.ReadSettings(web.dataFolder)
	lang := appSettings.Language
	if !i18n.IsSupportedLanguage(lang) {
		lang = i18n.DEFAULT_LANGUAGE
	}
	changed, told, untold := 0, 0, 0
	tell := func(text string, op process.Operation, why string) {
		if told == organizeNotesShown {
			untold++
			return
		}
		told++
		web.taskLog().Warn(taskId, text, displayPath(appSettings.Folder, op.From)+": "+i18n.Translate(lang, why))
	}
	for _, op := range operations {
		switch {
		case op.Error != "":
			tell(tasklog.NOTE_ORGANIZE_FILE_FAILED, op, op.Error)
		case op.Kind == process.OP_SKIP:
			tell(tasklog.NOTE_ORGANIZE_FILE_KEPT, op, op.Reason)
		case op.Kind == process.OP_MOVE && op.Reason != "":
			// renamed in its folder, as its name is taken where it would go
			changed++
			tell(tasklog.NOTE_ORGANIZE_FILE_RENAMED, op, op.Reason)
		case op.Kind != process.OP_CLEANUP:
			changed++
		}
	}
	if untold > 0 {
		web.taskLog().Warn(taskId, tasklog.NOTE_ORGANIZE_MORE, strconv.Itoa(untold))
	}
	return changed
}

// removeFilesAsTask deletes files of the library as a cleanup task, while no scan,
// compression, conversion, pack, check or copy can start, and gives what was deleted.
func (web *Web) removeFilesAsTask(files []db.ExtendedFileInfo, reasons []string) (deleted int, freed int64, err error) {
	return web.removeFilesAsTaskThen(files, reasons, nil)
}

// removeFilesAsTaskThen is removeFilesAsTask with something left to do once they are gone, before
// anything else may touch the files.
func (web *Web) removeFilesAsTaskThen(files []db.ExtendedFileInfo, reasons []string, then func(removed []process.Operation)) (deleted int, freed int64, err error) {
	if !web.organizing.CompareAndSwap(false, true) {
		return 0, 0, errOrganizeBusy
	}
	defer func() {
		web.organizing.Store(false)
		// the files are free: the next task of the queue
		go web.runQueue()
	}()
	if web.compressionRunning() || web.measuring.Load() {
		return 0, 0, errOrganizeBusy
	}
	if !web.holdScan() {
		return 0, 0, errRegionBusy
	}
	defer web.releaseScan("")
	taskId := web.startTask(tasklog.TASK_CLEANUP, tasklog.TRIGGER_MANUAL)
	var failure *tasklog.Note
	// ends however it ends, as Organize (see runOrganizeFiles)
	defer func() {
		if recovered := recover(); recovered != nil {
			failure = web.crashed(tasklog.TASK_CLEANUP, recovered)
			err = errors.New(failure.Detail)
		}
		web.finishTask(taskId, failure)
	}()
	// one file at a time, so the page can take each one off its list once it is gone
	web.removing.reset()
	removed := make([]process.Operation, 0, len(files))
	for i := range files {
		ops := process.RemoveFiles(files[i:i+1], reasons[i:i+1], false, web.discard)
		for _, op := range ops {
			if op.Error == "" {
				web.removing.add(op.From)
			}
		}
		removed = append(removed, ops...)
	}
	web.verifications().follow(removed)
	web.uncompressible().follow(removed)
	web.ignoredIssues().follow(removed)
	for i, op := range removed {
		if op.Error == "" {
			deleted++
			freed += files[i].Size
		} else if failure == nil {
			failure = &tasklog.Note{Text: tasklog.NOTE_ORGANIZE_FAILED, Detail: op.From + ": " + op.Error}
		}
	}
	web.taskLog().SetCompressResult(taskId, deleted, freed)
	if then != nil {
		then(removed)
	}
	return deleted, freed, nil
}

// removedSoFar are the files deleted by the cleanup running (or the last one), in order.
type removedSoFar struct {
	mutex sync.Mutex
	paths []string
}

func (r *removedSoFar) reset() {
	r.mutex.Lock()
	r.paths = nil
	r.mutex.Unlock()
}

func (r *removedSoFar) add(path string) {
	r.mutex.Lock()
	r.paths = append(r.paths, path)
	r.mutex.Unlock()
}

// since gives the files deleted after the first ones the page already knows of.
func (r *removedSoFar) since(known int) []string {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	if known < 0 || known > len(r.paths) {
		known = 0
	}
	return append([]string{}, r.paths[known:]...)
}

// errOrganizeBusy is returned while another task reads or writes the files of the library.
var errOrganizeBusy = errorString("Another task is working on the files of the library (organizing, a cleanup, a compression, combining games or a check): try again when it has finished.")

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func writeGlobalError(w http.ResponseWriter, status int, lang string, message string) {
	writeJSON(w, status, ErrorResponse{GlobalError: GlobalError{StrongMessage: i18n.Translate(lang, "Error!"), Message: i18n.Translate(lang, message)}, FieldErrors: []FieldError{}})
}

func (web *Web) HandleOrganize() {
	fsPatterns := []string{
		"resources/layout.html",
		"resources/pages/organize.html",
		"resources/partials/folderbrowser.html",
	}

	web.HandleValidated("/organize.html", OrganizeForm{}, func(r *http.Request) any {
		return OrganizePageData{
			GlobalPageData: web.globalPageData("organize"),
			NameLanguages:  i18n.SupportedLanguages[1:],
			Settings:       settings.ReadSettings(web.dataFolder),
			UndoRuns:       web.undoRows(),
			Unreadable:     web.unreadableCounts(),
			Inbox:          web.inboxPage(web.requestLanguage(r)),
		}
	}, func(value any, lang string) ErrorResponse {
		form := value.(*OrganizeForm)
		errorResponse := ErrorResponse{FieldErrors: []FieldError{}}

		options := form.toOptions(settings.ReadSettings(web.dataFolder).OrganizeOptions)
		if err := process.ValidateOptions(options); err != nil {
			field := "file_name_template"
			switch err.Error() {
			case process.ERROR_BASE_TEMPLATE:
				field = "base_file_name_template"
			case process.ERROR_UPDATE_TEMPLATE:
				field = "update_file_name_template"
			case process.ERROR_DLC_TEMPLATE:
				field = "dlc_file_name_template"
			default:
				if strings.Contains(err.Error(), "folder") {
					field = "folder_name_template"
				}
			}
			errorResponse.FieldErrors = append(errorResponse.FieldErrors, FieldError{Field: field, Message: i18n.Translate(lang, err.Error())})
		}

		for field, folder := range map[string]string{"dlc_folder": options.DlcFolder, "updates_folder": options.UpdatesFolder, "base_folder": options.BaseFolder, "mods_folder": options.ModsFolder} {
			if strings.Contains(folder, "..") {
				errorResponse.FieldErrors = append(errorResponse.FieldErrors, FieldError{Field: field, Message: i18n.Translate(lang, "Parent folder references (..) are not allowed")})
			}
		}

		return errorResponse
	}, func(value any, lang string) SuccessResponse {
		form := value.(*OrganizeForm)
		keptBefore := settings.ReadSettings(web.dataFolder).OrganizeOptions.KeepDuplicate
		if _, err := settings.TryUpdateSettings(web.dataFolder, func(appSettings *settings.AppSettings) {
			appSettings.OrganizeOptions = form.toOptions(appSettings.OrganizeOptions)
		}); err != nil {
			return notSaved(lang, err)
		}
		// the names of a language chosen now are downloaded, so the preview has them
		if language := settings.ReadSettings(web.dataFolder).OrganizeOptions.NameLanguage; language != "" {
			web.noteLanguage(language)
		}
		// the tune-up counts the changes of Organize with the new options
		web.invalidateDerived()
		// the scan decides which copy of a duplicate is kept
		if keep := settings.ReadSettings(web.dataFolder).OrganizeOptions.KeepDuplicate; keep != keptBefore {
			changing := web.duplicatesChanging(keep)
			web.Rescan(tasklog.TRIGGER_SETTINGS)
			return SuccessResponse{
				StrongMessage: i18n.Translate(lang, "Saved!"),
				Message:       i18n.Translatef(lang, "The library is scanned again: %v duplicates keep the other copy now.", changing),
			}
		}

		return SuccessResponse{
			StrongMessage: i18n.Translate(lang, "Saved!"),
			Message:       i18n.Translate(lang, "Use Preview to see what will change."),
		}
	}, web.embedFS, fsPatterns...)

	web.handleOrganizeActions()
	web.handleOrganizeUndo()
	web.handleInbox()
}

func (web *Web) handleOrganizeActions() {
	web.router.HandleFunc("/organize/preview", func(w http.ResponseWriter, r *http.Request) {
		operations, err := web.organize(r.FormValue("action"), true)
		if err != nil {
			writeGlobalError(w, http.StatusBadRequest, web.requestLanguage(r), err.Error())
			return
		}
		writeJSON(w, http.StatusOK, newOrganizeResponse(operations, true, settings.ReadSettings(web.dataFolder).Folder, web.requestLanguage(r)))
	}).Methods("POST")

	web.router.HandleFunc("/organize/run", func(w http.ResponseWriter, r *http.Request) {
		// never move files while the library is being scanned
		if !web.holdScan() {
			writeGlobalError(w, http.StatusConflict, web.requestLanguage(r), "A synchronization is running, try again when it has finished.")
			return
		}

		operations, err := web.runOrganizeGroups(r.FormValue("action"), nil, chosenGroups(r), tasklog.TRIGGER_MANUAL)
		if err != nil {
			web.releaseScan("")
			writeGlobalError(w, http.StatusBadRequest, web.requestLanguage(r), err.Error())
			return
		}

		// the cached library no longer matches the files on disk
		web.releaseScan(tasklog.TRIGGER_ORGANIZE)

		writeJSON(w, http.StatusOK, newOrganizeResponse(operations, false, settings.ReadSettings(web.dataFolder).Folder, web.requestLanguage(r)))
	}).Methods("POST")
}

// chosenGroups are the groups of the preview a run applies, as the page sends them ticked
// (#250): nil, for all of them, when it sends none.
func chosenGroups(r *http.Request) []string {
	_ = r.ParseForm()
	if _, sent := r.Form["groups"]; !sent {
		return nil
	}
	known := []string{process.GROUP_REVIEW, process.GROUP_ASIDE, process.GROUP_MOVE, process.GROUP_RENAME, process.GROUP_DELETE, process.GROUP_CLEANUP}
	groups := []string{}
	for _, group := range strings.Split(r.FormValue("groups"), ",") {
		if slices.Contains(known, group) && !slices.Contains(groups, group) {
			groups = append(groups, group)
		}
	}
	return groups
}

// failedFile is a file of the library a check found damaged, or with an NCA not signed by
// Nintendo, and why it goes to the quarantine.
type failedFile struct {
	Path   string
	Reason string
}

// failedFiles are the files of the library, or of only when given, that Organize sets aside as
// the options ask (#248): the ones whose last check, still valid as they did not change, found
// them damaged, and with SetAsideModified the ones with an NCA not signed by Nintendo. A file
// split in parts is its folder, moved whole; a file not checked is never one.
func (web *Web) failedFiles(localDB *db.LocalSwitchFilesDB, options settings.OrganizeOptions, only []string) []failedFile {
	if !options.SetAsideFailed || localDB == nil {
		return nil
	}
	store := web.verifications()
	damaged := store.damaged()
	unsigned := map[string][]string{}
	if options.SetAsideModified {
		unsigned = store.unsigned()
	}
	if len(damaged) == 0 && len(unsigned) == 0 {
		return nil
	}
	var wanted map[string]bool
	if only != nil {
		wanted = map[string]bool{}
		for _, path := range only {
			wanted[process.PathKey(path)] = true
		}
	}
	found := map[string]string{}
	// a file the user looked at and lets be (see ignoredissues.go) is organized with the others
	ignored := web.ignoredIssues()
	add := func(file db.ExtendedFileInfo) {
		path := filepath.Join(file.BaseFolder, file.FileName)
		whole := switchfs.WholeFile(path)
		if wanted != nil && !wanted[process.PathKey(path)] && !wanted[process.PathKey(whole)] {
			return
		}
		if _, ok := found[whole]; ok {
			return
		}
		for _, key := range []string{path, whole} {
			if _, ok := damaged[key]; ok {
				if ignored.has(key, ISSUE_DAMAGED) {
					return
				}
				found[whole] = QUARANTINE_FAILED
				return
			}
		}
		for _, key := range []string{path, whole} {
			if len(unsigned[key]) > 0 && !ignored.has(key, ISSUE_UNSIGNED) {
				found[whole] = QUARANTINE_MODIFIED
				return
			}
		}
	}
	for _, local := range localDB.TitlesMap {
		if local.BaseExist {
			add(local.File.ExtendedInfo)
		}
		for _, update := range local.Updates {
			add(update.ExtendedInfo)
		}
		for _, dlc := range local.Dlc {
			add(dlc.ExtendedInfo)
		}
	}
	for file := range localDB.Skipped {
		add(file)
	}
	result := make([]failedFile, 0, len(found))
	for path, reason := range found {
		result = append(result, failedFile{Path: path, Reason: reason})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result
}

// Why the preview and the task tell a file set aside.
const (
	NOTE_ASIDE_FAILED   = "A check found it damaged: it goes to the quarantine, where you can put it back or delete it."
	NOTE_ASIDE_MODIFIED = "It has files not signed by Nintendo: it goes to the quarantine, where you can put it back or delete it."
)

// setAsideFailed moves to the quarantine the files that failed a check, as the options ask, and
// leaves them out of the run (options.SetAside), also the ones that could not be moved: a file
// that failed is never organized with the others. With dryRun it only tells them.
func (web *Web) setAsideFailed(appSettings *settings.AppSettings, localDB *db.LocalSwitchFilesDB, only []string, dryRun bool,
	options *settings.OrganizeOptions) []process.Operation {
	failed := web.failedFiles(localDB, *options, only)
	operations := make([]process.Operation, 0, len(failed))
	for _, file := range failed {
		options.SetAside = append(options.SetAside, file.Path)
		// the parts of a split file, as the scan lists them
		if parts, err := switchfs.SplitParts(file.Path); err == nil {
			options.SetAside = append(options.SetAside, parts...)
		}
		note := NOTE_ASIDE_FAILED
		if file.Reason == QUARANTINE_MODIFIED {
			note = NOTE_ASIDE_MODIFIED
		}
		op := process.Operation{Kind: process.OP_ASIDE, From: file.Path, Reason: note}
		if !dryRun {
			if err := web.putInQuarantine(appSettings, file.Path, file.Reason); err != nil {
				op.Error = err.Error()
			}
		}
		operations = append(operations, op)
	}
	return operations
}
