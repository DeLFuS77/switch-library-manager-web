//go:build windows

package web

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/fsnotify/fsnotify"
	"golang.org/x/sys/windows"
)

// a folder is watched with all in it, so one made in it needs nothing
const wholeTrees = true

const (
	// a share takes no more than this at once
	notifyBufferSize = 64 << 10
	// what fsnotify asks Windows for
	notifyChanges = windows.FILE_NOTIFY_CHANGE_FILE_NAME | windows.FILE_NOTIFY_CHANGE_DIR_NAME | windows.FILE_NOTIFY_CHANGE_LAST_WRITE
	// the part of a change before the name (FILE_NOTIFY_INFORMATION)
	notifyHeader = 12
)

// notifyCloseWait is how long Remove and Close wait for Windows to give a folder back.
const notifyCloseWait = 2 * time.Second

// folderNotifier tells what changes in the folders of the library. Windows refuses to rename a
// folder while one below it is open, and fsnotify opens each one: with the library watched, the
// Explorer could not rename the folder of a game with folders in it. Here each folder of the
// settings is opened once, and tells of all in it; what does not count is left out as it comes.
//
// Each folder has its own reader, and nothing waits for one that waits to be read: a watcher that
// did stopped for good.
type folderNotifier struct {
	Events chan fsnotify.Event
	Errors chan error

	counted atomic.Pointer[countedFolders]
	mutex   sync.Mutex
	trees   map[string]*watchedTree
}

func newFolderNotifier() (*folderNotifier, error) {
	return &folderNotifier{Events: make(chan fsnotify.Event), Errors: make(chan error), trees: map[string]*watchedTree{}}, nil
}

// countedFolders tells what counts of all that changes in the folders open. It never changes once
// learned: the readers use it while the watcher checks the folders.
type countedFolders struct {
	// the folders chosen, that count with all in them
	roots []string
	// the inbox when only its loose games count, "" otherwise
	flat    string
	exclude []string
	// the folders the last check left out (see dirTree), by process.PathKey
	leftOut map[string]bool
}

// learn takes what the last check of the folders found.
func (n *folderNotifier) learn(roots []string, exclude []string, flat string, leftOut []string) {
	counted := &countedFolders{flat: flat, exclude: slices.Clone(exclude), leftOut: map[string]bool{}}
	for _, root := range roots {
		if root = filepath.Clean(root); !counted.chosen(root) {
			counted.roots = append(counted.roots, root)
		}
	}
	for _, dir := range leftOut {
		counted.leftOut[process.PathKey(dir)] = true
	}
	n.counted.Store(counted)
}

// chosen tells one of the folders chosen.
func (c *countedFolders) chosen(path string) bool {
	return slices.ContainsFunc(c.roots, func(root string) bool { return process.PathKey(root) == process.PathKey(path) })
}

// counts tells whether a change is one of the library, by the path of what changed; deep is
// whether the folder open tells of all in it. Without a disk access: a reader that waits for one
// misses changes. Nothing that is in a folder left out counts, unless a folder chosen is in it too.
// A folder made since the last check counts at once with all in it.
func (c *countedFolders) counts(path string, deep bool) bool {
	if !deep {
		return db.IsLooseGame(filepath.Base(path))
	}
	if c.chosen(path) {
		return true
	}
	if filepath.Base(path) == db.QUARANTINE_FOLDER {
		return false
	}
	parent := filepath.Dir(path)
	for dir := parent; !c.chosen(dir); dir = filepath.Dir(dir) {
		if name := filepath.Base(dir); name == db.QUARANTINE_FOLDER || settings.ExcludedFolder(c.exclude, name) {
			return false
		}
		// the file that leaves a folder out is the one that brings it back
		if c.leftOut[process.PathKey(dir)] && (dir != parent || !settings.IsSkipMarker(filepath.Base(path))) {
			return false
		}
		if filepath.Dir(dir) == dir {
			// in none of the folders chosen
			return false
		}
	}
	return true
}

