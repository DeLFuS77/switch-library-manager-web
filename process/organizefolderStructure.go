package process

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"go.uber.org/zap"
	"robpike.io/nihongo"
)

// Organizing logic based on https://github.com/trembon/switch-library-manager

// signsLeftOut are the signs no file name takes.
const signsLeftOut = `/\?%*:;=|"<>`

var (
	folderIllegalCharsRegex = regexp.MustCompile("[" + regexp.QuoteMeta(signsLeftOut) + "]")
	nonAscii                = regexp.MustCompile("[a-zA-Z0-9áéíóú@#%&',.\\s-\\[\\]\\(\\)\\+]")
	cjk                     = regexp.MustCompile("[⽰-⾡぀-ヿ㐀-䶿一-鿿豈-﫿ｦ-ﾟ\\p{Katakana}\\p{Hiragana}\\p{Hangul}]")
	whitespace              = regexp.MustCompile(`\s+`)
)

const (
	OP_MKDIR   = "mkdir"
	OP_MOVE    = "move"
	OP_DELETE  = "delete"
	OP_SKIP    = "skip"
	OP_CLEANUP = "cleanup"
	// a file set aside in the quarantine as a check found it damaged (#248)
	OP_ASIDE = "aside"
)

// The groups of the changes of a run, as the preview shows them: a run can apply only some of
// them, leaving the files of the others as they are (#250). The folders are made with the moves
// that need them, so they have no group of their own.
const (
	GROUP_REVIEW  = "review"
	GROUP_ASIDE   = "aside"
	GROUP_MOVE    = "move"
	GROUP_RENAME  = "rename"
	GROUP_DELETE  = "delete"
	GROUP_CLEANUP = "cleanup"
)

// Operation is a single file system change, planned (dry run) or performed.
type Operation struct {
	Kind   string
	From   string
	To     string
	Reason string
	Error  string
}

// fileOperations performs file system changes, or only records them in dry run mode.
// It refuses changes that could lose data, like overwriting an existing file.
type fileOperations struct {
	// the inbox: a file of it goes to the library or stays as it is, never renamed in it
	inbox  Inbox
	dryRun bool
	// a dry run told by the names alone, without looking at the disk (see TitleNames)
	namesOnly      bool
	operations     []Operation
	plannedDirs    map[string]bool
	plannedTargets map[string]string
	// the destinations of the run, by pathKey: the files that arrive in a folder
	arrived map[string]bool
	// files already moved, by their old path: a file with several contents is listed once
	// for each of them
	movedFrom map[string]string
	// the folders files were moved or deleted from: the only ones the run can leave empty
	vacated map[string]bool
	// with a list, the only files that move (see pathKey): the others stay as they are, and
	// nothing is told of them
	only map[string]bool
	// the files set aside in the quarantine as they failed a check (see pathKey): they stay out
	aside map[string]bool
	// the groups the run applies (see GROUP_REVIEW), nil for all of them
	groups map[string]bool
	logger *zap.SugaredLogger
	// how a file to delete goes
	discard Discard
	// the files that go as another one takes their name (see Replacing)
	replacing Replacing
	// tells a folder the scan leaves out (see excludedFolders), or nil
	excluded func(dir string) bool
	// finds the files that go with a game moved (see gameExtras), or nil when they stay
	extras *gameExtras
	// told how the copy of a file to another disk goes (see moveFileTelling), or nil
	copying func(from string, written int64, total int64)
	// lets go of a folder about to change its name (see settings.OrganizeOptions.ReleaseFolder)
	release func(folder string)
}

// pathKey is a path as the list of files to move keeps it: in any case where the disk takes
// names in any case.
func pathKey(path string) string {
	path = filepath.Clean(path)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(path)
	}
	return path
}

// PathKey is a path as Organize compares paths: in any case where the disk takes names in
// any case.
func PathKey(path string) string {
	return pathKey(path)
}

// leftOut tells a file the list of files to move does not have.
func (f *fileOperations) leftOut(path string) bool {
	if f.aside[pathKey(path)] {
		return true
	}
	return f.only != nil && !f.only[pathKey(path)]
}

// applies tells whether the run makes the changes of a group.
func (f *fileOperations) applies(group string) bool {
	return f.groups == nil || f.groups[group]
}

// chooseGroups keeps the groups a run applies; nil for all of them.
func (f *fileOperations) chooseGroups(groups []string) {
	if groups == nil {
		return
	}
	f.groups = map[string]bool{}
	for _, group := range groups {
		f.groups[group] = true
	}
}

// titleIdInName finds the title ID of a file name, as the preview reads it.
var titleIdInName = regexp.MustCompile(`\[([0-9A-Fa-f]{16})\]`)

// MoveGroup is the group of the preview a move goes in: a look when its title ID changes, a
// rename when it stays in its folder, else a move (as operationKind of the page).
func MoveGroup(from string, to string) string {
	fromId, toId := titleIdInName.FindStringSubmatch(filepath.Base(from)), titleIdInName.FindStringSubmatch(filepath.Base(to))
	if fromId != nil && toId != nil && !strings.EqualFold(fromId[1], toId[1]) {
		return GROUP_REVIEW
	}
	if filepath.Dir(from) == filepath.Dir(to) {
		return GROUP_RENAME
	}
	return GROUP_MOVE
}

func newFileOperations(dryRun bool) *fileOperations {
	return &fileOperations{dryRun: dryRun, plannedDirs: map[string]bool{}, plannedTargets: map[string]string{}, arrived: map[string]bool{}, movedFrom: map[string]string{}, logger: zap.S(), discard: removeFile, release: func(string) {}}
}

// plan books the destination to of the file from.
func (f *fileOperations) plan(to string, from string) {
	f.plannedTargets[to] = from
	f.arrived[pathKey(to)] = true
}

// Discard takes a file the library no longer wants off its folders: deleted, or kept aside for
// a while by the web interface (its quarantine). The reason is why it goes.
type Discard func(path string, reason string) error

func removeFile(path string, _ string) error {
	return os.Remove(path)
}

func (f *fileOperations) record(op Operation, err error) {
	if err != nil {
		op.Error = err.Error()
		f.logger.Errorf("%v %v -> %v failed: %v", op.Kind, op.From, op.To, err)
	} else if !f.dryRun {
		f.logger.Infof("%v %v -> %v", op.Kind, op.From, op.To)
		if (op.Kind == OP_MOVE || op.Kind == OP_DELETE) && op.From != "" {
			if f.vacated == nil {
				f.vacated = map[string]bool{}
			}
			f.vacated[filepath.Dir(op.From)] = true
		}
	}
	f.operations = append(f.operations, op)
}

