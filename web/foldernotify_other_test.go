//go:build !windows

package web

import "slices"

// watches tells whether what changes in a folder is told.
func watches(n *folderNotifier, folder string) bool {
	return slices.Contains(n.WatchList(), folder)
}
