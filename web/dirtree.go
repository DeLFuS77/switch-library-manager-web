package web

import (
	"errors"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// a folder changed this recently, or with files written this recently, is read file by file
// at every check, so a file still being copied is noticed while it grows
const hotFolderPeriod = 10 * time.Minute

// dirTree remembers the folders of the library. Adding, removing or renaming a file changes
// the modification time of its folder, so a check only asks each folder for its time and
// reads again the folders that changed. With tens of thousands of files that is a fraction
// of the disk access of reading every file each time.
type dirTree struct {
	mutex sync.Mutex
	dirs  map[string]*dirInfo
	// how many folders were read file by file at the last check, for tests
	lastRead int
	// the folders found by the last check whose files do not count: by their name, by the file in
	// them, or as they may not be read
	leftOut []string
}

type dirInfo struct {
	modTime  int64
	subdirs  []string
	files    uint64
	hotUntil time.Time
	// the folder holds the file that leaves it out of the scan (settings.SKIP_MARKER)
	marked bool
	// the folder may not be read
	closed bool
}

func newDirTree() *dirTree {
	return &dirTree{dirs: map[string]*dirInfo{}}
}

// refresh checks the folders and returns a fingerprint of all their files, which changes
// when a file is added, removed, renamed or rewritten, and the folders found. The folders the
// scan leaves out (exclude, see settings.ExcludedFolder, or with settings.SKIP_MARKER in them)
// are left out too: what changes in them is no reason to scan. Putting or removing the file
// changes the folder, and its files then count or no longer do.
func (t *dirTree) refresh(roots []string, exclude []string) (uint64, []string) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	now := time.Now()
	visited := map[string]bool{}
	var sum, xor, count uint64
	read := 0
	leftOut := []string{}

	var visit func(dir string, chosen bool)
	visit = func(dir string, chosen bool) {
		if visited[dir] {
			return
		}
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			// unreadable folders are skipped, like the scan does
			return
		}
		visited[dir] = true
		known := t.dirs[dir]
		modTime := info.ModTime().UnixNano()
		if known == nil || known.modTime != modTime || now.Before(known.hotUntil) {
			known = readDir(dir, modTime, now)
			t.dirs[dir] = known
			read++
		}
		// a folder left out by the file in it, below a folder chosen, is no reason to scan
		if known.marked && !chosen {
			leftOut = append(leftOut, dir)
			return
		}
		if known.closed {
			leftOut = append(leftOut, dir)
		}
		// only files count: an empty folder is no reason to scan
		if known.files != 0 {
			entry := mix(hashString(dir) ^ known.files)
			sum += entry
			xor ^= entry
			count++
		}
		for _, sub := range known.subdirs {
			if settings.ExcludedFolder(exclude, filepath.Base(sub)) {
				leftOut = append(leftOut, sub)
				continue
			}
			visit(sub, false)
		}
	}
	for _, root := range roots {
		visit(filepath.Clean(root), true)
	}
	// folders that disappeared are forgotten
	for dir := range t.dirs {
		if !visited[dir] {
			delete(t.dirs, dir)
		}
	}
	t.lastRead, t.leftOut = read, leftOut
	dirs := make([]string, 0, len(visited))
	for dir := range visited {
		dirs = append(dirs, dir)
	}
	return sum ^ (xor * 0x9e3779b97f4a7c15) ^ count, dirs
}

// looseFingerprint is the fingerprint of the games right in a folder, 0 without any. Nothing else
// in it counts: at the top of a drive the system writes its own files all the time.
func looseFingerprint(folder string) uint64 {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return 0
	}
	var sum, xor uint64
	for _, entry := range entries {
		if entry.IsDir() || !db.IsLooseGame(entry.Name()) {
			continue
		}
		if info, err := entry.Info(); err == nil {
			value := fileFingerprint(info)
			sum += value
			xor ^= value
		}
	}
	if sum == 0 && xor == 0 {
		return 0
	}
	return mix(hashString(filepath.Clean(folder)) ^ sum ^ (xor * 0x9e3779b97f4a7c15))
}

// fileFingerprint changes when a file is renamed or rewritten.
func fileFingerprint(info os.FileInfo) uint64 {
	return mix(hashString(info.Name() + "\x00" + strconv.FormatInt(info.Size(), 10) + "\x00" + strconv.FormatInt(info.ModTime().UnixNano(), 10)))
}

// readDir lists a folder: its sub-folders and a fingerprint of its files.
func readDir(dir string, modTime int64, now time.Time) *dirInfo {
	result := &dirInfo{modTime: modTime}
	if now.Sub(time.Unix(0, modTime)) < hotFolderPeriod {
		result.hotUntil = now.Add(hotFolderPeriod)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		result.closed = errors.Is(err, fs.ErrPermission)
		return result
	}
	var sum, xor uint64
	files := 0
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			// the files waiting in the quarantine are not the library's
			if entry.Name() != db.QUARANTINE_FOLDER {
				result.subdirs = append(result.subdirs, path)
			}
			continue
		}
		if settings.IsSkipMarker(entry.Name()) {
			result.marked = true
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) < hotFolderPeriod {
			result.hotUntil = now.Add(hotFolderPeriod)
		}
		value := fileFingerprint(info)
		sum += value
		xor ^= value
		files++
	}
	if files > 0 {
		// never 0, which stands for a folder without files
		result.files = (sum ^ (xor * 0x9e3779b97f4a7c15) ^ uint64(files)) | 1
	}
	return result
}

func hashString(text string) uint64 {
	hash := fnv.New64a()
	hash.Write([]byte(text))
	return hash.Sum64()
}

// mix spreads the bits, so values with similar hashes do not cancel out when combined
func mix(value uint64) uint64 {
	value ^= value >> 33
	value *= 0xff51afd7ed558ccd
	value ^= value >> 33
	return value
}