func (f *fileOperations) dirExists(dir string) bool {
	if f.plannedDirs[dir] {
		return true
	}
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

func (f *fileOperations) mkdir(dir string) error {
	dir = filepath.Clean(dir)
	if f.dirExists(dir) {
		return nil
	}
	var err error
	op := Operation{Kind: OP_MKDIR, To: dir}
	// From is the first of the folders made for it, when its parents were missing too: an undo of
	// the run deletes only the folders it made (see MadeFolders). A preview tells the same.
	if top := topMissingFolder(dir, f.plannedDirs); top != dir {
		op.From = top
	}
	if !f.dryRun {
		err = os.MkdirAll(dir, os.ModePerm)
	}
	f.plannedDirs[dir] = true
	f.record(op, err)
	return err
}

func samePath(a, b string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// REASON_SPLIT explains a part of a split file left where it is.
const REASON_SPLIT = "split files are not organized"

// REASON_EMPTY_FOLDER is why a folder the run left empty is deleted.
const REASON_EMPTY_FOLDER = "empty folder"

// REASON_EXCLUDED_FOLDER explains a file left where it is, as its folder would be one the scan
// leaves out.
const REASON_EXCLUDED_FOLDER = "Its folder would be one of the folders to skip when scanning, and the game would leave the library, so it is left where it is."

// isSplitPart tells the parts of a split file ("00", "01"...): the first one stands for the
// whole file in the library, and moving or deleting it alone would leave the others behind.
func isSplitPart(name string) bool {
	if len(name) < 2 {
		return false
	}
	_, err := strconv.Atoi(name[len(name)-2:])
	return err == nil
}

func (f *fileOperations) move(from string, to string) error {
	from, to = filepath.Clean(from), filepath.Clean(to)
	if f.leftOut(from) {
		// its other contents must not move it either
		f.movedFrom[from] = from
		return nil
	}
	if from != to && isSplitPart(filepath.Base(from)) {
		if _, moved := f.movedFrom[from]; !moved {
			f.movedFrom[from] = from
			f.skip(from, REASON_SPLIT)
		}
		return nil
	}
	if _, moved := f.movedFrom[from]; moved {
		// moved already with another of its contents, or in place with it
		return nil
	}
	if from == to {
		// in place: its other contents must not move it to their own names
		f.movedFrom[from] = to
		return nil
	}
	if f.excluded != nil && !f.namesOnly && f.excluded(filepath.Dir(to)) {
		f.movedFrom[from] = from
		f.skip(from, REASON_EXCLUDED_FOLDER)
		return nil
	}
	if !f.applies(MoveGroup(from, to)) {
		// its group is left out of this run: it stays as it is, nor do its other contents move it
		f.movedFrom[from] = from
		return nil
	}
	if f.namesOnly {
		f.movedFrom[from] = to
		f.record(Operation{Kind: OP_MOVE, From: from, To: to}, nil)
		return nil
	}

	err := func() error {
		fromInfo, err := os.Stat(from)
		if err != nil {
			return fmt.Errorf("source not found, rescan the library: %w", err)
		}
		for target, source := range f.plannedTargets {
			if samePath(target, to) && source != from {
				return errors.New("another file is moved to the same destination")
			}
		}
		// renaming only the case of a file on a case-insensitive file system is fine
		caseOnly, replaced := false, ""
		if toInfo, err := os.Stat(to); err == nil {
			if !os.SameFile(fromInfo, toInfo) {
				if replaced = f.replacing.at(from, to); replaced == "" {
					return takenAtDestination(fromInfo, toInfo)
				}
			} else {
				caseOnly = true
			}
		}
		if err := f.mkdir(filepath.Dir(to)); err != nil {
			return err
		}
		f.plan(to, from)
		// it goes before the other one has its name: what follows the files by their path looks at
		// them in this order
		gone := Operation{Kind: OP_DELETE, From: replaced, Reason: "duplicate file (" + from + ")"}
		if f.dryRun {
			if replaced != "" {
				f.record(gone, nil)
			}
			f.movedFrom[from] = to
			return nil
		}
		moveTo := func(from string, to string) error {
			var progress CopyProgress
			if f.copying != nil {
				progress = func(written int64, total int64) { f.copying(from, written, total) }
			}
			if replaced != "" {
				return replaceFile(from, to, progress, func() error {
					if err := f.replacing.Discard(replaced, gone.Reason); err != nil {
						return fmt.Errorf("the file with its name could not be taken off the library, nothing was moved: %w", err)
					}
					f.record(gone, nil)
					return nil
				})
			}
			return moveFileTelling(from, to, progress)
		}
		if caseOnly {
			// the same file with another case: on a file system that does not tell cases apart
			// (Windows, macOS, a share of a NAS) a rename leaves its folders as they were, so the
			// folders whose name only changes its case are renamed first, or the change would be
			// found again on every run (#179)
			moved, err := f.renameFolderCase(from, to)
			if err != nil {
				return err
			}
			moveTo = func(_ string, to string) error {
				if moved == to {
					return nil
				}
				return renameCase(moved, to)
			}
		}
		if err := moveTo(from, to); err != nil {
			// a file that came at the destination since it was looked at is never written over
			if toInfo, statErr := os.Stat(to); errors.Is(err, os.ErrExist) && statErr == nil {
				return takenAtDestination(fromInfo, toInfo)
			}
			return err
		}
		f.movedFrom[from] = to
		return nil
	}()

	// the name is taken where it would go: it stays in its folder, with its new name if it can
	// have it there (Space and the cleanup of duplicates take care of a copy of the same size)
	if errors.Is(err, errDuplicateAtDestination) {
		f.renameInPlace(from, to, REASON_RENAMED_DUPLICATE, REASON_DUPLICATE_AT_DESTINATION)
		return nil
	}
	if errors.Is(err, errNameTakenAtDestination) {
		f.renameInPlace(from, to, REASON_RENAMED_NAME_TAKEN, REASON_NAME_TAKEN_AT_DESTINATION)
		return nil
	}
	f.record(Operation{Kind: OP_MOVE, From: from, To: to}, err)
	if err == nil && f.extras != nil {
		f.moveExtras(from, to)
	}
	return err
}

// renameFolderCase gives the folders of the path have the case they have in want, where a
// folder is the same one with another case, and tells where the file is then. Only the folders
// whose name differs in its case alone are renamed, from the top down; a path whose folders differ
// otherwise is left as it is.
func (f *fileOperations) renameFolderCase(have string, want string) (string, error) {
	sep := string(filepath.Separator)
	haveDir, wantDir := filepath.Dir(have), filepath.Dir(want)
	if haveDir == wantDir {
		return have, nil
	}
	hp, wp := strings.Split(haveDir, sep), strings.Split(wantDir, sep)
	if len(hp) != len(wp) {
		return have, nil
	}
	for i := range hp {
		if hp[i] != wp[i] && !strings.EqualFold(hp[i], wp[i]) {
			return have, nil
		}
	}
	for i := 1; i < len(hp); i++ {
		if hp[i] == wp[i] {
			continue
		}
		// the folders above have their new case already
		oldPath := strings.Join(append(append([]string{}, wp[:i]...), hp[i]), sep)
		newPath := strings.Join(wp[:i+1], sep)
		f.release(oldPath)
		if err := renameCase(oldPath, newPath); err != nil {
			return have, err
		}
	}
	return filepath.Join(wantDir, filepath.Base(have)), nil
}

// renameInPlace gives a file that cannot go to its destination, as its name is taken there, its
// new name in its own folder, telling why with renamed. It is left as it is, with kept, when
// its name does not change or the new one is taken in its folder too.
func (f *fileOperations) renameInPlace(from string, to string, renamed string, kept string) {
	if !f.applies(GROUP_REVIEW) {
		// a change with a reason needs a look, a group left out of this run
		f.movedFrom[from] = from
		return
	}
	if f.inbox.HasFile(from) {
		f.movedFrom[from] = from
		f.skip(from, kept)
		return
	}
	inPlace := filepath.Join(filepath.Dir(from), filepath.Base(to))
	err := func() error {
		if inPlace == from {
			return errNameTakenInPlace
		}
		fromInfo, err := os.Stat(from)
		if err != nil {
			return err
		}
		for target, source := range f.plannedTargets {
			if samePath(target, inPlace) && source != from {
				return errNameTakenInPlace
			}
		}
		// only its case changes on a case-insensitive file system: it is the same file
		renameTo := renameNoReplace
		if inPlaceInfo, err := os.Stat(inPlace); err == nil {
			if !os.SameFile(fromInfo, inPlaceInfo) {
				return errNameTakenInPlace
			}
			renameTo = renameCase
		}
		f.plan(inPlace, from)
		if !f.dryRun {
			// a file that came with the name since it was looked at is never written over
			if err := renameTo(from, inPlace); err != nil {
				return err
			}
		}
		f.movedFrom[from] = inPlace
		return nil
	}()
	if err != nil {
		f.movedFrom[from] = from
		f.skip(from, kept)
		return
	}
	f.record(Operation{Kind: OP_MOVE, From: from, To: inPlace, Reason: renamed}, nil)
	if f.extras != nil {
		f.moveExtras(from, inPlace)
	}
}

// takenAtDestination is why a file cannot go where another file has its name: a copy of the
// same size, or another file of the same game.
func takenAtDestination(fromInfo os.FileInfo, toInfo os.FileInfo) error {
	if toInfo.Size() == fromInfo.Size() {
		return errDuplicateAtDestination
	}
	return errNameTakenAtDestination
}

var (
	// errDuplicateAtDestination is a move to a file of the same size: a copy of the same game
	errDuplicateAtDestination = errors.New("a copy is already at the destination")
	// errNameTakenAtDestination is a move to a file of another size with the same name: another
	// file of the same game and version
	errNameTakenAtDestination = errors.New("another file with the same name is already at the destination")
	errNameTakenInPlace       = errors.New("the new name is taken in its folder too")
)

// the files that stay in their folder because their name is taken where they would go, renamed
// there or left as they are
const (
	REASON_DUPLICATE_AT_DESTINATION  = "A copy of the same size is already at the destination: it is a duplicate, the Space page can free it."
	REASON_RENAMED_DUPLICATE         = "Not moved: a copy of the same size is already at the destination. It is a duplicate, the Space page can free it."
	REASON_NAME_TAKEN_AT_DESTINATION = "Another file with the same name, of another size, is already at the destination: they are two files of the same game and version, Check can tell which one is good."
	REASON_RENAMED_NAME_TAKEN        = "Not moved: another file with the same name, of another size, is already at the destination. They are two files of the same game and version, Check can tell which one is good."
)

// REASON_SAME_FILE is a duplicate or an older version that is the very file the library keeps,
// reached by another path: deleting it would delete the copy that stays.
const REASON_SAME_FILE = "It is the same file as the copy that stays, reached by another path, so it is not deleted."

// remove deletes a file found by the last scan, unless it changed since then, or it is the
// file its reason names as the one that stays.
func (f *fileOperations) remove(file db.ExtendedFileInfo, reason string) error {
	if !f.applies(GROUP_DELETE) {
		return nil
	}
	filePath := filepath.Join(file.BaseFolder, file.FileName)
	if isSplitPart(file.FileName) {
		f.skip(filePath, REASON_SPLIT)
		return nil
	}
	if kept := db.KeptBy(reason); kept != "" && SameFile(filePath, kept) {
		f.skip(filePath, REASON_SAME_FILE)
		return nil
	}
	err := func() error {
		info, err := os.Stat(filePath)
		if err != nil {
			return fmt.Errorf("file not found, rescan the library: %w", err)
		}
		if info.IsDir() || info.Size() != file.Size {
			return errors.New("file changed since the last scan, rescan the library")
		}
		if f.dryRun {
			return nil
		}
		return f.discard(filePath, reason)
	}()

	f.record(Operation{Kind: OP_DELETE, From: filePath, Reason: reason}, err)
	return err
}

// SameFile tells whether two paths are one file on the disk: the same path, or one folder
// reached by two paths, or a link and the file it points to.
func SameFile(a, b string) bool {
	if pathKey(a) == pathKey(b) {
		return true
	}
	aInfo, err := os.Stat(a)
	if err != nil {
		return false
	}
	bInfo, err := os.Stat(b)
	// files of two sizes are two files: Windows opens both to tell one file, which a share pays for
	return err == nil && aInfo.Size() == bInfo.Size() && os.SameFile(aInfo, bInfo)
}

func (f *fileOperations) skip(file string, reason string) {
	if f.leftOut(file) {
		return
	}
	f.record(Operation{Kind: OP_SKIP, From: file, Reason: reason}, nil)
}

// deleteEmptyFolders deletes the folders under root left with nothing in them but files of the
// system (db.SystemFile), which go with them: the ones this run took files from, the ones the
// last scan found so (known), and the parents they leave so. A preview lists the ones empty
// already, and tells that the ones it empties go too. The library folders (roots) are never
// deleted.
func (f *fileOperations) deleteEmptyFolders(root string, roots []string, known []string) {
	if !f.applies(GROUP_CLEANUP) {
		return
	}
	// only the folders this run took files from can have become empty, and their parents, with
	// the ones the walk of the scan found empty: they are looked at one by one, instead of
	// walking the whole library again, which took minutes on a NAS
	root = filepath.Clean(root)
	libraryFolder := libraryFolders(roots)
	if f.dryRun {
		// a folder the run moves files into is not left empty
		filled := map[string]bool{}
		for target := range f.plannedTargets {
			for dir := filepath.Dir(target); dir != filepath.Dir(dir) && !filled[dir]; dir = filepath.Dir(dir) {
				filled[dir] = true
			}
		}
		for _, folder := range known {
			if rel, err := filepath.Rel(root, folder); err == nil && rel != "." && !strings.HasPrefix(rel, "..") && !filled[filepath.Clean(folder)] {
				if _, empty := systemFilesOnly(folder); empty && !libraryFolder(folder) {
					f.record(Operation{Kind: OP_DELETE, From: folder, Reason: REASON_EMPTY_FOLDER}, nil)
				}
			}
		}
		// told only when the run takes a file out of a folder, or deletes one found empty, as only
		// then can a folder be left empty: else the note was listed as an empty folder without a
		// name, that could not be deleted (#202)
		if f.takesFilesOut() {
			f.record(Operation{Kind: OP_CLEANUP, From: root, Reason: "empty folders will be deleted"}, nil)
		}
		return
	}
	candidates := map[string]bool{}
	vacated := make([]string, 0, len(f.vacated)+len(known))
	for folder := range f.vacated {
		vacated = append(vacated, folder)
	}
	vacated = append(vacated, known...)
	for _, folder := range vacated {
		for dir := filepath.Clean(folder); ; dir = filepath.Dir(dir) {
			rel, err := filepath.Rel(root, dir)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				break
			}
			candidates[dir] = true
		}
	}
	folders := make([]string, 0, len(candidates))
	for folder := range candidates {
		folders = append(folders, folder)
	}
	// deepest folders first, so parents that become empty are deleted as well
	sort.Slice(folders, func(i, j int) bool {
		di, dj := strings.Count(folders[i], string(filepath.Separator)), strings.Count(folders[j], string(filepath.Separator))
		if di != dj {
			return di > dj
		}
		return folders[i] < folders[j]
	})

	for _, folder := range folders {
		system, empty := systemFilesOnly(folder)
		if !empty || libraryFolder(folder) {
			continue
		}
		for _, file := range system {
			os.Remove(filepath.Join(folder, file))
		}
		// os.Remove refuses a folder that got a file in the meantime
		err := os.Remove(folder)
		f.record(Operation{Kind: OP_DELETE, From: folder, Reason: REASON_EMPTY_FOLDER}, err)
	}
}

// takesFilesOut tells a run that moves a file to another folder or deletes one, which can leave
// its folder empty; a file renamed in its folder does not.
func (f *fileOperations) takesFilesOut() bool {
	for _, op := range f.operations {
		if op.Error != "" || op.From == "" {
			continue
		}
		if op.Kind == OP_DELETE || (op.Kind == OP_MOVE && filepath.Dir(op.From) != filepath.Dir(op.To)) {
			return true
		}
	}
	return false
}

// excludedFolders tells a folder inside one of the library folders (roots) that the scan leaves
// out: by its name or the name of a folder on the way down to it (see settings.ExcludedFolder),
// or by the file settings.SKIP_MARKER in one of them. Each folder is looked at once.
func excludedFolders(roots []string, patterns []string) func(dir string) bool {
	// looked at when a folder is asked for: not every run asks, and the disk may be asleep
	libraryFolder := sync.OnceValue(func() func(string) bool { return libraryFolders(roots) })
	var mutex sync.Mutex
	known := map[string]bool{}
	return func(dir string) bool {
		dir = filepath.Clean(dir)
		mutex.Lock()
		defer mutex.Unlock()
		if excluded, ok := known[dir]; ok {
			return excluded
		}
		excluded := false
		for current := dir; ; current = filepath.Dir(current) {
			if libraryFolder()(current) {
				break
			}
			if filepath.Dir(current) == current {
				// outside the library: never scanned anyway
				excluded = false
				break
			}
			excluded = excluded || settings.ExcludedFolder(patterns, filepath.Base(current)) || settings.MarkedToSkip(current)
		}
		known[dir] = excluded
		return excluded
	}
}

// libraryFolders tells the library folders (roots), by their paths or as they are on the disk:
// one inside another (settings of an older version, or edited by hand) deleted once empty
// failed every scan after, as a folder that cannot be reached.
func libraryFolders(roots []string) func(folder string) bool {
	keys := map[string]bool{}
	infos := []os.FileInfo{}
	for _, root := range roots {
		if root == "" {
			continue
		}
		keys[pathKey(root)] = true
		if info, err := os.Stat(root); err == nil {
			infos = append(infos, info)
		}
	}
	return func(folder string) bool {
		if keys[pathKey(folder)] {
			return true
		}
		info, err := os.Stat(folder)
		if err != nil {
			return false
		}
		for _, root := range infos {
			if os.SameFile(info, root) {
				return true
			}
		}
		return false
	}
}

// systemFilesOnly tells a folder with nothing in it but files Windows or macOS leave, and
// gives those files.
func systemFilesOnly(folder string) ([]string, bool) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, false
	}
	system := []string{}
	for _, entry := range entries {
		if !db.SystemFile(entry) {
			return nil, false
		}
		system = append(system, entry.Name())
	}
	return system, true
}

// isEmptyFolder tells a folder with nothing in it, a hidden file neither; it reads one entry
// of its listing at most.
func isEmptyFolder(folder string) bool {
	dir, err := os.Open(folder)
	if err != nil {
		return false
	}
	defer dir.Close()
	names, err := dir.Readdirnames(1)
	return len(names) == 0 && errors.Is(err, io.EOF)
}

// RemoveEmptyFolders deletes the folders that are left empty, and the parents they leave empty,
// up to the library folders (roots), which are never deleted, nor anything outside them. It
// gives the folders deleted. Used after files were taken out of their folders, as a pack does.
func RemoveEmptyFolders(folders []string, roots []string) []string {
	inside := func(dir string) bool {
		for _, root := range roots {
			rel, err := filepath.Rel(filepath.Clean(root), dir)
			if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return true
			}
		}
		return false
	}
	candidates := map[string]bool{}
	for _, folder := range folders {
		for dir := filepath.Clean(folder); inside(dir); dir = filepath.Dir(dir) {
			candidates[dir] = true
		}
	}
	sorted := sortedKeys(candidates)
	// deepest folders first, so a parent is looked at once its children are gone
	sort.SliceStable(sorted, func(i, j int) bool {
		return strings.Count(sorted[i], string(filepath.Separator)) > strings.Count(sorted[j], string(filepath.Separator))
	})
	removed := []string{}
	for _, folder := range sorted {
		if isEmptyFolder(folder) && os.Remove(folder) == nil {
			removed = append(removed, folder)
		}
	}
	return removed
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// REASON_IN_USE is why a file listed as old or duplicate is kept: a file with several
// contents (a complete pack, a card with its update) is listed for one of them.
// REASON_NO_BASE is an update or a DLC whose game is not in the library, with the option to organize
// them off
const REASON_NO_BASE = "Its game is not in the library, so it is left where it is: turn on \"Also organize updates and DLC without base game\" in the options to organize it."

