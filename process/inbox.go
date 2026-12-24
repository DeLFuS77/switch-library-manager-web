package process

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// Inbox is the folder new games are left in (#266). Of a flat one, as the top of a drive, only the
// files right in it are the inbox's: what is in its folders is not, and one of them may be the
// library. Whether something is in the inbox is asked here, and nowhere else.
type Inbox struct {
	Folder string
	Flat   bool
}

// HasFile tells whether a file is one of the inbox.
func (i Inbox) HasFile(path string) bool {
	return i.HasFolder(filepath.Dir(path))
}

// HasFolder tells whether the files of a folder are the inbox's.
func (i Inbox) HasFolder(folder string) bool {
	if i.Folder == "" {
		return false
	}
	if i.Flat {
		return strings.TrimRight(pathKey(folder), `\/`) == strings.TrimRight(pathKey(i.Folder), `\/`)
	}
	return InsideFolder(folder, i.Folder)
}

// Files are the games, updates and DLC of the library that lie in the inbox, each file once, by
// path.
func (i Inbox) Files(localDB *db.LocalSwitchFilesDB) []string {
	if localDB == nil || i.Folder == "" {
		return nil
	}
	found := map[string]bool{}
	for _, local := range localDB.TitlesMap {
		for _, path := range titlePaths(local) {
			if i.HasFile(path) {
				found[path] = true
			}
		}
	}
	paths := make([]string, 0, len(found))
	for path := range found {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

// inboxOf is the inbox the options of a run tell.
func inboxOf(options settings.OrganizeOptions) Inbox {
	return Inbox{Folder: options.Inbox, Flat: options.InboxFlat}
}