// idle tells an event that is no news. A folder is told as written when something changes in it,
// which is told too if it counts: with a folder left out it is all that comes. And making or
// removing a folder left out changes nothing.
func (n *folderNotifier) idle(event fsnotify.Event) bool {
	counted := n.counted.Load()
	if counted == nil || counted.chosen(event.Name) {
		return event.Op == fsnotify.Write && isFolder(event.Name)
	}
	if event.Op == fsnotify.Create {
		return settings.ExcludedFolder(counted.exclude, filepath.Base(event.Name)) && isFolder(event.Name)
	}
	// one that is gone by now was a folder at the last check
	return counted.leftOut[process.PathKey(event.Name)] || event.Op == fsnotify.Write && isFolder(event.Name)
}

func isFolder(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

// toWatch are the folders to open, of the ones the last check found: the ones chosen, but for one
// that another tells of already, as it is open below it and would keep the folders between them
// from being renamed. A folder behind a link is not told of by the one the link is in.
func (n *folderNotifier) toWatch(dirs []string) []string {
	counted := n.counted.Load()
	if counted == nil {
		return nil
	}
	found := map[string]bool{}
	for _, dir := range dirs {
		found[process.PathKey(dir)] = true
	}
	folders := []string{}
	for _, root := range counted.roots {
		told := slices.ContainsFunc(counted.roots, func(other string) bool {
			return found[process.PathKey(other)] && db.FolderInsideName(root, other) && !linkBetween(root, other)
		})
		if found[process.PathKey(root)] && !told {
			folders = append(folders, root)
		}
	}
	if counted.flat != "" && found[process.PathKey(counted.flat)] && !counted.chosen(counted.flat) {
		folders = append(folders, counted.flat)
	}
	return folders
}

// linkBetween tells whether the way down from outer to inner goes through a link (a symlink, a
// junction), inner included.
func linkBetween(inner, outer string) bool {
	for dir := inner; process.PathKey(dir) != process.PathKey(outer) && filepath.Dir(dir) != dir; dir = filepath.Dir(dir) {
		if !isFolder(dir) {
			return true
		}
	}
	return false
}

// deep tells whether a folder counts with all in it.
func (n *folderNotifier) deep(path string) bool {
	counted := n.counted.Load()
	return counted == nil || counted.flat == "" || process.PathKey(counted.flat) != process.PathKey(path) || counted.chosen(path)
}

// Add opens a folder and tells what changes in it from then on. It waits for the disk, and never
// for the events to be read.
func (n *folderNotifier) Add(path string) error {
	n.mutex.Lock()
	defer n.mutex.Unlock()
	if tree := n.trees[path]; tree != nil {
		if !tree.over() {
			return nil
		}
		delete(n.trees, path)
	}
	tree := &watchedTree{path: path, deep: n.deep(path), quit: make(chan struct{}), ended: make(chan struct{})}
	opened := make(chan error, 1)
	go n.follow(tree, opened)
	if err := <-opened; err != nil {
		return err
	}
	n.trees[path] = tree
	return nil
}

// Remove closes a folder. What it still had to tell is dropped.
func (n *folderNotifier) Remove(path string) error {
	n.mutex.Lock()
	tree := n.trees[path]
	delete(n.trees, path)
	n.mutex.Unlock()
	if tree == nil {
		return fmt.Errorf("%w: %s", fsnotify.ErrNonExistentWatch, path)
	}
	tree.stop()
	return tree.wait(time.After(notifyCloseWait))
}

// WatchList are the folders open.
func (n *folderNotifier) WatchList() []string {
	n.mutex.Lock()
	defer n.mutex.Unlock()
	paths := []string{}
	for path, tree := range n.trees {
		if !tree.over() {
			paths = append(paths, path)
		}
	}
	return paths
}

// Close closes every folder.
func (n *folderNotifier) Close() error {
	n.mutex.Lock()
	trees := n.trees
	n.trees = map[string]*watchedTree{}
	n.mutex.Unlock()
	for _, tree := range trees {
		tree.stop()
	}
	limit := time.After(notifyCloseWait)
	for _, tree := range trees {
		if err := tree.wait(limit); err != nil {
			return err
		}
	}
	return nil
}

// lost tells a folder that has to be opened again: its disk went away, even if it is back, there
// is another folder with its name now, or it no longer counts with all in it, or does now.
func (n *folderNotifier) lost(path string) bool {
	n.mutex.Lock()
	tree := n.trees[path]
	n.mutex.Unlock()
	if tree == nil || tree.over() || tree.deep != n.deep(path) {
		return true
	}
	handle, err := openFolder(path)
	if err != nil {
		return true
	}
	defer windows.CloseHandle(handle)
	identity, err := identityOf(handle)
	return err != nil || identity != tree.identity
}

// follow opens a folder, tells whether it could, and then what changes in it until it is closed or
// lost. Windows drops what a thread asked for when the thread ends, so it keeps its own.
func (n *folderNotifier) follow(tree *watchedTree, opened chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := tree.open()
	opened <- err
	if err != nil {
		tree.close()
		close(tree.ended)
		return
	}
	err = n.read(tree)
	// first of all: a folder deleted is not gone until it is closed
	tree.close()
	close(tree.ended)
	if err == nil {
		return
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		// how Windows tells that the folder itself was deleted
		n.tell(tree, fsnotify.Event{Name: tree.path, Op: fsnotify.Remove})
	}
	// with its disk away the watcher opens it again once it is back (see lost)
	select {
	case n.Errors <- fmt.Errorf("%s is no longer watched: %w", tree.path, err):
	case <-tree.quit:
	}
}

// read tells what changes until the folder is closed (nil) or lost.
func (n *folderNotifier) read(tree *watchedTree) error {
	for {
		size, err := tree.next()
		if err != nil {
			return err
		}
		if size < 0 {
			return nil
		}
		// asked for again before anything else: Windows keeps only so many changes meanwhile
		changes := tree.buffers[tree.asked][:size]
		err = tree.ask(1 - tree.asked)
		if !n.tellAll(tree, changes) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// tellAll tells the changes Windows wrote in a buffer, and that some are missing when it could not
// write them all. It is false once the folder is closed.
func (n *folderNotifier) tellAll(tree *watchedTree, changes []byte) bool {
	counted := n.counted.Load()
	for {
		if len(changes) < notifyHeader {
			// there were too many: Windows drops them all
			return n.tell(tree, changesLost)
		}
		next := int(binary.LittleEndian.Uint32(changes))
		action := binary.LittleEndian.Uint32(changes[4:])
		length := int(binary.LittleEndian.Uint32(changes[8:]))
		if length > len(changes)-notifyHeader || next > len(changes) {
			return n.tell(tree, changesLost)
		}
		name := make([]uint16, length/2)
		for i := range name {
			name[i] = binary.LittleEndian.Uint16(changes[notifyHeader+2*i:])
		}
		event := fsnotify.Event{Name: filepath.Join(tree.path, windows.UTF16ToString(name))}
		switch action {
		case windows.FILE_ACTION_ADDED, windows.FILE_ACTION_RENAMED_NEW_NAME:
			event.Op = fsnotify.Create
		case windows.FILE_ACTION_REMOVED:
			event.Op = fsnotify.Remove
		case windows.FILE_ACTION_RENAMED_OLD_NAME:
			event.Op = fsnotify.Rename
		default:
			event.Op = fsnotify.Write
		}
		if (counted == nil || counted.counts(event.Name, tree.deep)) && !n.tell(tree, event) {
			return false
		}
		if next == 0 {
			return true
		}
		changes = changes[next:]
	}
}

// tell tells an event, once it is read; false when the folder is closed before.
func (n *folderNotifier) tell(tree *watchedTree, event fsnotify.Event) bool {
	select {
	case n.Events <- event:
		return true
	case <-tree.quit:
		return false
	}
}

// watchedTree is a folder open. Only its reader touches the folder and the buffers, which Windows
// writes in while a change is waited for.
type watchedTree struct {
	path     string
	deep     bool
	identity folderIdentity
	// closed to have the reader end, with wake set for when it waits for Windows
	quit chan struct{}
	// closed by the reader once the folder is closed
	ended chan struct{}

	mutex   sync.Mutex
	stopped bool
	wake    windows.Handle

	handle  windows.Handle
	changed windows.Overlapped
	waiting bool
	buffers [2][]byte
	// the buffer Windows writes in
	asked int
	// wake and the one of changed, kept here as Windows is given where they are
	events [2]windows.Handle
}

// folderIdentity tells a folder from another one that gets its name.
type folderIdentity struct {
	volume, high, low uint32
}

func openFolder(path string) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, err
	}
	return windows.CreateFile(name, windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED, 0)
}

func identityOf(handle windows.Handle) (folderIdentity, error) {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return folderIdentity{}, err
	}
	return folderIdentity{info.VolumeSerialNumber, info.FileIndexHigh, info.FileIndexLow}, nil
}