const REASON_IN_USE = "It also holds the game, its latest update or a DLC that the library keeps, so it is not deleted."

// FilesInUse are the paths of the files that hold content the library keeps: the game,
// its latest update and every DLC. Such a file is never deleted as old or duplicate.
func FilesInUse(localDB *db.LocalSwitchFilesDB) map[string]bool {
	inUse := map[string]bool{}
	if localDB == nil {
		return inUse
	}
	add := func(file db.ExtendedFileInfo) {
		inUse[filepath.Join(file.BaseFolder, file.FileName)] = true
	}
	for _, title := range localDB.TitlesMap {
		if title.BaseExist {
			add(title.File.ExtendedInfo)
		}
		if update, ok := title.Updates[title.LatestUpdate]; ok {
			add(update.ExtendedInfo)
		}
		for _, dlc := range title.Dlc {
			add(dlc.ExtendedInfo)
		}
	}
	return inUse
}

// DeleteOldUpdates deletes update and DLC files superseded by a newer local version and,
// if requested, duplicate files. The scan keeps the first file of a duplicate set. A file
// that still holds content the library keeps is never deleted, and keep can refuse others
// with the reason it returns (the file that stays was not checked, or is damaged).
func DeleteOldUpdates(baseFolder string, localDB *db.LocalSwitchFilesDB, options settings.OrganizeOptions,
	dryRun bool, updateProgress db.ProgressUpdater, keep ...func(db.ExtendedFileInfo, db.SkippedFile) string) []Operation {
	return DeleteOldUpdatesTo(nil, baseFolder, localDB, options, dryRun, updateProgress, keep...)
}

// DeleteOldUpdatesTo is DeleteOldUpdates with the files going where discard takes them (nil
// deletes them).
func DeleteOldUpdatesTo(discard Discard, baseFolder string, localDB *db.LocalSwitchFilesDB, options settings.OrganizeOptions,
	dryRun bool, updateProgress db.ProgressUpdater, keep ...func(db.ExtendedFileInfo, db.SkippedFile) string) []Operation {
	return CleanupLibrary(discard, baseFolder, []string{baseFolder}, localDB, options, dryRun, updateProgress, keep...)
}

// CleanupLibrary is DeleteOldUpdatesTo for a library of several folders (roots, baseFolder
// among them), none of which is deleted when it is left empty.
func CleanupLibrary(discard Discard, baseFolder string, roots []string, localDB *db.LocalSwitchFilesDB, options settings.OrganizeOptions,
	dryRun bool, updateProgress db.ProgressUpdater, keep ...func(db.ExtendedFileInfo, db.SkippedFile) string) []Operation {

	ops := newFileOperations(dryRun)
	ops.chooseGroups(options.Groups)
	if discard != nil {
		ops.discard = discard
	}
	inUse := FilesInUse(localDB)

	files := make([]db.ExtendedFileInfo, 0, len(localDB.Skipped))
	for file := range localDB.Skipped {
		files = append(files, file)
	}
	sort.Slice(files, func(i, j int) bool {
		return filepath.Join(files[i].BaseFolder, files[i].FileName) < filepath.Join(files[j].BaseFolder, files[j].FileName)
	})

	for i, file := range files {
		skipped := localDB.Skipped[file]
		if skipped.ReasonCode != db.REASON_OLD_UPDATE && !(options.DeleteDuplicateFiles && skipped.ReasonCode == db.REASON_DUPLICATE) {
			continue
		}
		// a NUP and an NSP or XCI of a game both stay, not told on every run
		if db.KeptInOtherFormat(file, skipped) {
			continue
		}
		if updateProgress != nil {
			updateProgress.UpdateProgress(i+1, len(files), file.FileName)
		}
		if inUse[filepath.Join(file.BaseFolder, file.FileName)] {
			// an old update in a file that holds the game is the game: not listed every time
			if skipped.ReasonCode != db.REASON_OLD_UPDATE {
				ops.skip(filepath.Join(file.BaseFolder, file.FileName), REASON_IN_USE)
			}
			continue
		}
		refused := ""
		for _, check := range keep {
			if refused == "" {
				refused = check(file, skipped)
			}
		}
		if refused != "" {
			ops.skip(filepath.Join(file.BaseFolder, file.FileName), refused)
			continue
		}
		ops.remove(file, skipped.ReasonText)
	}

	if options.DeleteEmptyFolders && baseFolder != "" {
		ops.deleteEmptyFolders(baseFolder, roots, localDB.EmptyFolders)
	}

	return ops.operations
}

// resolveFolder returns folder relative to baseFolder unless it is absolute.
func resolveFolder(baseFolder string, folder string) string {
	if filepath.IsAbs(folder) {
		return folder
	}
	return filepath.Join(baseFolder, folder)
}

// OrganizeByFolders moves (and optionally renames) the library files according to the
// organize options. With dryRun the returned operations are only planned.
func OrganizeByFolders(baseFolder string,
	localDB *db.LocalSwitchFilesDB,
	titlesDB *db.SwitchTitlesDB,
	options settings.OrganizeOptions,
	dryRun bool,
	updateProgress db.ProgressUpdater) ([]Operation, error) {
	return OrganizeLibrary(baseFolder, []string{baseFolder}, localDB, titlesDB, options, dryRun, updateProgress)
}

// OrganizeLibrary is OrganizeByFolders for a library of several folders (roots, baseFolder
// among them): none of them is the folder of a game, whose files would stay in it, and leave
// the library with their updates and DLC moved below it. Each file is organized within the
// folder of the library it lies in, which may be another disk: none moves to another one.
func OrganizeLibrary(baseFolder string,
	roots []string,
	localDB *db.LocalSwitchFilesDB,
	titlesDB *db.SwitchTitlesDB,
	options settings.OrganizeOptions,
	dryRun bool,
	updateProgress db.ProgressUpdater) ([]Operation, error) {
	return organize(baseFolder, roots, nil, localDB, titlesDB, options, Replacing{}, dryRun, updateProgress)
}

// OrganizeNewFiles moves (and optionally renames) the files in paths only, the new ones, and
// leaves the rest of the library as it is: a file goes to the folder its game has already
// (see gameFolders), or to a new one when the game has none. roots are the folders of the
// library, which are no game's own.
func OrganizeNewFiles(baseFolder string,
	roots []string,
	paths []string,
	localDB *db.LocalSwitchFilesDB,
	titlesDB *db.SwitchTitlesDB,
	options settings.OrganizeOptions,
	dryRun bool,
	updateProgress db.ProgressUpdater) ([]Operation, error) {
	if paths == nil {
		paths = []string{}
	}
	return organize(baseFolder, roots, paths, localDB, titlesDB, options, Replacing{}, dryRun, updateProgress)
}

// Replacing is what the files of the inbox may take the place of (#274): the files of the library,
// by the clean path of the one of the inbox, and how they go. The caller chose them, and the user was
// told: a name taken by any other file is never freed.
type Replacing struct {
	Files   map[string][]string
	Discard Discard
}

// at is the file with the name to that from may take the place of, by the path it was chosen by; ""
// when there is none.
func (r Replacing) at(from string, to string) string {
	for _, path := range r.Files[from] {
		if SameFile(path, to) {
			return path
		}
	}
	return ""
}

// OrganizeInbox is OrganizeNewFiles for files that wait in the inbox, which leave it for the library.
func OrganizeInbox(baseFolder string,
	roots []string,
	paths []string,
	localDB *db.LocalSwitchFilesDB,
	titlesDB *db.SwitchTitlesDB,
	options settings.OrganizeOptions,
	replacing Replacing,
	dryRun bool,
	updateProgress db.ProgressUpdater) ([]Operation, error) {
	options.TakeInbox = true
	if paths == nil {
		paths = []string{}
	}
	return organize(baseFolder, roots, paths, localDB, titlesDB, options, replacing, dryRun, updateProgress)
}

func organize(baseFolder string,
	roots []string,
	only []string,
	localDB *db.LocalSwitchFilesDB,
	titlesDB *db.SwitchTitlesDB,
	options settings.OrganizeOptions,
	replacing Replacing,
	dryRun bool,
	updateProgress db.ProgressUpdater) ([]Operation, error) {

	if err := ValidateOptions(options); err != nil {
		return nil, err
	}
	if baseFolder == "" && options.CreateFolderPerGame {
		return nil, errors.New("no library folder configured")
	}

	o := newLibraryOrganizer(baseFolder, roots, only, localDB, titlesDB, options, dryRun)
	o.ops.replacing = replacing
	keys := sortedKeys(localDB.TitlesMap)
	tasksSize := len(keys) + 1
	// a copy to another disk tells how it goes, on the step of its game
	step := 0
	if updateProgress != nil {
		o.ops.copying = func(from string, written int64, total int64) {
			updateProgress.UpdateProgress(step, tasksSize, CopyingMessage(filepath.Base(from), written, total))
		}
	}
	o.moveCollections()
	for i, k := range keys {
		step = i + 1
		v := localDB.TitlesMap[k]
		if !v.BaseExist && !options.ProcessWhenMissingBaseGame {
			o.skipWithoutGame(v)
			continue
		}
		var title *db.SwitchTitle
		if titlesDB != nil {
			title = titlesDB.TitlesMap[k]
		}
		titleName := o.titleName(k, title, v)
		if updateProgress != nil {
			updateProgress.UpdateProgress(i+1, tasksSize, titleName)
		}
		o.moveTitle(k, title, v, titleTemplateData(title, v, titleName))
	}

	if options.DeleteEmptyFolders && baseFolder != "" {
		if updateProgress != nil {
			updateProgress.UpdateProgress(tasksSize, tasksSize, "Deleting empty folders...")
		}
		// with the new files only, no folder that was empty before: only the ones they leave
		known := localDB.EmptyFolders
		if only != nil {
			known = nil
		}
		if options.TakeInbox && options.Inbox != "" {
			// the folders its files came in, below the inbox; a flat one has none of its own
			if !options.InboxFlat {
				o.ops.deleteEmptyFolders(options.Inbox, o.roots, nil)
			}
		} else {
			o.ops.deleteEmptyFolders(baseFolder, o.roots, known)
		}
	}

	return o.ops.operations, nil
}

// libraryOrganizer plans the moves of a run of Organize: moveCollections for the files of
// several games, skipWithoutGame for updates and DLC without their game, and moveTitle with
// moveUpdates and moveDlcs for each game; idFolder and targetFolder give the folders.
type libraryOrganizer struct {
	baseFolder string
	roots      []string
	localDB    *db.LocalSwitchFilesDB
	titlesDB   *db.SwitchTitlesDB
	options    settings.OrganizeOptions
	inbox      Inbox
	ops        *fileOperations
	// the files of a game go to the folder it has already (see newLibraryOrganizer), the
	// folders of the games by key
	keepFolders bool
	existing    map[string]string
	// each file stays in its folder and only its name changes (see RenameTitle)
	inPlace bool
	// the files with several games, by path
	collections map[string][]string
	// the ZIP files of mods of the library, by the key of their game (see moveMods)
	mods map[string][]string
	// the files a check found modified, by pathKey, for {MODIFIED}
	modified map[string]bool
}

// newOrganizer is an organizer that knows its options and the files it takes (only), and nothing
// yet of the rest of the library.
func newOrganizer(baseFolder string, roots []string, only []string, localDB *db.LocalSwitchFilesDB, titlesDB *db.SwitchTitlesDB,
	options settings.OrganizeOptions, dryRun bool) *libraryOrganizer {
	if options.Inbox != "" && !options.InboxFlat {
		// no game's own folder, also when it is one inside a folder of the library. A flat one is
		// no folder of the library: everything else on its disk would be below it
		roots = append(append([]string{}, roots...), options.Inbox)
	}
	if options.InboxTarget != "" {
		// no game's own folder either, and kept when it is empty
		roots = append(append([]string{}, roots...), options.InboxTarget)
	}
	o := &libraryOrganizer{baseFolder: baseFolder, roots: roots, localDB: localDB, titlesDB: titlesDB, options: options, inbox: inboxOf(options), ops: newFileOperations(dryRun)}
	o.ops.inbox = o.inbox
	if options.ReleaseFolder != nil {
		o.ops.release = options.ReleaseFolder
	}
	// a file moved into a folder the scan leaves out would leave the library
	o.ops.excluded = excludedFolders(append([]string{baseFolder}, roots...), options.ExcludeFolders)
	if only != nil {
		o.ops.only = map[string]bool{}
		for _, path := range only {
			o.ops.only[pathKey(path)] = true
		}
	}
	o.ops.chooseGroups(options.Groups)
	if len(options.Modified) > 0 {
		o.modified = map[string]bool{}
		for _, path := range options.Modified {
			o.modified[pathKey(path)] = true
		}
	}
	if len(options.SetAside) > 0 {
		o.ops.aside = map[string]bool{}
		for _, path := range options.SetAside {
			o.ops.aside[pathKey(path)] = true
		}
	}
	return o
}

