//go:build linux

package fat32

import "golang.org/x/sys/unix"

const (
	msdosMagic       = 0x4d44
	fatGetAttributes = 0x80047210 // FAT_IOCTL_GET_ATTRIBUTES
	fatSetAttributes = 0x40047211 // FAT_IOCTL_SET_ATTRIBUTES
	attributeArchive = 0x20
)

// Is tells whether the folder is on a FAT volume (vfat or msdos, which Linux does not tell apart
// from FAT16: a FAT16 card is too small for a game anyway).
func Is(folder string) bool {
	var stat unix.Statfs_t
	return unix.Statfs(folder, &stat) == nil && stat.Type == msdosMagic
}

// SetArchive gives the folder the archive attribute.
func SetArchive(folder string) error {
	fd, err := unix.Open(folder, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	attributes, err := unix.IoctlGetUint32(fd, fatGetAttributes)
	if err != nil {
		return err
	}
	return unix.IoctlSetPointerInt(fd, fatSetAttributes, int(attributes|attributeArchive))
}
