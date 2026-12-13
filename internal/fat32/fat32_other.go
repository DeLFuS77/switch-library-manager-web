//go:build !windows && !linux && !darwin

package fat32

import "errors"

// Is tells whether the folder is on a FAT32 volume: unknown here.
func Is(string) bool { return false }

// SetArchive is not possible here.
func SetArchive(string) error { return errors.New("not supported") }
