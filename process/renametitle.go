package process

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// Renaming the files of one game from its page (#266): the names Organize would write, also with
// its own renaming off, and the one of the folder the game has for itself. Nothing changes its
// place: each file stays in its folder, and the folder where it is.

// TitleRename is what a rename of a game changes: its files, as the operations of Organize, and
// its folder, "" when it keeps its name.
type TitleRename struct {
	Folder    string
	NewFolder string
	// why the folder kept its name, when it was to change
	FolderError string
	// the files, by where they are once the folder has its new name
	Operations []Operation
}

// Changes tells whether the rename has anything to do.
func (r TitleRename) Changes() bool {
	if r.Folder != "" {
		return true
	}
	for _, op := range r.Operations {
		if op.Kind == OP_MOVE {
			return true
		}
	}
	return false
}

var errTitleGone = errors.New("the game is no longer in the library")

var errFolderNameTaken = errors.New("another folder has that name already")

// TitleIndex is what a rename of a game needs to know of the rest of the library: the folder each
// game has for itself, the files of several games, and whose each file is. It is made once for a
// library and its options, as the page of every game asks for it.
type TitleIndex struct {
	folders     map[string]string
	collections map[string][]string
	paths       []ownedPath
}

type ownedPath struct{ path, key string }

// NewTitleIndex reads the library, and never the disk.
func NewTitleIndex(roots []string, localDB *db.LocalSwitchFilesDB, options settings.OrganizeOptions) *TitleIndex {
	index := &TitleIndex{collections: multiGameFiles(localDB)}
	index.folders = gameFolders(newOrganizer("", roots, nil, localDB, nil, options, true).roots, localDB, options, nil)
	for key, local := range localDB.TitlesMap {
		for _, path := range titlePaths(local) {
			index.paths = append(index.paths, ownedPath{pathKey(path), key})
		}
	}
	return index
}

// ownFolder tells whether no other game has a file anywhere in the folder of a game.
func (i *TitleIndex) ownFolder(folder string, key string) bool {
	folder = pathKey(folder) + string(filepath.Separator)
	for _, file := range i.paths {
		if file.key != key && strings.HasPrefix(file.path, folder) {
			return false
		}
	}
	return true
}

// TitleNames tells what a rename of a game would change by the names alone, without looking at the
// disk: its page asks it each time it is shown, and the disk may be asleep.
func TitleNames(key string, index *TitleIndex, roots []string, localDB *db.LocalSwitchFilesDB, titlesDB *db.SwitchTitlesDB, options settings.OrganizeOptions) TitleRename {
	rename, _ := renameTitle(key, index, roots, localDB, titlesDB, options, true, true, true)
	return rename
}

// RenameTitle gives the files of a game the names Organize would write, and its folder its own
// when folder is asked. A file of several games keeps its name, as it is no game's.
func RenameTitle(key string, roots []string, localDB *db.LocalSwitchFilesDB, titlesDB *db.SwitchTitlesDB, options settings.OrganizeOptions, folder bool, dryRun bool) (TitleRename, error) {
	if localDB == nil {
		return TitleRename{}, errTitleGone
	}
	return renameTitle(key, NewTitleIndex(roots, localDB, options), roots, localDB, titlesDB, options, folder, dryRun, false)
}

func renameTitle(key string, index *TitleIndex, roots []string, localDB *db.LocalSwitchFilesDB, titlesDB *db.SwitchTitlesDB, options settings.OrganizeOptions,
	folder bool, dryRun bool, namesOnly bool) (TitleRename, error) {
	rename := TitleRename{}
	options.RenameFiles = true
	if err := ValidateOptions(options); err != nil {
		return rename, err
	}
	if localDB == nil || localDB.TitlesMap[key] == nil {
		return rename, errTitleGone
	}
	local := localDB.TitlesMap[key]
	base := ""
	if len(roots) > 0 {
		base = roots[0]
	}
	paths := titlePaths(local)
	o := newOrganizer(base, roots, paths, localDB, titlesDB, options, dryRun)
	o.inPlace, o.ops.namesOnly, o.collections = true, namesOnly, index.collections
	for _, path := range paths {
		// a file of the inbox gets its name as it leaves it
		if o.inInbox(path) {
			delete(o.ops.only, pathKey(path))
		}
	}
	if !options.LeaveExtraFiles && !namesOnly {
		o.ops.extras = newGameExtras(append([]string{base}, o.roots...), localDB)
	}
	var title *db.SwitchTitle
	if titlesDB != nil {
		title = titlesDB.TitlesMap[key]
	}
	data := titleTemplateData(title, local, o.titleName(key, title, local))
	if folder {
		rename.Folder, rename.NewFolder = o.renamedFolder(key, index, data)
	}
	o.moveTitle(key, title, local, data)
	rename.Operations = o.ops.operations
	if rename.Folder == "" || namesOnly {
		return rename, nil
	}
	if err := o.ops.renameFolder(rename.Folder, rename.NewFolder); err != nil {
		rename.FolderError = err.Error()
	} else if !dryRun {
		rename.Operations = movedWithFolder(rename.Operations, rename.Folder, rename.NewFolder)
	}
	return rename, nil
}