func newLibraryOrganizer(baseFolder string, roots []string, only []string, localDB *db.LocalSwitchFilesDB, titlesDB *db.SwitchTitlesDB,
	options settings.OrganizeOptions, dryRun bool) *libraryOrganizer {
	o := newOrganizer(baseFolder, roots, only, localDB, titlesDB, options, dryRun)
	roots = o.roots
	// the files of a game go to the folder it has already: when asked, and always for the new
	// files, which would otherwise start a second folder of the game next to one named by hand
	o.keepFolders = options.CreateFolderPerGame && (options.KeepGameFolders || only != nil)
	// the files of the inbox wait there until a run asks for them, and tell no folder of a game
	placed := o.ops.only
	if options.Inbox != "" {
		placed = map[string]bool{}
		for path := range o.ops.only {
			placed[path] = true
		}
		if o.ops.aside == nil {
			o.ops.aside = map[string]bool{}
		}
		for _, path := range o.inbox.Files(localDB) {
			key := pathKey(path)
			placed[key] = true
			if only == nil || !options.TakeInbox {
				o.ops.aside[key] = true
			}
		}
	}
	if o.keepFolders {
		o.existing = gameFolders(roots, localDB, options, placed)
	}
	o.collections = multiGameFiles(localDB)
	// the mods go with their game into its folder: only when there is one, and not with the new
	// files only, which no mod is (#220)
	if options.OrganizeMods && options.CreateFolderPerGame && only == nil {
		o.mods = map[string][]string{}
		for _, mod := range localDB.Mods {
			if len(mod.TitleId) == 16 && !o.inbox.HasFile(mod.Path) {
				key := strings.ToLower(mod.TitleId[:13])
				o.mods[key] = append(o.mods[key], mod.Path)
			}
		}
	}
	if !options.LeaveExtraFiles {
		o.ops.extras = o.gameExtras()
	}
	return o
}

// gameExtras are the files that go with the games. The inbox is no game's own folder, a flat one
// either: what lies at the top of a drive is not the notes of the only game there.
func (o *libraryOrganizer) gameExtras() *gameExtras {
	return newGameExtras(append([]string{o.baseFolder, o.options.Inbox}, o.roots...), o.localDB)
}

// InsideFolder tells whether a path is a folder or lies in it.
func InsideFolder(path string, folder string) bool {
	key, folderKey := pathKey(path), pathKey(folder)
	if key == folderKey {
		return true
	}
	if !strings.HasSuffix(folderKey, string(filepath.Separator)) {
		folderKey += string(filepath.Separator)
	}
	return strings.HasPrefix(key, folderKey)
}

// inTarget tells whether a path lies in the folder the games of the inbox go to.
func (o *libraryOrganizer) inTarget(path string) bool {
	return o.options.InboxTarget != "" && InsideFolder(path, o.options.InboxTarget)
}

// inboxHome is the folder of the library the files of the inbox go to.
func (o *libraryOrganizer) inboxHome() string {
	if o.options.InboxTarget != "" {
		return o.options.InboxTarget
	}
	return o.baseFolder
}

// libraryFolderOf is the folder of the library a file is organized in: its own, the one the games
// of the inbox go to for a file in it, or that one too for a file of the inbox. It takes the
// folder of the file.
func (o *libraryOrganizer) libraryFolderOf(folder string) string {
	if o.inbox.HasFolder(folder) || o.inTarget(folder) {
		return o.inboxHome()
	}
	return o.rootOf(folder)
}

// homeOf is the folder the folder of a game is made in: the library folder, or the one the games
// of the inbox go to for a game that comes from the inbox or lies there already. The base file
// tells, or the first update or DLC of a game without it; not a file that waits in the inbox.
func (o *libraryOrganizer) homeOf(v *db.SwitchGameFiles) string {
	files := []db.ExtendedFileInfo{}
	if v.BaseExist {
		files = append(files, v.File.ExtendedInfo)
	}
	for _, version := range sortedIntKeys(v.Updates) {
		files = append(files, v.Updates[version].ExtendedInfo)
	}
	for _, id := range sortedKeys(v.Dlc) {
		files = append(files, v.Dlc[id].ExtendedInfo)
	}
	for _, file := range files {
		if o.inbox.HasFolder(file.BaseFolder) && !o.options.TakeInbox {
			continue
		}
		if o.inbox.HasFolder(file.BaseFolder) || o.inTarget(file.BaseFolder) {
			return o.inboxHome()
		}
		break
	}
	return o.baseFolder
}

func (o *libraryOrganizer) isRoot(folder string) bool {
	for _, root := range o.roots {
		if root != "" && pathKey(root) == pathKey(folder) {
			return true
		}
	}
	return false
}

// rootOf is the folder of the library a path lies in: the library folder or one of the roots, the
// outermost one when one is inside another (a file moves within it as before, by a rename). A path
// in none of them takes the library folder.
func (o *libraryOrganizer) rootOf(path string) string {
	key := pathKey(path)
	best, bestKey := "", ""
	for _, root := range append([]string{o.baseFolder}, o.roots...) {
		if root == "" {
			continue
		}
		rootKey := pathKey(root)
		prefix := rootKey
		if !strings.HasSuffix(prefix, string(filepath.Separator)) {
			prefix += string(filepath.Separator)
		}
		if key != rootKey && !strings.HasPrefix(key, prefix) {
			continue
		}
		if best == "" || len(rootKey) < len(bestKey) {
			best, bestKey = root, rootKey
		}
	}
	if best == "" {
		return o.baseFolder
	}
	return best
}

// onDiskOf is folder, a folder of the library, in the folder of the library the file lies in,
// by the same path below it: a file is organized within its own folder of the library and never
// moved to another one, which may be another disk, where it would be copied whole (a NUP takes
// many GB). The folder of a game is so named the same in each of them. A file of the inbox is the
// exception: it goes to the folder of its game, wherever that is.
func (o *libraryOrganizer) onDiskOf(file db.ExtendedFileInfo, folder string) string {
	if folder == "" || o.inbox.HasFolder(file.BaseFolder) {
		return folder
	}
	own, from := o.rootOf(file.BaseFolder), o.rootOf(folder)
	if own == "" || from == "" || pathKey(own) == pathKey(from) {
		return folder
	}
	if o.inTarget(folder) {
		// the folder of the games of the inbox is of its own disk only
		from = o.options.InboxTarget
	}
	below, err := filepath.Rel(from, folder)
	if err != nil || below == ".." || strings.HasPrefix(below, ".."+string(filepath.Separator)) {
		return folder
	}
	return filepath.Join(own, below)
}

// moveCollections names a file with several games (a collection on one cartridge) after all of
// them, once, instead of after the game that comes last.
func (o *libraryOrganizer) moveCollections() {
	options := o.options
	for _, path := range sortedKeys(o.collections) {
		games := o.collections[path]
		type named struct{ name, key string }
		named_ := []named{}
		unnamed := 0
		for _, key := range games {
			if name := collectionGameName(o.titlesDB, key, o.localDB.TitlesMap[key], options); name != "" {
				named_ = append(named_, named{name, key})
			} else {
				unnamed++
			}
		}
		sort.Slice(named_, func(i, j int) bool { return named_[i].name < named_[j].name })
		names := make([]string, len(named_))
		for i, game := range named_ {
			names[i] = game.name
		}
		// the ID of the game named first, so the file is still found by its name
		firstId := strings.ToUpper(games[0]) + "000"
		if len(named_) > 0 {
			firstId = strings.ToUpper(named_[0].key) + "000"
		}
		collection := collectionName(names, unnamed)
		folder := filepath.Dir(path)
		// with the folders kept, a collection in a folder of its own stays there
		if options.CreateFolderPerGame && (o.inbox.HasFile(path) || !(o.keepFolders && !o.isRoot(folder))) {
			// in its own folder of the library
			folder = filepath.Join(o.libraryFolderOf(filepath.Dir(path)), avoidReserved(strings.TrimRight(collection, " .")))
		} else if o.inbox.HasFile(path) {
			folder = o.inboxHome()
		}
		fileName := filepath.Base(path)
		// a name with the ID of one of its games is one the user gave, as for a file of one game
		given := false
		for _, key := range games {
			given = given || hasTitleId(fileName, key+"000")
		}
		if options.RenameFiles && !(options.KeepNamesWithId && given) {
			fileName = avoidReserved(fmt.Sprintf("%s [%s][%d games]%s", collection, firstId, len(games), strings.ToLower(filepath.Ext(path))))
		}
		o.ops.move(path, filepath.Join(folder, fileName))
	}
}

// skipWithoutGame tells the updates and DLC of a game the library does not have, so that the
// files left where they are do not go unnoticed.
func (o *libraryOrganizer) skipWithoutGame(v *db.SwitchGameFiles) {
	for _, update := range sortedIntKeys(v.Updates) {
		info := v.Updates[update].ExtendedInfo
		o.ops.skip(filepath.Join(info.BaseFolder, info.FileName), REASON_NO_BASE)
	}
	for _, id := range sortedKeys(v.Dlc) {
		info := v.Dlc[id].ExtendedInfo
		o.ops.skip(filepath.Join(info.BaseFolder, info.FileName), REASON_NO_BASE)
	}
}

// titleName is the name a game is organized by.
func (o *libraryOrganizer) titleName(k string, title *db.SwitchTitle, v *db.SwitchGameFiles) string {
	titleName := gameName(o.titlesDB, k, title, v)
	// not one the names for the Switch would leave without letters: the usual one then
	if own := nameInLanguage(o.titlesDB, o.options, k, title, v); own != "" && (!o.options.SwitchSafeFileNames || hasLetter(safeName(own))) {
		titleName = own
	}
	// a name in Chinese or Korean is left with no letter by the names for the Switch: the
	// file's own name, or Unknown Title, instead of a folder called "_", or "4" for
	// 符文工房4 特别版
	if o.options.SwitchSafeFileNames && !hasLetter(safeName(titleName)) {
		titleName = asciiFallbackName(v)
	}
	return titleName
}

// titleTemplateData are the fields of the templates of the names for the game: its ID, name,
// region and version.
func titleTemplateData(title *db.SwitchTitle, v *db.SwitchGameFiles, titleName string) map[string]string {
	templateData := map[string]string{}

	if title != nil && title.Attributes.Id != "" {
		templateData[settings.TEMPLATE_TITLE_ID] = title.Attributes.Id
	} else if v.File.Metadata != nil {
		templateData[settings.TEMPLATE_TITLE_ID] = v.File.Metadata.TitleId
	}

	templateData[settings.TEMPLATE_TITLE_NAME] = titleName
	templateData[settings.TEMPLATE_VERSION_TXT] = ""
	// the folder of a game holds files of each kind: it is never marked
	templateData[settings.TEMPLATE_MODIFIED] = ""

	if title != nil {
		templateData[settings.TEMPLATE_REGION] = title.Attributes.Region
	}
	// the languages the game comes in: the ones its file tells, else the database of titles
	if v.File.Metadata != nil && v.File.Metadata.Ncap != nil {
		templateData[settings.TEMPLATE_LANGUAGE] = switchfs.LanguageCodes(v.File.Metadata.Ncap.LanguageTags())
	}
	if templateData[settings.TEMPLATE_LANGUAGE] == "" && title != nil {
		templateData[settings.TEMPLATE_LANGUAGE] = switchfs.LanguageCodes(title.Attributes.Languages)
	}

	// a multi content file is named with the latest update it holds itself, not with a
	// newer one in a file of its own
	latestUpdate := 0
	if v.MultiContent {
		for update, info := range v.Updates {
			if info.ExtendedInfo == v.File.ExtendedInfo && update > latestUpdate {
				latestUpdate = update
			}
		}
	}
	if latestUpdate > 0 {
		templateData[settings.TEMPLATE_VERSION] = strconv.Itoa(latestUpdate)

		if latestUpdate > 0 && v.Updates[latestUpdate].Metadata != nil && v.Updates[latestUpdate].Metadata.Ncap != nil {
			templateData[settings.TEMPLATE_VERSION_TXT] = v.Updates[latestUpdate].Metadata.Ncap.DisplayVersion
		}
	} else {
		templateData[settings.TEMPLATE_VERSION] = "0"

		if v.File.Metadata != nil && v.File.Metadata.Ncap != nil {
			templateData[settings.TEMPLATE_VERSION_TXT] = v.File.Metadata.Ncap.DisplayVersion
		}
	}
	return templateData
}

// moveTitle plans the moves of the files of a game: its base file, then its updates and DLC.
func (o *libraryOrganizer) moveTitle(k string, title *db.SwitchTitle, v *db.SwitchGameFiles, templateData map[string]string) {
	if v.IsSplit {
		// the parts of a split file must stay together in their folder
		o.ops.skip(filepath.Join(v.File.ExtendedInfo.BaseFolder, v.File.ExtendedInfo.FileName), REASON_SPLIT)
		return
	}

	destinationPath := v.File.ExtendedInfo.BaseFolder
	if !v.BaseExist {
		destinationPath = ""
	}

	// the folder of the game is created when a file moves into it: a file of several
	// games stays in the folder of the first one, and an empty folder would be created and
	// deleted again on every run
	if o.options.CreateFolderPerGame {
		destinationPath = filepath.Join(o.homeOf(v), getFolderName(o.options, templateData))
		if folder := o.existing[k]; folder != "" {
			destinationPath = folder
		}
	}

	//process base title
	if v.BaseExist && o.collections[filepath.Join(v.File.ExtendedInfo.BaseFolder, v.File.ExtendedInfo.FileName)] == nil {
		templateData[settings.TEMPLATE_TYPE] = "BASE"
		templateData[settings.TEMPLATE_DLC_NUMBER] = ""
		fileTemplateData(templateData, v, v.File.ExtendedInfo)
		templateData[settings.TEMPLATE_MODIFIED] = o.modifiedMark(v.File.ExtendedInfo)
		from := filepath.Join(v.File.ExtendedInfo.BaseFolder, v.File.ExtendedInfo.FileName)
		to := filepath.Join(o.targetFolder(destinationPath, v.File.ExtendedInfo, o.options.BaseFolder), getFileName(o.options, v.File.ExtendedInfo.FileName, templateData, 0))
		if err := o.ops.move(from, to); err != nil {
			return
		}
	}
	o.moveUpdates(v, templateData, destinationPath)
	o.moveDlcs(title, v, templateData, destinationPath)
	o.moveMods(k, destinationPath)
}

