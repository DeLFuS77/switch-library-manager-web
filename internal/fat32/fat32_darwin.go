//go:build darwin

package fat32

import (
	"errors"

	"golang.org/x/sys/unix"
)

// Is tells whether the folder is on a FAT volume.
func Is(folder string) bool {
	var stat unix.Statfs_t
	if unix.Statfs(folder, &stat) != nil {
		return false
	}
	name := make([]byte, 0, len(stat.Fstypename))
	for _, c := range stat.Fstypename {
		if c == 0 {
			break
		}
		name = append(name, byte(c))
	}
	return string(name) == "msdos"
}

// SetArchive is not possible on macOS, whose FAT driver gives the attribute to files only: the
// parts are there, and NXDock reads them as one game, but DBI and Tinfoil need the attribute put
// on the folder from Windows, Linux or the Switch.
func SetArchive(string) error {
	return errors.New("macOS cannot give a folder the archive attribute")
}
