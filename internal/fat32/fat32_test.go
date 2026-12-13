package fat32

import (
	"os"
	"testing"
)

// The test folder is on the disk of the system, never FAT32 (set FAT32_FOLDER to a folder on a
// FAT32 card to check that one too).
func TestIs(t *testing.T) {
	if Is(t.TempDir()) {
		t.Error("the temporary folder is taken for FAT32")
	}
	if folder := os.Getenv("FAT32_FOLDER"); folder != "" && !Is(folder) {
		t.Errorf("%s is not taken for FAT32", folder)
	}
}