// moveMods takes the ZIP files of the mods of a game to its folder, in the mods subfolder, with
// their own name: it is the name the mod is listed and installed with. Never over another file;
// each stays in the folder of the library it lies in (see onDiskOf). The scan then finds it by
// the folder of its game (#220).
func (o *libraryOrganizer) moveMods(k string, destinationPath string) {
	if destinationPath == "" {
		return
	}
	for _, path := range o.mods[k] {
		file := db.ExtendedFileInfo{BaseFolder: filepath.Dir(path), FileName: filepath.Base(path)}
		to := filepath.Join(o.targetFolder(destinationPath, file, o.options.ModsFolder), file.FileName)
		if o.ops.excluded != nil && o.ops.excluded(filepath.Dir(to)) {
			if _, moved := o.ops.movedFrom[path]; !moved && !samePath(filepath.Dir(path), filepath.Dir(to)) {
				o.ops.movedFrom[path] = path
				o.ops.skip(path, REASON_EXCLUDED_FOLDER)
			}
			continue
		}
		o.ops.moveExtraBecause(path, to, REASON_MOD_NAME_TAKEN)
	}
}

// idFolder is, with folders by ID, the folder of an update or DLC, named after its own ID (in
// the template data when it is asked).
func (o *libraryOrganizer) idFolder(templateData map[string]string, parent string, fallback string, template string) string {
	if parent == "" {
		parent = fallback
	}
	name := strings.TrimSpace(fittingTemplate(templateData, styleOf(o.options), template, 0, maxNameBytes))
	return filepath.Join(parent, avoidReserved(strings.TrimRight(name, " .")))
}

// modifiedMark is {MODIFIED} of a file: "Modified" when its last check found it modified, else
// nothing, also for a file never checked (#255).
func (o *libraryOrganizer) modifiedMark(file db.ExtendedFileInfo) string {
	if o.modified[pathKey(filepath.Join(file.BaseFolder, file.FileName))] {
		return settings.TEMPLATE_MODIFIED_TEXT
	}
	return ""
}

// targetFolder is the destination folder of a file of the game, in its subfolder, in the folder of
// the library the file lies in (see onDiskOf).
func (o *libraryOrganizer) targetFolder(destinationPath string, file db.ExtendedFileInfo, subFolder string) string {
	if o.inPlace {
		return file.BaseFolder
	}
	if o.options.CreateFolderPerGame {
		destinationPath = o.onDiskOf(file, destinationPath)
		if subFolder != "" {
			return filepath.Join(destinationPath, subFolder)
		}
		return destinationPath
	}
	if subFolder != "" {
		return resolveFolder(o.libraryFolderOf(file.BaseFolder), subFolder)
	}
	if o.inbox.HasFolder(file.BaseFolder) {
		return o.inboxHome()
	}
	return file.BaseFolder
}

// moveUpdates plans the moves of the updates of a game.
func (o *libraryOrganizer) moveUpdates(v *db.SwitchGameFiles, templateData map[string]string, destinationPath string) {
	options := o.options
	for _, update := range sortedIntKeys(v.Updates) {
		updateInfo := v.Updates[update]
		// if the current title is multi content and the update is contained in the main file, skip
		if v.MultiContent && v.BaseExist && v.File.ExtendedInfo == updateInfo.ExtendedInfo {
			continue
		}

		if updateInfo.Metadata != nil {
			templateData[settings.TEMPLATE_TITLE_ID] = updateInfo.Metadata.TitleId
		}
		templateData[settings.TEMPLATE_VERSION] = strconv.Itoa(update)
		templateData[settings.TEMPLATE_TYPE] = "UPD"
		templateData[settings.TEMPLATE_DLC_NUMBER] = ""
		fileTemplateData(templateData, v, updateInfo.ExtendedInfo)
		templateData[settings.TEMPLATE_MODIFIED] = o.modifiedMark(updateInfo.ExtendedInfo)
		if updateInfo.Metadata != nil && updateInfo.Metadata.Ncap != nil {
			templateData[settings.TEMPLATE_VERSION_TXT] = updateInfo.Metadata.Ncap.DisplayVersion
		} else {
			templateData[settings.TEMPLATE_VERSION_TXT] = ""
		}

		from := filepath.Join(updateInfo.ExtendedInfo.BaseFolder, updateInfo.ExtendedInfo.FileName)
		if o.collections[from] != nil {
			continue
		}
		updatesFolder := options.UpdatesFolder
		if options.FoldersWithIds {
			updatesFolder = o.idFolder(templateData, "", options.UpdatesFolder, "Update [{"+settings.TEMPLATE_TITLE_ID+"}]")
			if options.UpdatesFolder != "" {
				updatesFolder = o.idFolder(templateData, "", "", options.UpdatesFolder+" [{"+settings.TEMPLATE_TITLE_ID+"}]")
			}
		}
		to := filepath.Join(o.targetFolder(destinationPath, updateInfo.ExtendedInfo, updatesFolder), getFileName(options, updateInfo.ExtendedInfo.FileName, templateData, 0))
		o.ops.move(from, to)
	}
}

// moveDlcs plans the moves of the DLC of a game.
func (o *libraryOrganizer) moveDlcs(title *db.SwitchTitle, v *db.SwitchGameFiles, templateData map[string]string, destinationPath string) {
	options := o.options
	existingDlcs := map[string]string{}
	placed := map[string]bool{}
	otherNames := otherGameNames(o.titlesDB, options.NameLanguage, title, v)
	for _, id := range sortedKeys(v.Dlc) {
		dlc := v.Dlc[id]
		// if the current title is multi content and the dlc is contained in the main file, skip
		if v.MultiContent && v.BaseExist && v.File.ExtendedInfo == dlc.ExtendedInfo {
			continue
		}

		templateData[settings.TEMPLATE_VERSION] = "0"
		templateData[settings.TEMPLATE_VERSION_TXT] = ""
		if dlc.Metadata != nil {
			templateData[settings.TEMPLATE_VERSION] = strconv.Itoa(dlc.Metadata.Version)
		}
		templateData[settings.TEMPLATE_TYPE] = "DLC"
		fileTemplateData(templateData, v, dlc.ExtendedInfo)
		templateData[settings.TEMPLATE_MODIFIED] = o.modifiedMark(dlc.ExtendedInfo)
		templateData[settings.TEMPLATE_TITLE_ID] = id
		templateData[settings.TEMPLATE_DLC_NAME] = getDlcName(title, dlc)
		if own := localizedName(o.titlesDB, options.NameLanguage, id); own != "" && (!options.SwitchSafeFileNames || hasLetter(safeName(own))) {
			templateData[settings.TEMPLATE_DLC_NAME] = own
		}
		templateData[settings.TEMPLATE_DLC_NUMBER] = dlcNumber(id)
		from := filepath.Join(dlc.ExtendedInfo.BaseFolder, dlc.ExtendedInfo.FileName)
		if o.collections[from] != nil {
			continue
		}
		// a file with several DLC goes where its first one tells: the others would take it for
		// another file with its name
		if placed[from] {
			continue
		}
		placed[from] = true
		name := templateData[settings.TEMPLATE_DLC_NAME]
		inFile := name
		if !options.WholeDlcNames {
			inFile = dlcFileName(name, templateData[settings.TEMPLATE_TITLE_NAME], otherNames)
		}
		templateData[settings.TEMPLATE_DLC_NAME] = inFile
		if own := dlcNameOfFile(options, dlc.ExtendedInfo.FileName, templateData); own != "" {
			name, inFile = own, own
		}
		dlcFolder := options.DlcFolder
		if options.FoldersWithIds && !options.DlcInOneFolder {
			// the folder of the DLC tells its name without the one of its game, which the
			// folder of the game says already, or "DLC" when it has none
			templateData[settings.TEMPLATE_DLC_NAME] = dlcFolderName(name, templateData[settings.TEMPLATE_TITLE_NAME])
			dlcFolder = o.idFolder(templateData, options.DlcFolder, "DLC", "{"+settings.TEMPLATE_DLC_NAME+"} [{"+settings.TEMPLATE_TITLE_ID+"}]")
		}
		folder := o.targetFolder(destinationPath, dlc.ExtendedInfo, dlcFolder)
		templateData[settings.TEMPLATE_DLC_NAME] = inFile

		// DLC with different IDs can share a name, number them instead of colliding
		var to string
		taken := false
		for dlcNameTry := 0; ; dlcNameTry++ {
			previous := to
			to = filepath.Join(folder, getFileName(options, dlc.ExtendedInfo.FileName, templateData, dlcNameTry))
			if existingId, exists := existingDlcs[to]; !exists || existingId == id {
				break
			}
			// a name that does not change with the try (renaming off, or a template without
			// the number) cannot be numbered: the file stays where it is, told, instead of
			// trying names for ever
			if dlcNameTry > 0 && to == previous {
				taken = true
				break
			}
		}
		if taken {
			o.ops.movedFrom[from] = from
			o.ops.skip(from, REASON_NAME_TAKEN_AT_DESTINATION)
			continue
		}
		existingDlcs[to] = id

		o.ops.move(from, to)
	}
}

// gameFolders are the folders the games have already, by key: the folder of the base file,
// above its subfolder for the base, the updates or the DLC, or else the one of an update or
// DLC, above its subfolder and the folder named with its own ID. A folder of the library
// (roots) is no game's own, nor one with files of several games; the files in skip (the new
// ones, still to be placed) tell no folder.
func gameFolders(roots []string, localDB *db.LocalSwitchFilesDB, options settings.OrganizeOptions, skip map[string]bool) map[string]string {
	subfolders := []string{}
	for _, folder := range []string{options.BaseFolder, options.UpdatesFolder, options.DlcFolder} {
		folder = strings.TrimSpace(folder)
		if folder == "" || filepath.IsAbs(folder) {
			continue
		}
		if folder = filepath.Clean(folder); folder != "." {
			subfolders = append(subfolders, pathKey(folder))
		}
	}
	if options.FoldersWithIds {
		subfolders = append(subfolders, pathKey("DLC"))
	}
	// the folder of a file of a game, above the subfolders the options give it
	gameFolder := func(file db.ExtendedFileInfo, id string) string {
		dir := filepath.Clean(file.BaseFolder)
		for dir != filepath.Dir(dir) {
			key, stripped := pathKey(dir), false
			for _, sub := range subfolders {
				if strings.HasSuffix(key, string(filepath.Separator)+sub) {
					dir, stripped = filepath.Clean(dir[:len(dir)-len(sub)-1]), true
					break
				}
			}
			if !stripped && id != "" && hasTitleId(filepath.Base(dir), id) {
				dir, stripped = filepath.Dir(dir), true
			}
			if !stripped {
				break
			}
		}
		return dir
	}
	isRoot := map[string]bool{}
	for _, root := range roots {
		if root != "" {
			isRoot[pathKey(root)] = true
		}
	}
	type found struct{ base, others []string }
	candidates := map[string]*found{}
	games := map[string]map[string]bool{}
	add := func(key string, file db.ExtendedFileInfo, id string, base bool) {
		if skip[pathKey(filepath.Join(file.BaseFolder, file.FileName))] {
			return
		}
		folder := gameFolder(file, id)
		if isRoot[pathKey(folder)] {
			return
		}
		if games[pathKey(folder)] == nil {
			games[pathKey(folder)] = map[string]bool{}
		}
		games[pathKey(folder)][key] = true
		if candidates[key] == nil {
			candidates[key] = &found{}
		}
		if base {
			candidates[key].base = append(candidates[key].base, folder)
		} else {
			candidates[key].others = append(candidates[key].others, folder)
		}
	}
	for key, local := range localDB.TitlesMap {
		if local.BaseExist {
			add(key, local.File.ExtendedInfo, "", true)
		}
		for _, version := range sortedIntKeys(local.Updates) {
			update := local.Updates[version]
			id := ""
			if update.Metadata != nil {
				id = update.Metadata.TitleId
			}
			add(key, update.ExtendedInfo, id, false)
		}
		for _, id := range sortedKeys(local.Dlc) {
			add(key, local.Dlc[id].ExtendedInfo, id, false)
		}
	}
	result := map[string]string{}
	for key, folders := range candidates {
		for _, folder := range append(folders.base, folders.others...) {
			if len(games[pathKey(folder)]) == 1 {
				result[key] = folder
				break
			}
		}
	}
	return result
}

