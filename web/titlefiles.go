package web

import (
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The files of one game, renamed or deleted from its page (#266). Both know the files by the ID of
// the game in the library, never by a path of the request, and run as a task as Organize and the
// cleanups do: one at a time, never during a scan.

// ORGANIZE_ACTION_RENAME is the rename of one game among the runs Undo knows.
const ORGANIZE_ACTION_RENAME = "rename"

// what is deleted of a game, each with a box of its own
const (
	REMOVE_GAME    = "game"
	REMOVE_UPDATES = "updates"
	REMOVE_DLC     = "dlc"
	REMOVE_COPIES  = "copies"
)

// REMOVE_REASON is why the files go, in the operations of the task and the quarantine.
const REMOVE_REASON = "deleted from the page of its game"

var (
	errTitleGone     = errorString("The game is no longer in the library.")
	errRemoveStale   = errorString("The files of the game have changed: open its page again.")
	errRemoveNone    = errorString("Choose what to delete.")
	errRemoveForGood = errorString("The quarantine is off: tick that you know the files cannot be recovered.")
)

// titleInLibrary is a game of the library by its ID, with its key.
func (web *Web) titleInLibrary(id string) (string, *db.SwitchGameFiles) {
	key, err := db.TitleIDPrefix(id)
	_, localDB := web.state.get()
	if err != nil || localDB == nil {
		return "", nil
	}
	return key, localDB.TitlesMap[key]
}

// titleNamesDiffer tells whether the files of a game, or its folder, have other names than the ones
// Organize would write; by the library alone, without waking up a disk.
func (web *Web) titleNamesDiffer(id string) bool {
	key, local := web.titleInLibrary(id)
	if local == nil {
		return false
	}
	switchDB, localDB := web.state.get()
	settingsObj := settings.ReadSettings(web.dataFolder)
	inbox := namedInbox(settingsObj)
	options, err := web.organizeOptions(settingsObj, inbox, settingsObj.InboxTarget)
	if err != nil {
		return false
	}
	folders := configuredFolders(settingsObj)
	if inbox.Folder != "" && !inbox.Flat {
		folders = append(folders, inbox.Folder)
	}
	index := web.derived("titleIndex", func() any { return process.NewTitleIndex(folders, localDB, options) }).(*process.TitleIndex)
	return process.TitleNames(key, index, folders, localDB, switchDB, options).Changes()
}

// RenameRow is a file of the rename of a game, or its folder, by its name.
type RenameRow struct {
	From string `json:"from"`
	To   string `json:"to,omitempty"`
	// why it keeps its name
	Problem string `json:"problem,omitempty"`
}

// RenameResponse is what a rename changes, or changed.
type RenameResponse struct {
	Folder *RenameRow  `json:"folder,omitempty"`
	Files  []RenameRow `json:"files"`
	// how many got their name, or will
	Changes int `json:"changes"`
}

func newRenameResponse(rename process.TitleRename, lang string) RenameResponse {
	response := RenameResponse{Files: []RenameRow{}}
	if rename.Folder != "" {
		response.Folder = &RenameRow{From: filepath.Base(rename.Folder), To: filepath.Base(rename.NewFolder), Problem: i18n.Translate(lang, rename.FolderError)}
		if rename.FolderError == "" {
			response.Changes++
		}
	}
	for _, op := range rename.Operations {
		row := RenameRow{From: filepath.Base(op.From)}
		switch {
		case op.Error != "":
			row.Problem = i18n.Translate(lang, op.Error)
		case op.Kind == process.OP_SKIP:
			row.Problem = i18n.Translate(lang, op.Reason)
		case op.Kind == process.OP_MOVE && filepath.Base(op.From) != filepath.Base(op.To):
			row.To = filepath.Base(op.To)
			response.Changes++
		default:
			// moved with its folder, with the name it had
			continue
		}
		response.Files = append(response.Files, row)
	}
	return response
}

// renameTitle renames the files of a game, and its folder when it is asked; with dryRun it only
// tells what it would do.
func (web *Web) renameTitle(id string, folder bool, dryRun bool) (rename process.TitleRename, err error) {
	key, local := web.titleInLibrary(id)
	if local == nil {
		return rename, errTitleGone
	}
	switchDB, localDB := web.state.get()
	settingsObj := settings.ReadSettings(web.dataFolder)
	options, err := web.organizeOptions(settingsObj, inboxOf(settingsObj), inboxTarget(settingsObj))
	if err != nil {
		return rename, err
	}
	if dryRun {
		return process.RenameTitle(key, scanFolders(settingsObj), localDB, switchDB, options, folder, true)
	}
	_, err = web.runOrganizing(ORGANIZE_ACTION_RENAME, tasklog.TRIGGER_MANUAL, func() ([]process.Operation, error) {
		var err error
		rename, err = process.RenameTitle(key, scanFolders(settingsObj), localDB, switchDB, options, folder, false)
		operations := rename.Operations
		if rename.FolderError != "" {
			operations = append(operations, process.Operation{Kind: process.OP_MOVE, From: rename.Folder, To: rename.NewFolder, Error: rename.FolderError})
		}
		return operations, err
	})
	return rename, err
}

// RemovalGroup is a part of a game that can be deleted: its game, its updates, its DLC, or the
// other copies of them.
type RemovalGroup struct {
	Kind  string
	Size  int64
	files []db.ExtendedFileInfo
}

// Files is how many files it has.
func (g RemovalGroup) Files() int { return len(g.files) }

// TitleRemoval is what Delete offers of a game.
type TitleRemoval struct {
	Groups []RemovalGroup
	Files  int
	Size   int64
	// the files that stay: they hold another game too, or are in parts
	Shared int
	Split  int
	// what is deleted can be put back
	Quarantine bool
}

// titleRemoval are the files of a game that can be deleted, each once, in the group of the first
// thing it holds: a file with the game and its updates is the game's.
func (web *Web) titleRemoval(id string) TitleRemoval {
	removal := TitleRemoval{Quarantine: quarantineOn(settings.ReadSettings(web.dataFolder).Quarantine)}
	_, local := web.titleInLibrary(id)
	if local == nil {
		return removal
	}
	path := func(file db.ExtendedFileInfo) string { return filepath.Join(file.BaseFolder, file.FileName) }
	shared := web.sharedFiles()
	seen := map[string]bool{}
	group := func(kind string, files []db.ExtendedFileInfo) {
		found := RemovalGroup{Kind: kind}
		for _, file := range files {
			switch {
			case seen[path(file)]:
				continue
			case shared[path(file)]:
				removal.Shared++
			case file.IsDir || local.IsSplit:
				removal.Split++
			default:
				found.files = append(found.files, file)
				found.Size += file.Size
			}
			seen[path(file)] = true
		}
		if len(found.files) > 0 {
			removal.Groups = append(removal.Groups, found)
			removal.Files += len(found.files)
			removal.Size += found.Size
		}
	}
	if local.BaseExist {
		group(REMOVE_GAME, []db.ExtendedFileInfo{local.File.ExtendedInfo})
	}
	group(REMOVE_UPDATES, process.TitleFiles(&db.SwitchGameFiles{Updates: local.Updates}))
	group(REMOVE_DLC, process.TitleFiles(&db.SwitchGameFiles{Dlc: local.Dlc}))
	// a copy left behind would be the game again after the next scan
	copies := []db.ExtendedFileInfo{}
	index := web.copiesOfFiles()
	for kept := range seen {
		if !shared[kept] {
			copies = append(copies, index[kept]...)
		}
	}
	sort.Slice(copies, func(i, j int) bool { return path(copies[i]) < path(copies[j]) })
	group(REMOVE_COPIES, copies)
	return removal
}

// sharedFiles are the files of the library that hold several games.
func (web *Web) sharedFiles() map[string]bool {
	return web.derived("sharedFiles", func() any {
		shared, owner := map[string]bool{}, map[string]string{}
		_, localDB := web.state.get()
		if localDB == nil {
			return shared
		}
		for key, title := range localDB.TitlesMap {
			for _, file := range process.TitleFiles(title) {
				path := filepath.Join(file.BaseFolder, file.FileName)
				if other, ok := owner[path]; ok && other != key {
					shared[path] = true
				}
				owner[path] = key
			}
		}
		return shared
	}).(map[string]bool)
}

// copiesOfFiles are the files the library leaves out as another one stands for them (a duplicate,
// an older version, another format), by the path of that one.
func (web *Web) copiesOfFiles() map[string][]db.ExtendedFileInfo {
	return web.derived("copiesOfFiles", func() any {
		copies := map[string][]db.ExtendedFileInfo{}
		if _, localDB := web.state.get(); localDB != nil {
			for file, skipped := range localDB.Skipped {
				if kept := db.KeptBy(skipped.ReasonText); kept != "" {
					copies[filepath.Clean(kept)] = append(copies[filepath.Clean(kept)], file)
				}
			}
		}
		return copies
	}).(map[string][]db.ExtendedFileInfo)
}

// removeTitle deletes what is chosen of a game, to the quarantine when it is on, and the folders
// it leaves empty.
func (web *Web) removeTitle(id string, kinds []string, shown int, forGood bool) (deleted int, freed int64, err error) {
	removal := web.titleRemoval(id)
	if len(removal.Groups) == 0 {
		return 0, 0, errTitleGone
	}
	chosen := map[string]bool{}
	for _, kind := range kinds {
		chosen[kind] = true
	}
	files := []db.ExtendedFileInfo{}
	for _, group := range removal.Groups {
		if chosen[group.Kind] {
			files = append(files, group.files...)
		}
	}
	if len(files) == 0 {
		return 0, 0, errRemoveNone
	}
	if len(files) != shown {
		return 0, 0, errRemoveStale
	}
	if !removal.Quarantine && !forGood {
		return 0, 0, errRemoveForGood
	}
	reasons := make([]string, len(files))
	for i := range reasons {
		reasons[i] = REMOVE_REASON
	}
	return web.removeFilesAsTaskThen(files, reasons, func(removed []process.Operation) {
		settingsObj := settings.ReadSettings(web.dataFolder)
		paths := []string{}
		for _, op := range removed {
			if op.Kind == process.OP_DELETE && op.Error == "" {
				paths = append(paths, op.From)
			}
		}
		process.DeleteEmptied(paths, append(scanFolders(settingsObj), settingsObj.InboxTarget))
	})
}

func (web *Web) handleTitleFiles() {
	titleId := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		id := strings.ToUpper(strings.TrimSpace(r.FormValue("id")))
		if !titleIdPattern.MatchString(id) {
			writeGlobalError(w, http.StatusBadRequest, web.requestLanguage(r), "Invalid Title ID (16 hexadecimal characters)")
			return "", false
		}
		return id, true
	}
	refuse := func(w http.ResponseWriter, r *http.Request, err error) {
		status := http.StatusBadRequest
		switch err {
		case errRegionBusy, errOrganizeBusy, errRemoveStale, errTitleGone:
			status = http.StatusConflict
		}
		writeGlobalError(w, status, web.requestLanguage(r), err.Error())
	}
	web.router.HandleFunc("/title/rename/preview", func(w http.ResponseWriter, r *http.Request) {
		id, ok := titleId(w, r)
		if !ok {
			return
		}
		rename, err := web.renameTitle(id, true, true)
		if err != nil {
			refuse(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, newRenameResponse(rename, web.requestLanguage(r)))
	}).Methods("POST")
	web.router.HandleFunc("/title/rename", func(w http.ResponseWriter, r *http.Request) {
		id, ok := titleId(w, r)
		if !ok {
			return
		}
		// never while the library is being scanned
		if !web.holdScan() {
			refuse(w, r, errRegionBusy)
			return
		}
		rename, err := web.renameTitle(id, r.FormValue("folder") == "true", false)
		if err != nil {
			web.releaseScan("")
			refuse(w, r, err)
			return
		}
		web.releaseScan(tasklog.TRIGGER_ORGANIZE)
		writeJSON(w, http.StatusOK, newRenameResponse(rename, web.requestLanguage(r)))
	}).Methods("POST")
	web.router.HandleFunc("/title/delete", func(w http.ResponseWriter, r *http.Request) {
		id, ok := titleId(w, r)
		if !ok {
			return
		}
		shown, _ := strconv.Atoi(r.FormValue("files"))
		deleted, freed, err := web.removeTitle(id, strings.Split(r.FormValue("kinds"), ","), shown, r.FormValue("forever") == "true")
		if err != nil {
			refuse(w, r, err)
			return
		}
		web.sugarLogger.Infof("[%s deleted from its page: %d files, %d bytes]", id, deleted, freed)
		web.Rescan(tasklog.TRIGGER_ORGANIZE)
		writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "failed": shown - deleted, "freed": freed})
	}).Methods("POST")
}
