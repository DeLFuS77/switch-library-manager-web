// Package fat32 tells a folder on a FAT32 volume, which holds no file of 4 GiB or more, and
// marks a folder of parts (00, 01…) with the archive attribute, which makes the Switch read it
// as one file: the way DBI, Tinfoil and NXDock take a big game from a FAT32 card.
package fat32

// MaxFile is the largest file FAT32 holds.
const MaxFile = 1<<32 - 1

// PartSize is the size of each part of a split file but the last, the one the Switch tools use.
const PartSize = 0xFFFF0000