// multiGameFiles are the files that hold titles of several games, a collection on one
// cartridge, with the keys of the games in each. Split files stay where they are.
func multiGameFiles(localDB *db.LocalSwitchFilesDB) map[string][]string {
	games := map[string]map[string]bool{}
	split := map[string]bool{}
	for key, local := range localDB.TitlesMap {
		add := func(file db.ExtendedFileInfo) {
			path := filepath.Join(file.BaseFolder, file.FileName)
			if games[path] == nil {
				games[path] = map[string]bool{}
			}
			games[path][key] = true
			if file.IsDir || local.IsSplit {
				split[path] = true
			}
		}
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
	result := map[string][]string{}
	for path, keys := range games {
		if len(keys) > 1 && !split[path] {
			result[path] = sortedKeys(keys)
		}
	}
	return result
}

// collectionName is the name of a file with several games: their names, the first ones and
// how many more when they do not fit, or have no name that can be written. The names are
// measured as the disk keeps them (see NameBytes), and a first name too long alone is cut on a
// character boundary: the name of the folder and of the file must fit in what a disk takes.
func collectionName(names []string, unnamed int) string {
	const budget = 110
	if len(names) == 0 {
		return "Collection"
	}
	name := names[0]
	for runes := []rune(name); NameBytes(name) > budget && len(runes) > 1; {
		runes = runes[:len(runes)-1]
		name = strings.TrimRight(string(runes), " -_.")
	}
	for i, next := range names[1:] {
		if NameBytes(name)+NameBytes(next)+3 > budget {
			return fmt.Sprintf("%s + %d more", name, len(names)-1-i+unnamed)
		}
		name += " + " + next
	}
	if unnamed > 0 {
		name += fmt.Sprintf(" + %d more", unnamed)
	}
	return name
}

// collectionGameName is the name of a game in the name of a collection: its English name
// when the titles database has one, and with names for the Switch only one without kanji or
// hangul, which they would cut to pieces, else "" (the game counts in "N more").
func collectionGameName(titlesDB *db.SwitchTitlesDB, key string, local *db.SwitchGameFiles, options settings.OrganizeOptions) string {
	safe := options.SwitchSafeFileNames
	var title *db.SwitchTitle
	if titlesDB != nil {
		title = titlesDB.TitlesMap[key]
	}
	name := gameName(titlesDB, key, title, local)
	if own := nameInLanguage(titlesDB, options, key, title, local); own != "" && (!safe || readableAscii(own)) {
		return pieceName(safeOr(own, safe))
	}
	if !safe {
		return pieceName(name)
	}
	if english, ok := titlesDB.LocalizedTitle("en", strings.ToUpper(key)+"000"); ok && readableAscii(english.Name) {
		name = english.Name
	}
	// kanji and hangul have no letters for the Switch: a name with them would be cut to pieces
	for _, r := range name {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hangul, r) {
			return ""
		}
	}
	clean := pieceName(safeName(name))
	if letters(clean) == 0 {
		return ""
	}
	return clean
}

// safeOr is a name as the names for the Switch write it, or as it is.
func safeOr(name string, safe bool) string {
	if safe {
		return safeName(name)
	}
	return name
}

// pieceName is a name as a part of the name of a file or folder, as the templates write it:
// without the characters a disk refuses or a path splits on ("Fate/EXTELLA", "NieR:Automata?"),
// its spaces one by one, and without the dots and spaces at its ends Windows drops.
func pieceName(name string) string {
	name = strings.Join(strings.Fields(folderIllegalCharsRegex.ReplaceAllString(name, "")), " ")
	return strings.Trim(name, " -_.")
}

// readableAscii tells whether a name is written in latin letters only.
func readableAscii(name string) bool {
	for _, r := range name {
		if r > unicode.MaxLatin1 && unicode.IsLetter(r) {
			return false
		}
	}
	return strings.TrimSpace(name) != ""
}

// letters counts the letters and digits of a name.
func letters(name string) int {
	count := 0
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			count++
		}
	}
	return count
}

func sortedIntKeys[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}

// Why the template of a kind of file is refused.
const (
	ERROR_BASE_TEMPLATE   = "base game file name template needs to contain {TITLE_NAME} or {TITLE_ID}"
	ERROR_UPDATE_TEMPLATE = "update file name template needs to contain {TITLE_NAME} or {TITLE_ID}"
	ERROR_DLC_TEMPLATE    = "DLC file name template needs to contain {TITLE_NAME} or {TITLE_ID}"
)

// ValidateOptions checks that the templates produce identifiable file and folder names.
func ValidateOptions(options settings.OrganizeOptions) error {
	if options.RenameFiles {
		if options.FileNameTemplate == "" {
			return errors.New("file name template cannot be empty")
		}
		if !strings.Contains(options.FileNameTemplate, settings.TEMPLATE_TITLE_NAME) &&
			!strings.Contains(options.FileNameTemplate, settings.TEMPLATE_TITLE_ID) {
			return errors.New("file name template needs to contain {TITLE_NAME} or {TITLE_ID}")
		}
		// the templates of each kind of file, when given
		for _, kind := range []struct{ template, err string }{
			{options.BaseFileNameTemplate, ERROR_BASE_TEMPLATE},
			{options.UpdateFileNameTemplate, ERROR_UPDATE_TEMPLATE},
			{options.DlcFileNameTemplate, ERROR_DLC_TEMPLATE},
		} {
			if kind.template != "" && !strings.Contains(kind.template, settings.TEMPLATE_TITLE_NAME) &&
				!strings.Contains(kind.template, settings.TEMPLATE_TITLE_ID) {
				return errors.New(kind.err)
			}
		}
	}

	if options.CreateFolderPerGame {
		if options.FolderNameTemplate == "" {
			return errors.New("folder name template cannot be empty")
		}
		if !strings.Contains(options.FolderNameTemplate, settings.TEMPLATE_TITLE_NAME) &&
			!strings.Contains(options.FolderNameTemplate, settings.TEMPLATE_TITLE_ID) {
			return errors.New("folder name template needs to contain {TITLE_NAME} or {TITLE_ID}")
		}
	}
	return nil
}

// words are the words of a name, letters and digits, without the case and the signs between them.
var words = regexp.MustCompile(`[\p{L}\p{N}]+`)

// dlcFolderName is the name of the folder of a DLC: its name without the name of its game in
// front, which made paths longer than many programs of Windows read, or "DLC" when it has none.
// The name of the game is taken away when the DLC starts with all its words, written in any
// case and with any signs between them (KONOSUBA - God's... and KonoSuba God's...), or with at
// least two of them followed by a dash or a colon (WRC Generations The Official Game and WRC
// Generations - Porsche...).
func dlcFolderName(dlcName string, gameName string) string {
	dlcName = strings.TrimSpace(dlcName)
	if dlcName == "" {
		return "DLC"
	}
	dlcWords := words.FindAllStringIndex(dlcName, -1)
	gameWords := words.FindAllString(gameName, -1)
	same := 0
	for same < len(dlcWords) && same < len(gameWords) && strings.EqualFold(dlcName[dlcWords[same][0]:dlcWords[same][1]], gameWords[same]) {
		same++
	}
	if same == 0 || same == len(dlcWords) {
		return dlcName
	}
	rest := dlcName[dlcWords[same-1][1]:]
	separated := strings.IndexAny(strings.TrimLeft(rest, " "), "-–—:|") == 0
	if same < len(gameWords) && (same < 2 || !separated) {
		return dlcName
	}
	if short := strings.Trim(rest, " -–—:|,.·~"); words.MatchString(short) {
		return short
	}
	return dlcName
}

// dlcFileName is the name of a DLC in the name of its file, next to the one of its game: without the
// name of the game in front, also written in another case or with other signs, or when it is another
// name of the game (others), as for a game named by hand (#266). A DLC named as its game keeps its
// name: nothing else would tell it (#279). The name written exactly as the one of the game is left to
// applyTemplate, which takes it away.
func dlcFileName(dlcName string, gameName string, others []string) string {
	dlcName = strings.TrimSpace(dlcName)
	if dlcName == "" || gameName != "" && strings.Contains(dlcName, gameName) {
		return dlcName
	}
	dlcWords := words.FindAllString(dlcName, -1)
	for _, name := range append([]string{gameName}, others...) {
		gameWords := words.FindAllString(name, -1)
		if len(gameWords) == 0 {
			continue
		}
		if slices.EqualFunc(dlcWords, gameWords, strings.EqualFold) {
			return dlcName
		}
		if short := dlcFolderName(dlcName, name); short != dlcName {
			return short
		}
	}
	return dlcName
}

var (
	// the name of a DLC in brackets after the one of its game, as in {TITLE_NAME} ({DLC_NAME})
	dlcInBrackets = regexp.MustCompile(`\{` + settings.TEMPLATE_TITLE_NAME + `\}\s*[\[(<]\{` + settings.TEMPLATE_DLC_NAME + `\}`)
	// what may have changed since the file was named: its region goes with the name in the titles
	// database, and its size with a compression
	looseFields = []string{settings.TEMPLATE_REGION, settings.TEMPLATE_LANGUAGE, settings.TEMPLATE_MODIFIED,
		settings.TEMPLATE_SIZE_GB, settings.TEMPLATE_SIZE_MB}
	looseInBrackets = regexp.MustCompile(` ?\\[\[(]` + looseMark + `\\[\])]`)
	// what the other fields write, which may be where another template has the name of the DLC: a region,
	// languages as No-Intro writes them, a version, a size, a type, or a mark
	otherField = regexp.MustCompile(`^(?:[A-Z]{2}|[A-Z][a-z](?:-[A-Za-z]+)?(?:[,+][A-Z][a-z](?:-[A-Za-z]+)?)*|(?i:v[\d.]+|[\d.,]+ ?[KMGT]i?B|` +
		`USA|EUR|JPN|World|Europe|Japan|Asia|Base|App|Upd|Update|DLC|Modified))$`)
)

// looseMark and nameMark stand in a name for what a field of its template wrote.
const (
	looseMark = "AnyTextOfThisField"
	nameMark  = "NameOfThisContent"
)

// dlcNameOfFile is the name of a DLC its file has already, written by the same template, when the
// template would write none now: the titles database has no name for it, or one the names for the
// Switch cannot write. Without it, Organize would take that name away (#279). "" when there is none.
func dlcNameOfFile(options settings.OrganizeOptions, fileName string, templateData map[string]string) string {
	template := fileNameTemplate(options, "DLC")
	if !options.RenameFiles || !strings.Contains(template, "{"+settings.TEMPLATE_DLC_NAME+"}") {
		return ""
	}
	data := maps.Clone(templateData)
	written := func(name string) string {
		data[settings.TEMPLATE_DLC_NAME] = name
		return applyTemplate(data, fileStyleOf(options), template, 0)
	}
	without := written("")
	if written(templateData[settings.TEMPLATE_DLC_NAME]) != without {
		return ""
	}
	before, after, found := strings.Cut(written(nameMark), nameMark)
	if !found {
		return ""
	}
	// after the title ID, which tells where the name ends, the other fields may have any text or none
	end := regexp.QuoteMeta(after)
	if id := strings.ToUpper(templateData[settings.TEMPLATE_TITLE_ID]); id != "" && strings.Contains(after, id) {
		for _, field := range looseFields {
			data[field] = looseMark
		}
		_, loose, _ := strings.Cut(written(nameMark), nameMark)
		maps.Copy(data, templateData)
		upTo := strings.Index(after, id) + len(id)
		if _, rest, ok := strings.Cut(loose, id); ok {
			rest = looseInBrackets.ReplaceAllString(regexp.QuoteMeta(rest), `(?: ?[\[(][^\[\]()]*[\])])?`)
			end = regexp.QuoteMeta(after[:upTo]) + strings.ReplaceAll(rest, looseMark, `[^\[\]()]*`)
		}
	}
	// and the number of a name that was taken: "Game (Pack)[ID](1)"
	fit := regexp.MustCompile(`^(.*)` + end + `(?:\(\d+\))?$`).FindStringSubmatch(strings.TrimSuffix(fileName, path.Ext(fileName)))
	if fit == nil {
		return ""
	}
	name := fit[1]
	own, starts := strings.CutPrefix(name, before)
	if !starts {
		// the game has another name now, or another mark in front: what the brackets hold
		if before == "" || !dlcInBrackets.MatchString(template) {
			return ""
		}
		open := strings.LastIndex(name, before[len(before)-1:])
		if open <= 0 {
			return ""
		}
		// the brackets of the name of the game itself, as it is written, are not the ones of its DLC
		if own = name[open+1:]; strings.ContainsAny(own, "[](){}<>") || strings.Contains(strings.ToLower(before), strings.ToLower(name[open:])) {
			return ""
		}
	}
	if own = strings.TrimSpace(own); !hasLetter(own) || otherField.MatchString(own) || written(own) == without {
		return ""
	}
	return own
}

// saidWithDlc are words the word DLC is said with: without it, "Personnage de DLC" would be
// "Personnage de".
var saidWithDlc = func() map[string]bool {
	said := map[string]bool{}
	for _, word := range strings.Fields("a an and the of for from in with to " +
		"de del du des di da do dos das en y e et le la les el los las il lo gli un una une con para por per pour avec " +
		"von vom für mit und der die das dem den ein eine im aus van voor met het een и в с к из для") {
		said[word] = true
	}
	return said
}()

