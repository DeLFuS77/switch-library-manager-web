package web

import (
	"io"
	"os"
	"path/filepath"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
)

// The covers and screenshots are kept smaller as they are downloaded (see db.SmallerPicture). The
// ones downloaded by older versions are made smaller once, in the background, after the covers of
// a scan (#266). The covers chosen by hand are not in this folder and stay as the user gave them.

// smallerPicturesMark is the file of the image cache that says all of it was made smaller.
const smallerPicturesMark = ".smaller"

// picturesToShrink are the files of the image cache to make smaller, told by their first part.
func (web *Web) picturesToShrink() []string {
	folder := filepath.Join(web.dataFolder, "img")
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	head := make([]byte, 32<<10)
	paths := []string{}
	for _, entry := range entries {
		if !remoteCoverName.MatchString(entry.Name()) {
			continue
		}
		path := filepath.Join(folder, entry.Name())
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		n, _ := io.ReadFull(file, head)
		file.Close()
		if db.PictureCanShrink(head[:n]) {
			paths = append(paths, path)
		}
	}
	return paths
}

// shrinkPictures makes the pictures of the cache smaller, one at a time; stopped by a scan or by
// the background hours, it goes on after the next scan.
func (web *Web) shrinkPictures() {
	mark := filepath.Join(web.dataFolder, "img", smallerPicturesMark)
	if web.picturesLooked.Load() || web.state.IsSynchronizing() || !web.backgroundAllowed() {
		return
	}
	if _, err := os.Stat(mark); err == nil {
		web.picturesLooked.Store(true)
		return
	}
	paths := web.picturesToShrink()
	if len(paths) == 0 {
		web.picturesLooked.Store(true)
		os.WriteFile(mark, nil, 0644)
		return
	}
	taskId := web.taskLog().Start(tasklog.TASK_PICTURES, tasklog.TRIGGER_SCAN)
	made, freed, failed := 0, int64(0), 0
	whole := true
	for i, path := range paths {
		if web.state.IsSynchronizing() {
			web.taskLog().Warn(taskId, tasklog.NOTE_PAUSED_FOR_SCAN, "")
			whole = false
			break
		}
		if !web.backgroundAllowed() {
			web.taskLog().Warn(taskId, tasklog.NOTE_PAUSED_FOR_HOURS, "")
			web.waitForBackgroundHours()
			whole = false
			break
		}
		web.taskLog().Progress(taskId, i, len(paths), "Making the pictures smaller")
		saved, err := db.ShrinkPicture(path)
		if err != nil {
			failed++
			web.sugarLogger.Debugf("%s is left as it is: %v", filepath.Base(path), err)
		} else if saved > 0 {
			made++
			freed += saved
		}
	}
	if whole {
		web.picturesLooked.Store(true)
		// the ones that failed are tried again the next time the app starts
		if failed == 0 {
			os.WriteFile(mark, nil, 0644)
		}
	}
	web.taskLog().SetCompressResult(taskId, made, freed)
	web.taskLog().Finish(taskId, nil)
	web.sugarLogger.Infof("[%d pictures of the cache made smaller, %d bytes freed]", made, freed)
}