// open opens the folder and asks for its first changes: from then on none is missed.
func (t *watchedTree) open() error {
	wake, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return os.NewSyscallError("CreateEvent", err)
	}
	t.mutex.Lock()
	t.wake = wake
	t.mutex.Unlock()
	if t.changed.HEvent, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		return os.NewSyscallError("CreateEvent", err)
	}
	handle, err := openFolder(t.path)
	if err != nil {
		return os.NewSyscallError("CreateFile", err)
	}
	t.handle = handle
	if t.identity, err = identityOf(handle); err != nil {
		return os.NewSyscallError("GetFileInformationByHandle", err)
	}
	t.events = [2]windows.Handle{wake, t.changed.HEvent}
	for i := range t.buffers {
		t.buffers[i] = make([]byte, notifyBufferSize)
	}
	return t.ask(0)
}

// ask has Windows write the next changes in a buffer.
func (t *watchedTree) ask(buffer int) error {
	t.asked = buffer
	if err := windows.ReadDirectoryChanges(t.handle, &t.buffers[buffer][0], notifyBufferSize, t.deep, notifyChanges, nil, &t.changed, 0); err != nil {
		return os.NewSyscallError("ReadDirectoryChanges", err)
	}
	t.waiting = true
	return nil
}

// next waits for changes and returns how much of the buffer they take: 0 when there were too many,
// -1 once the folder is to be closed.
func (t *watchedTree) next() (int, error) {
	which, err := windows.WaitForMultipleObjects(t.events[:], false, windows.INFINITE)
	if err != nil {
		return 0, os.NewSyscallError("WaitForMultipleObjects", err)
	}
	if which == windows.WAIT_OBJECT_0 {
		return -1, nil
	}
	var size uint32
	err = windows.GetOverlappedResult(t.handle, &t.changed, &size, false)
	t.waiting = false
	if errors.Is(err, windows.ERROR_NOTIFY_ENUM_DIR) {
		return 0, nil
	}
	if err != nil {
		return 0, os.NewSyscallError("GetOverlappedResult", err)
	}
	return min(int(size), notifyBufferSize), nil
}

// close closes the folder, once Windows no longer writes in the buffers.
func (t *watchedTree) close() {
	if t.waiting {
		windows.CancelIoEx(t.handle, &t.changed)
		var size uint32
		windows.GetOverlappedResult(t.handle, &t.changed, &size, true)
		t.waiting = false
	}
	if t.handle != 0 {
		windows.CloseHandle(t.handle)
	}
	if t.changed.HEvent != 0 {
		windows.CloseHandle(t.changed.HEvent)
	}
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.wake != 0 {
		windows.CloseHandle(t.wake)
		t.wake = 0
	}
}

// stop has the reader end, whatever it waits for.
func (t *watchedTree) stop() {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	if t.stopped {
		return
	}
	t.stopped = true
	close(t.quit)
	if t.wake != 0 {
		windows.SetEvent(t.wake)
	}
}

// over tells whether the folder is closed.
func (t *watchedTree) over() bool {
	select {
	case <-t.ended:
		return true
	default:
		return false
	}
}

// wait waits for the folder to be closed, which takes no time but with a share that does not answer.
func (t *watchedTree) wait(limit <-chan time.Time) error {
	select {
	case <-t.ended:
		return nil
	case <-limit:
		return fmt.Errorf("%s is not closed yet", t.path)
	}
}