// withoutDlcWord is the name of a DLC without the word DLC, for the name of a file that tells it
// already: "Deluxe Edition DLC" is "Deluxe Edition" (#266). It stays where it goes with the words next
// to it ("DLC de personnages", "DLC-Paket").
func withoutDlcWord(name string) string {
	found := words.FindAllStringIndex(name, -1)
	word := func(i int) string { return name[found[i][0]:found[i][1]] }
	// said tells whether nothing but a space is between two words and one of them is said with DLC
	said := func(i int, next int) bool {
		if i < 0 || next >= len(found) || strings.TrimSpace(name[found[i][1]:found[next][0]]) != "" {
			return false
		}
		return saidWithDlc[strings.ToLower(word(i))] || saidWithDlc[strings.ToLower(word(next))]
	}
	short := name
	for i := len(found) - 1; i >= 0; i-- {
		start, end := found[i][0], found[i][1]
		joined := strings.HasSuffix(name[:start], "-") || strings.HasPrefix(name[end:], "-")
		if !strings.EqualFold(word(i), "DLC") || joined || said(i-1, i) || said(i, i+1) {
			continue
		}
		before, after := short[:start], short[end:]
		if strings.HasPrefix(after, " ") {
			after = strings.TrimLeft(after, " ")
		} else {
			before = strings.TrimRight(before, " ")
		}
		short = before + after
	}
	if short == name {
		return name
	}
	return strings.Trim(emptyBrackets.ReplaceAllString(short, ""), " -–—:|,·~+&")
}

var templateFields = regexp.MustCompile(`\{[A-Z_]+\}`)

// writesDlc tells whether a template of the names of the DLC writes the word DLC itself, by its type
// or as text.
func writesDlc(template string) bool {
	text := strings.ReplaceAll(template, "{"+settings.TEMPLATE_TYPE+"}", "DLC")
	for _, word := range words.FindAllString(templateFields.ReplaceAllString(text, " "), -1) {
		if strings.EqualFold(word, "DLC") {
			return true
		}
	}
	return false
}

// otherGameNames are the names a DLC may call its game by, whatever the one its files take: the one
// of the titles database, and the ones in the language of the names.
func otherGameNames(titlesDB *db.SwitchTitlesDB, language string, title *db.SwitchTitle, v *db.SwitchGameFiles) []string {
	names := []string{}
	if title != nil {
		names = append(names, title.Attributes.Name)
		if titlesDB != nil {
			names = append(names, titlesDB.Localized[language][strings.ToUpper(title.Attributes.Id)].Name)
		}
	}
	return append(names, nameOfFile(v, language))
}

func getDlcName(switchTitle *db.SwitchTitle, file db.SwitchFileInfo) string {
	if switchTitle == nil || file.Metadata == nil {
		return ""
	}
	if dlcAttributes, ok := switchTitle.Dlc[file.Metadata.TitleId]; ok {
		name := dlcAttributes.Name
		name = strings.ReplaceAll(name, "\n", " ")
		return name
	}
	return ""
}

// the languages of the names a game gives itself, in the order they are preferred for its
// folder and file names
var (
	latinTitleLanguages = []string{"AmericanEnglish", "BritishEnglish", "Spanish", "LatinAmericanSpanish", "French",
		"CanadianFrench", "German", "Italian", "Dutch", "Portuguese", "Russian"}
	asianTitleLanguages = []string{"Japanese", "Korean", "Chinese", "Taiwanese"}
)

// realName tells a name from a placeholder such as "-" of some entries of the titles database.
func realName(name string) bool {
	return strings.Trim(name, " -_.?·") != ""
}

// gameName is the name of a game in the names of its files and folders: the one the user gave
// it by hand, else the one of the titles database or of its own files (see getTitleName).
func gameName(titlesDB *db.SwitchTitlesDB, key string, title *db.SwitchTitle, local *db.SwitchGameFiles) string {
	if edited, ok := titlesDB.EditedTitle(strings.ToUpper(key) + "000"); ok && realName(edited.Name) {
		return strings.TrimSpace(edited.Name)
	}
	return getTitleName(title, local)
}

// localizedName is the name of a game or DLC in the language Organize writes the names in, "" with
// none chosen or known. The name given to a game by hand comes first, as in every language.
func localizedName(titlesDB *db.SwitchTitlesDB, language string, titleId string) string {
	if language == "" {
		return ""
	}
	title, ok := titlesDB.LocalizedTitle(language, titleId)
	if !ok || !realName(title.Name) {
		return ""
	}
	return strings.Join(strings.Fields(title.Name), " ")
}

// nameInLanguage is the name of a game in the language Organize writes the names in, the one its page
// shows in that language: given by hand, of the titles database, or else the one the game gives itself
// in it, when the names of the game files are asked for or the usual one is in Asian characters.
// "" with no language chosen or no name in it.
func nameInLanguage(titlesDB *db.SwitchTitlesDB, options settings.OrganizeOptions, key string, title *db.SwitchTitle, v *db.SwitchGameFiles) string {
	language := options.NameLanguage
	if name := localizedName(titlesDB, language, key+"000"); name != "" || language == "" {
		return name
	}
	if options.NamesOfFiles || title != nil && !fitsLanguage(language, title.Attributes.Name) {
		return nameOfFile(v, language)
	}
	return ""
}

// fitsLanguage tells whether a name can be read in a language: one in Asian characters only in
// Japanese, Korean and Chinese.
func fitsLanguage(language string, name string) bool {
	switch language {
	case "ja", "ko", "zh":
		return true
	}
	return !cjk.MatchString(name)
}

// nameOfFile is the name a game gives itself in a language of the interface, "" when it has none.
func nameOfFile(v *db.SwitchGameFiles, language string) string {
	nacp := GameNacp(v)
	if nacp == nil {
		return ""
	}
	for _, titleLanguage := range switchfs.TitleLanguages(language) {
		if name := nacp.TitleName[titleLanguage].Title; realName(name) && fitsLanguage(language, name) {
			return strings.Join(strings.Fields(name), " ")
		}
	}
	return ""
}

// GameNacp is the control data of a game, with the names it gives itself: the one of its file, or
// of its newest update that has one.
func GameNacp(v *db.SwitchGameFiles) *switchfs.Nacp {
	if v == nil {
		return nil
	}
	if v.File.Metadata != nil && v.File.Metadata.Ncap != nil {
		return v.File.Metadata.Ncap
	}
	versions := sortedIntKeys(v.Updates)
	for i := len(versions) - 1; i >= 0; i-- {
		if metadata := v.Updates[versions[i]].Metadata; metadata != nil && metadata.Ncap != nil {
			return metadata.Ncap
		}
	}
	return nil
}

func getTitleName(switchTitle *db.SwitchTitle, v *db.SwitchGameFiles) string {
	if switchTitle != nil && !realName(switchTitle.Attributes.Name) {
		switchTitle = nil
	}
	if switchTitle != nil && switchTitle.Attributes.Name != "" {
		res := cjk.FindAllString(switchTitle.Attributes.Name, -1)
		if len(res) == 0 {
			return switchTitle.Attributes.Name
		}
	}

	// the name the game gives itself: in English first, then in another language written in
	// Latin letters, then the name of the titles database in Asian characters, then the
	// game's own in Japanese, Korean or Chinese, before the name of the file
	var nacp map[string]switchfs.NacpTitle
	if v != nil && v.File.Metadata != nil && v.File.Metadata.Ncap != nil {
		nacp = v.File.Metadata.Ncap.TitleName
	}
	for _, language := range latinTitleLanguages {
		if name := strings.TrimSpace(nacp[language].Title); realName(name) {
			return name
		}
	}
	if switchTitle != nil && strings.TrimSpace(switchTitle.Attributes.Name) != "" {
		return switchTitle.Attributes.Name
	}
	for _, language := range asianTitleLanguages {
		if name := strings.TrimSpace(nacp[language].Title); realName(name) {
			return name
		}
	}

	//for non eshop games (cartridge only), grab the name from the file
	if v != nil && v.File.ExtendedInfo.FileName != "" {
		name := db.ParseTitleNameFromFileName(v.File.ExtendedInfo.FileName)
		// a name without [TitleID] is the whole file name: without its extension, or the
		// folder of the game would be named like the file and could not be made next to it
		if name == v.File.ExtendedInfo.FileName {
			name = strings.TrimSuffix(name, filepath.Ext(name))
		}
		if name = strings.TrimSpace(name); name != "" {
			return name
		}
	}

	return "Unknown Title"
}

// maxNameBytes is the longest file or folder name written, measured as the disk keeps it (see
// NameBytes): Linux file systems take 255 bytes, and a hidden temporary copy (".name.tmp")
// needs a few more.
const maxNameBytes = 240

func getFolderName(options settings.OrganizeOptions, templateData map[string]string) string {
	template := options.FolderNameTemplate
	// folders by ID name the game folder by its ID too
	if options.FoldersWithIds && !strings.Contains(template, "{"+settings.TEMPLATE_TITLE_ID+"}") {
		template += " [{" + settings.TEMPLATE_TITLE_ID + "}]"
	}
	return fittingTemplate(templateData, styleOf(options), template, 0, maxNameBytes)
}

func getFileName(options settings.OrganizeOptions, originalName string, templateData map[string]string, nameTry int) string {
	if !options.RenameFiles {
		return originalName
	}
	// a name the user gave, with the title ID in it, stays; a second try takes the template
	if options.KeepNamesWithId && nameTry == 0 && hasTitleId(originalName, templateData[settings.TEMPLATE_TITLE_ID]) {
		return originalName
	}
	ext := path.Ext(originalName)
	result := fittingTemplate(templateData, fileStyleOf(options), fileNameTemplate(options, templateData[settings.TEMPLATE_TYPE]), nameTry, maxNameBytes-len(ext))
	return result + ext
}

// fileNameTemplate is the template of the names of the files of a kind (the TYPE of the
// template: BASE, UPD or DLC): its own one when given, else the one of every file (#253).
func fileNameTemplate(options settings.OrganizeOptions, kind string) string {
	template := ""
	switch kind {
	case "BASE":
		template = options.BaseFileNameTemplate
	case "UPD":
		template = options.UpdateFileNameTemplate
	case "DLC":
		template = options.DlcFileNameTemplate
	}
	if strings.TrimSpace(template) == "" {
		return options.FileNameTemplate
	}
	return template
}

// dlcNumber is the number of a DLC among the ones of its game: its title ID is the one of the
// game with 0x1000 added and the number, 1 for the first. "" when id is not one.
func dlcNumber(id string) string {
	value, err := strconv.ParseUint(id, 16, 64)
	if err != nil || value&0x1000 == 0 || value&0xFFF == 0 {
		return ""
	}
	return strconv.FormatUint(value&0xFFF, 10)
}

// hasTitleId tells whether a file name has the title ID id in brackets, in any case.
func hasTitleId(name string, id string) bool {
	return id != "" && strings.Contains(strings.ToUpper(name), "["+strings.ToUpper(id)+"]")
}

// fittingTemplate is applyTemplate shortened to budget bytes: the names of the DLC and of
// the game are cut, on a character boundary, never the title ID or the version that
// identify the file.
func fittingTemplate(templateData map[string]string, style nameStyle, template string, nameTry int, budget int) string {
	result := applyTemplate(templateData, style, template, nameTry)
	if NameBytes(result) <= budget {
		return result
	}
	data := maps.Clone(templateData)
	if !style.whole {
		// shortened once, with the whole name of its game
		data[settings.TEMPLATE_DLC_NAME] = shortDlcName(strings.TrimSpace(data[settings.TEMPLATE_DLC_NAME]), templateData, style, template)
		style.whole = true
	}
	dlcName := data[settings.TEMPLATE_DLC_NAME]
	cut := func(key string, less int) {
		runes := []rune(data[key])
		data[key] = strings.TrimSpace(string(runes[:len(runes)-min(less, len(runes))]))
		result = applyTemplate(data, style, template, nameTry)
	}
	for _, key := range []string{settings.TEMPLATE_DLC_NAME, settings.TEMPLATE_TITLE_NAME} {
		for NameBytes(result) > budget && data[key] != "" {
			// a few characters at a time: names made safe change length
			cut(key, max((NameBytes(result)-budget+2)/3, 1))
		}
	}
	if words.MatchString(data[settings.TEMPLATE_DLC_NAME]) || !words.MatchString(dlcName) || !strings.Contains(template, "{"+settings.TEMPLATE_DLC_NAME+"}") {
		return result
	}
	// a long name of the game took the place of the one of its DLC, which would look like any other
	// of the game: the longest of the two gives room (#279)
	data[settings.TEMPLATE_TITLE_NAME], data[settings.TEMPLATE_DLC_NAME] = templateData[settings.TEMPLATE_TITLE_NAME], dlcName
	result = applyTemplate(data, style, template, nameTry)
	for NameBytes(result) > budget {
		key := settings.TEMPLATE_TITLE_NAME
		if NameBytes(data[settings.TEMPLATE_DLC_NAME]) > NameBytes(data[key]) {
			key = settings.TEMPLATE_DLC_NAME
		}
		if data[key] == "" {
			break
		}
		cut(key, 1)
	}
	return result
}

// windowsReserved are names Windows does not allow, with or without an extension.
var windowsReserved = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true}

