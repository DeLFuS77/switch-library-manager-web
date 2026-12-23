package edensync

import (
	"errors"
	"io/fs"
	"os"
	"runtime"
	"time"
)

// how many times a rename Windows refuses is tried, and the first wait between two of them; about
// a second and a half in all
const (
	renameTries = 10
	renameWait  = 10 * time.Millisecond
	renameLimit = 250 * time.Millisecond
)

// rename is os.Rename, tried again for a moment on Windows, which refuses to move a folder with a
// file open inside, and to replace an open file: an antivirus, a backup or the other program reads
// them for an instant just as they are swapped.
func rename(from, to string) error {
	return whileBusy(func() error { return os.Rename(from, to) })
}

// removeAll is os.RemoveAll, tried again as rename is.
func removeAll(path string) error {
	return whileBusy(func() error { return os.RemoveAll(path) })
}

func whileBusy(do func() error) error {
	err := do()
	for try, wait := 1, renameWait; try < renameTries && err != nil && runtime.GOOS == "windows" && !errors.Is(err, fs.ErrNotExist); try++ {
		time.Sleep(wait)
		wait = min(wait*2, renameLimit)
		err = do()
	}
	return err
}
