package db

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// A disk or a network share that is not mounted leaves, very often, the folder it is mounted on:
// there, and empty (the volume of a container, the mount point of a NAS). Read as it is, every
// game of the library would count as deleted, and as new once the disk is back.

// EmptiedFolder is a folder of the library with nothing in it that had files in the last scan.
type EmptiedFolder struct {
	Folder string
	// the files the last scan found in it that are nowhere to be seen
	Files int
}

// EmptiedError ends a scan that found folders of the library emptied: the library stays as it was.
type EmptiedError struct{ Folders []EmptiedFolder }

func (e *EmptiedError) Error() string {
	told := []string{}
	for _, emptied := range e.Folders {
		told = append(told, fmt.Sprintf("the library folder %s is empty and it had %d files, is its disk connected?", emptied.Folder, emptied.Files))
	}
	return strings.Join(told, "; ")
}

// removedFiles are the files the app itself took off the folders since the last scan.
type removedFiles struct {
	mutex sync.Mutex
	paths map[string]bool
}

// NoteRemoved tells that the app deleted a file of the library (or the folder of a split one): a
// folder left empty by it is empty for good.
func (ldb *LocalSwitchDBManager) NoteRemoved(path string) {
	ldb.removed.mutex.Lock()
	defer ldb.removed.mutex.Unlock()
	if ldb.removed.paths == nil {
		ldb.removed.paths = map[string]bool{}
	}
	ldb.removed.paths[filepath.Clean(path)] = true
}

func (r *removedFiles) list() []string {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	return slices.Collect(maps.Keys(r.paths))
}

// forget takes out the files a scan saw gone, not the ones deleted while it ran.
func (r *removedFiles) forget(paths []string) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	for _, path := range paths {
		delete(r.paths, path)
	}
}

// emptied are the folders with nothing in them that had files in the last scan, when some of
// those were not deleted by the app (removed) nor are found now in another folder, as the files
// Organize moves are, by their size.
func (ldb *LocalSwitchDBManager) emptied(folders []string, found []ExtendedFileInfo, removed []string) []EmptiedFolder {
	empty := []string{}
	for _, folder := range folders {
		if nothingIn(folder) && (ldb.MayBeEmpty == nil || !ldb.MayBeEmpty(folder)) {
			empty = append(empty, folder)
		}
	}
	var previous []ExtendedFileInfo
	if len(empty) == 0 || ldb.db.GetEntry(DB_TABLE_LOCAL_LIBRARY, "files", &previous) != nil {
		return nil
	}
	// the files that are new in the other folders, by their size
	arrived := map[int64]int{}
	for _, file := range found {
		arrived[file.Size]++
	}
	for _, file := range previous {
		if len(filesIn([]ExtendedFileInfo{file}, empty)) == 0 {
			arrived[file.Size]--
		}
	}
	emptied := []EmptiedFolder{}
	for _, folder := range empty {
		missing := 0
		for _, file := range filesIn(previous, []string{folder}) {
			switch {
			case slices.Contains(removed, filepath.Clean(fullPath(file))) || len(filesIn([]ExtendedFileInfo{file}, removed)) > 0:
			case arrived[file.Size] > 0:
				arrived[file.Size]--
			default:
				missing++
			}
		}
		if missing > 0 {
			emptied = append(emptied, EmptiedFolder{Folder: filepath.Clean(folder), Files: missing})
		}
	}
	return emptied
}

// nothingIn tells a folder that can be read and has nothing in it but files of the system.
func nothingIn(folder string) bool {
	entries, err := os.ReadDir(folder)
	return err == nil && !slices.ContainsFunc(entries, func(entry os.DirEntry) bool { return !SystemFile(entry) })
}