// avoidReserved adds an underscore to a name Windows does not allow (such as "Con").
func avoidReserved(name string) string {
	stem, rest, _ := strings.Cut(name, ".")
	if windowsReserved[strings.ToUpper(strings.TrimSpace(stem))] {
		if rest == "" && !strings.Contains(name, ".") {
			return stem + "_"
		}
		return stem + "_." + rest
	}
	return name
}

// fileTemplateData puts in the data of a template what tells the file itself: the titles of
// each kind it holds, as 1G+1U+2D (a SuperNSP holds several, a file of its own one), and its
// size in decimal GB and MB, rounded half up.
func fileTemplateData(templateData map[string]string, v *db.SwitchGameFiles, file db.ExtendedFileInfo) {
	games, updates, dlcs := 0, 0, 0
	if v.BaseExist && v.File.ExtendedInfo == file {
		games++
	}
	for _, update := range v.Updates {
		if update.ExtendedInfo == file {
			updates++
		}
	}
	for _, dlc := range v.Dlc {
		if dlc.ExtendedInfo == file {
			dlcs++
		}
	}
	templateData[settings.TEMPLATE_PACKAGE_CONTENTS] = switchfs.PackageContents(games, updates, dlcs)
	templateData[settings.TEMPLATE_SIZE_GB], templateData[settings.TEMPLATE_SIZE_MB] = "", ""
	if !file.IsDir {
		templateData[settings.TEMPLATE_SIZE_GB], templateData[settings.TEMPLATE_SIZE_MB] = switchfs.SizeGB(file.Size), switchfs.SizeMB(file.Size)
	}
}

// nameStyle is how the names made from the templates are written: as the names for the Switch
// (ASCII only), with their colons kept as a sign Windows takes (#254), and with the whole name of a
// DLC instead of the short one (#279).
type nameStyle struct {
	safe   bool
	colons bool
	whole  bool
}

func styleOf(options settings.OrganizeOptions) nameStyle {
	return nameStyle{safe: options.SwitchSafeFileNames, colons: options.KeepColons}
}

// fileStyleOf is the style of the names of the files. The folders always have the short name of a DLC,
// which keeps their paths short.
func fileStyleOf(options settings.OrganizeOptions) nameStyle {
	style := styleOf(options)
	style.whole = options.WholeDlcNames
	return style
}

// keepsColons tells whether the colons stay: the names for the Switch keep ASCII only.
func (s nameStyle) keepsColons() bool {
	return s.colons && !s.safe
}

// modifierColon is the colon of the names with KeepColons: U+A789, which looks like a colon and
// which Windows takes in a name.
const modifierColon = "\uA789"

func applyTemplate(templateData map[string]string, style nameStyle, template string, nameTry int) string {
	titleName := templateData[settings.TEMPLATE_TITLE_NAME]
	if style.safe {
		// each on its own: a DLC in Japanese takes no dash away from the name of its game
		template, titleName = plainDashes(template), plainDashes(titleName)
	}
	result := strings.ReplaceAll(template, "{"+settings.TEMPLATE_TITLE_NAME+"}", titleName)
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_TITLE_ID+"}", strings.ToUpper(templateData[settings.TEMPLATE_TITLE_ID]))
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_VERSION+"}", templateData[settings.TEMPLATE_VERSION])
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_TYPE+"}", templateData[settings.TEMPLATE_TYPE])
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_VERSION_TXT+"}", templateData[settings.TEMPLATE_VERSION_TXT])
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_REGION+"}", templateData[settings.TEMPLATE_REGION])
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_LANGUAGE+"}", templateData[settings.TEMPLATE_LANGUAGE])
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_PACKAGE_CONTENTS+"}", templateData[settings.TEMPLATE_PACKAGE_CONTENTS])
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_SIZE_GB+"}", templateData[settings.TEMPLATE_SIZE_GB])
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_SIZE_MB+"}", templateData[settings.TEMPLATE_SIZE_MB])
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_DLC_NUMBER+"}", templateData[settings.TEMPLATE_DLC_NUMBER])
	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_MODIFIED+"}", templateData[settings.TEMPLATE_MODIFIED])

	dlcName := strings.TrimSpace(templateData[settings.TEMPLATE_DLC_NAME])
	if !style.whole {
		dlcName = shortDlcName(dlcName, templateData, style, template)
	}
	if style.safe {
		dlcName = plainDashes(dlcName)
	}

	result = strings.ReplaceAll(result, "{"+settings.TEMPLATE_DLC_NAME+"}", dlcName)
	result = strings.ReplaceAll(result, "[]", "")
	result = strings.ReplaceAll(result, "()", "")
	result = strings.ReplaceAll(result, "<>", "")

	result = strings.TrimSuffix(result, ".")

	if nameTry > 0 {
		result = result + "(" + strconv.Itoa(nameTry) + ")"
	}

	if style.safe {
		result = safeName(result)
	} else if style.keepsColons() {
		result = strings.ReplaceAll(result, ":", modifierColon)
	}

	result = whitespace.ReplaceAllString(result, " ")

	result = strings.TrimSpace(result)
	result = folderIllegalCharsRegex.ReplaceAllString(result, "")
	// names such as ".." or "." would point outside the folder of the game
	result = strings.Trim(result, ". ")
	if result == "" {
		result = "_"
	}
	return avoidReserved(result)
}

// shortDlcName is the name of a DLC without the one of its game, written exactly, nor the word DLC when
// the template writes it. One with nothing but the name of its game stays whole (#279).
func shortDlcName(whole string, templateData map[string]string, style nameStyle, template string) string {
	titleName := templateData[settings.TEMPLATE_TITLE_NAME]
	dlcName := strings.Replace(whole, titleName, "", 1)
	if style.safe {
		dlcName = withoutGameName(whole, titleName)
	}
	dlcName = strings.TrimSpace(dlcName)
	dlcName = strings.TrimPrefix(dlcName, "-")
	dlcName = strings.TrimSpace(dlcName)
	// "Game: Pack" is "Pack". No file name takes the colon, but the space next to it would stay
	// ("Game ( Pack)"), or a loose "꞉" when the colons stay
	dlcName = strings.Trim(dlcName, signsLeftOut+" ")
	if !words.MatchString(dlcName) && words.MatchString(whole) {
		dlcName = strings.Trim(whole, " -–—:|")
	}
	if templateData[settings.TEMPLATE_TYPE] == "DLC" && writesDlc(template) {
		short := withoutDlcWord(dlcName)
		written := short
		if style.safe {
			written = safeName(short)
		}
		// a number alone tells little, and looks like the one of a copy: "DLC 1" stays
		if hasLetter(written) || !words.MatchString(written) {
			dlcName = short
		}
	}
	return dlcName
}

// withoutGameName is the name of a DLC without the one of its game nor the long dash between both,
// which the names for the Switch would write as a loose "-": "Game – Pack" and "Pack – Game" are
// "Pack". The dashes around a name go together ("Game –Pack–"), the ones of the DLC itself stay.
func withoutGameName(dlcName string, gameName string) string {
	before, after, found := strings.Cut(dlcName, gameName)
	if gameName == "" || !found {
		before, after, found = "", dlcName, false
	}
	// the names for the Switch leave the marks out: "Game™ – Pack"
	first, last := strings.TrimSpace(before), strings.TrimSpace(strings.TrimLeft(after, "™®©"))
	if first != "" && last != "" {
		return before + after
	}
	if first != "" {
		if name := strings.TrimRight(first, LongDashes); strings.TrimSpace(name) != name {
			return strings.TrimSpace(name)
		}
		return first
	}
	name := strings.TrimLeft(last, LongDashes)
	if spaced := strings.TrimSpace(name); name == last || spaced != name {
		return spaced
	}
	if !found {
		return last
	}
	if open := strings.TrimRight(name, LongDashes); strings.TrimSpace(open) == open {
		return open
	}
	return name
}

// safeName is a name as the names for the Switch write it: in romaji and in ASCII only (á, é, í, ó and
// ú stay, any other letter goes without its accent), without
// the spaces the kanji it drops leave inside brackets, nor the brackets they leave empty
// ("( serekushon 1)" is "(serekushon 1)", "( )" goes).
func safeName(name string) string {
	name = plainLetters(romaji(plainDashes(name)))
	name = strings.Join(nonAscii.FindAllString(name, -1), "")
	for {
		tidy := emptyBrackets.ReplaceAllString(bracketInnerSpace.ReplaceAllString(name, "$1$2"), "")
		if tidy == name {
			return name
		}
		name = tidy
	}
}

// the small kana, which the romaji joins to the kana before them
const smallKana = "ぁぃぅぇぉっゃゅょゎゕゖァィゥェォッャュョヮヵヶ"

var (
	smallVowels       = map[rune]string{'ぁ': "a", 'ぃ': "i", 'ぅ': "u", 'ぇ': "e", 'ぉ': "o", 'ァ': "a", 'ィ': "i", 'ゥ': "u", 'ェ': "e", 'ォ': "o"}
	smallY            = map[rune]string{'ゃ': "ya", 'ゅ': "yu", 'ょ': "yo", 'ャ': "ya", 'ュ': "yu", 'ョ': "yo"}
	bracketInnerSpace = regexp.MustCompile(`([(\[<])\s+|\s+([)\]>])`)
	emptyBrackets     = regexp.MustCompile(`\(\s*\)|\[\s*\]|<\s*>`)
	// the small tsu as nihongo writes it, <se.hold>, before the consonant it doubles; and the
	// other small kana it does not know, as <ku.>
	romajiHold = regexp.MustCompile(`<([a-z]+)\.hold>([b-df-hj-np-tv-z]?)`)
	romajiOdd  = regexp.MustCompile(`<([a-z]+)\.[a-z]*>`)
)

// romaji is nihongo.RomajiString with its small kana mended. It drops the character after a
// small kana it joins to the kana before (セレクション1 was "serekusho 1", しょうねん "shonen"), so
// it is given the text in pieces that end at a small kana. It writes the small tsu as <se.hold>
// (セット is "setto" here) and a small vowel as a dash (ファイ was "fu-i", here "fai").
func romaji(s string) string {
	runes := []rune(s)
	var out strings.Builder
	for start := 0; start < len(runes); {
		end := start
		for end < len(runes)-1 && !strings.ContainsRune(smallKana, runes[end]) {
			end++
		}
		end++
		piece := runes[start:end]
		start = end
		text := nihongo.RomajiString(string(piece))
		joined := len(piece) >= 2 && strings.ContainsRune(smallKana, piece[len(piece)-1]) && isKana(piece[len(piece)-2])
		if joined {
			text = mendSmallKana(text, nihongo.RomajiString(string(piece[len(piece)-2])), piece[len(piece)-1])
		}
		out.WriteString(text)
		// nihongo puts a space between kana and other characters, here between the pieces too
		if start < len(runes) && joined != isKana(runes[start]) {
			out.WriteByte(' ')
		}
	}
	return romajiOdd.ReplaceAllString(romajiHold.ReplaceAllString(out.String(), "$1$2$2"), "$1")
}

// mendSmallKana writes again a kana and the small kana nihongo joined to it at the end of text:
// nihongo writes a small vowel as a dash (ファ "fu-") and drops the y of a small ya, yu or yo
// after a consonant other than sh and ch (キャ "ka", ジャ "za").
func mendSmallKana(text, kana string, small rune) string {
	if vowel, ok := smallVowels[small]; ok {
		stem, found := strings.CutSuffix(text, kana+"-")
		switch {
		case !found:
			return text
		case kana == "u":
			return stem + "w" + vowel
		case kana == "i":
			return stem + "y" + vowel
		case len(kana) == 1:
			return stem + kana + vowel
		}
		return stem + kana[:len(kana)-1] + vowel
	}
	y, ok := smallY[small]
	if !ok || len(kana) < 2 || kana == "shi" || kana == "chi" {
		return text
	}
	stem, found := strings.CutSuffix(text, kana[:len(kana)-1]+y[1:])
	switch {
	case !found:
		return text
	case kana == "zi":
		return stem + "j" + y[1:]
	}
	return stem + kana[:len(kana)-1] + y
}

// isKana tells whether nihongo writes a character in romaji.
func isKana(r rune) bool {
	return nihongo.RomajiString(string(r)) != string(r)
}

// asciiFallbackName is the name of a game whose name has no letter for the Switch: the one in
// its file name when it has some, else Unknown Title.
func asciiFallbackName(v *db.SwitchGameFiles) string {
	if v != nil && v.File.ExtendedInfo.FileName != "" {
		name := db.ParseTitleNameFromFileName(v.File.ExtendedInfo.FileName)
		if name == v.File.ExtendedInfo.FileName {
			name = strings.TrimSuffix(name, filepath.Ext(name))
		}
		if name = strings.TrimSpace(safeName(name)); hasLetter(name) {
			return name
		}
	}
	return "Unknown Title"
}

// hasLetter tells whether a name has a letter: a name of numbers only, such as the "4" left of
// a Chinese name, says nothing of its game.
func hasLetter(name string) bool {
	for _, r := range name {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// RemoveFiles deletes the given files, each with its reason, refusing files that changed
// since the last scan. With dryRun the deletions are only planned.
func RemoveFiles(files []db.ExtendedFileInfo, reasons []string, dryRun bool, discard Discard) []Operation {
	ops := newFileOperations(dryRun)
	if discard != nil {
		ops.discard = discard
	}
	for i, file := range files {
		ops.remove(file, reasons[i])
	}
	return ops.operations
}
