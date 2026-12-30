//go:build !windows

package web

import "github.com/fsnotify/fsnotify"

// each folder is watched on its own, and one made in it is to be added
const wholeTrees = false

// folderNotifier tells what changes in the folders it is given: fsnotify, as it is.
type folderNotifier struct{ *fsnotify.Watcher }

func newFolderNotifier() (*folderNotifier, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	return &folderNotifier{watcher}, nil
}

// learn is for what tells of a folder and of all in it (see foldernotify_windows.go).
func (n *folderNotifier) learn(roots []string, exclude []string, flat string, leftOut []string) {}

// toWatch are the folders to open, of the ones the last check found: all of them.
func (n *folderNotifier) toWatch(dirs []string) []string { return dirs }

// lost tells a folder that has to be opened again.
func (n *folderNotifier) lost(path string) bool { return false }

// idle tells an event that is no news.
func (n *folderNotifier) idle(event fsnotify.Event) bool { return false }
