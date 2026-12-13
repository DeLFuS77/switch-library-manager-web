//go:build windows

package fat32

import (
	"strings"

	"golang.org/x/sys/windows"
)

// Is tells whether the folder is on a FAT32 volume.
func Is(folder string) bool {
	path, err := windows.UTF16PtrFromString(folder)
	if err != nil {
		return false
	}
	volume := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumePathName(path, &volume[0], uint32(len(volume))); err != nil {
		return false
	}
	name := make([]uint16, windows.MAX_PATH+1)
	if err := windows.GetVolumeInformation(&volume[0], nil, 0, nil, nil, nil, &name[0], uint32(len(name))); err != nil {
		return false
	}
	return strings.EqualFold(windows.UTF16ToString(name), "FAT32")
}

// SetArchive gives the folder the archive attribute.
func SetArchive(folder string) error {
	path, err := windows.UTF16PtrFromString(folder)
	if err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(path)
	if err != nil {
		return err
	}
	return windows.SetFileAttributes(path, attributes|windows.FILE_ATTRIBUTE_ARCHIVE)
}