// TitleFiles are the files of a game, each once: the game, its updates and its DLC, in that order.
func TitleFiles(local *db.SwitchGameFiles) []db.ExtendedFileInfo {
	files := []db.ExtendedFileInfo{}
	seen := map[string]bool{}
	add := func(file db.ExtendedFileInfo) {
		if path := filepath.Join(file.BaseFolder, file.FileName); !seen[path] {
			seen[path] = true
			files = append(files, file)
		}
	}
	if local.BaseExist {
		add(local.File.ExtendedInfo)
	}
	for _, version := range sortedIntKeys(local.Updates) {
		add(local.Updates[version].ExtendedInfo)
	}
	for _, id := range sortedKeys(local.Dlc) {
		add(local.Dlc[id].ExtendedInfo)
	}
	return files
}

func titlePaths(local *db.SwitchGameFiles) []string {
	paths := []string{}
	for _, file := range TitleFiles(local) {
		paths = append(paths, filepath.Join(file.BaseFolder, file.FileName))
	}
	return paths
}

// renamedFolder is the folder a game has for itself and the name Organize would give it, where it
// is; nothing when it has none, or Organize would leave it: without a folder per game, or keeping
// the folders of the games. A folder with a folder of the library or another game anywhere in it is
// no game's own.
func (o *libraryOrganizer) renamedFolder(key string, index *TitleIndex, templateData map[string]string) (string, string) {
	if !o.options.CreateFolderPerGame || o.options.KeepGameFolders || o.localDB.TitlesMap[key].IsSplit {
		return "", ""
	}
	folder := index.folders[key]
	if folder == "" || o.inInbox(folder) {
		return "", ""
	}
	inLibrary := false
	for _, root := range o.roots {
		if root != "" && InsideFolder(root, folder) {
			return "", ""
		}
		inLibrary = inLibrary || (root != "" && InsideFolder(folder, root))
	}
	if !inLibrary || !index.ownFolder(folder, key) {
		return "", ""
	}
	renamed := filepath.Join(filepath.Dir(folder), getFolderName(o.options, templateData))
	if renamed == folder || filepath.Dir(renamed) != filepath.Dir(folder) || (o.ops.excluded != nil && o.ops.excluded(renamed)) {
		return "", ""
	}
	return folder, renamed
}

// renameFolder gives a folder another name where it is, with all it has; never over another one.
func (f *fileOperations) renameFolder(from string, to string) error {
	fromInfo, err := os.Stat(from)
	if err != nil {
		return err
	}
	if toInfo, err := os.Lstat(to); err == nil {
		// only its case changes, where the disk takes names in any case
		if !os.SameFile(fromInfo, toInfo) {
			return errFolderNameTaken
		}
		if f.dryRun {
			return nil
		}
		return renameCase(from, to)
	}
	if f.dryRun {
		return nil
	}
	err = renameNoReplace(from, to)
	if errors.Is(err, os.ErrExist) {
		return errFolderNameTaken
	}
	return err
}

// movedWithFolder tells the files renamed by where they are in the folder renamed since, and every
// other file of it as moved with it: what follows the files of the library, and Undo, know a file
// by its path.
func movedWithFolder(operations []Operation, folder string, renamed string) []Operation {
	inNew := func(path string) string {
		if !InsideFolder(path, folder) {
			return path
		}
		rel, err := filepath.Rel(folder, path)
		if err != nil || strings.HasPrefix(rel, "..") {
			return path
		}
		return filepath.Join(renamed, rel)
	}
	told := map[string]bool{}
	moved := []Operation{}
	for _, op := range operations {
		if op.Kind == OP_MOVE && op.Error == "" {
			op.To = inNew(op.To)
			told[op.To] = true
		}
		moved = append(moved, op)
	}
	// the same folder with another case has nothing to undo by its files
	caseOnly := samePath(folder, renamed)
	filepath.WalkDir(renamed, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if !caseOnly {
				moved = append(moved, Operation{Kind: OP_MKDIR, To: path})
			}
			return nil
		}
		if rel, err := filepath.Rel(renamed, path); err == nil && entry.Type().IsRegular() && !told[path] {
			moved = append(moved, Operation{Kind: OP_MOVE, From: filepath.Join(folder, rel), To: path})
		}
		return nil
	})
	return moved
}

// DeleteEmptied deletes the folders that files deleted left empty, and the ones above left so by
// them; never a folder of the library (roots).
func DeleteEmptied(paths []string, roots []string) {
	for _, root := range roots {
		if root == "" {
			continue
		}
		ops := newFileOperations(false)
		ops.vacated = map[string]bool{}
		for _, path := range paths {
			if InsideFolder(path, root) {
				ops.vacated[filepath.Dir(path)] = true
			}
		}
		ops.deleteEmptyFolders(root, roots, nil)
	}
}
