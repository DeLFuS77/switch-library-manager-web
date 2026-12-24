package web

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
)

func TestPicturesOfTheCacheAreMadeSmaller(t *testing.T) {
	web := newTestWeb(t)
	folder := filepath.Join(web.dataFolder, "img")
	os.MkdirAll(folder, 0o755)
	picture := image.NewRGBA(image.Rect(0, 0, 200, 200))
	for i := range 200 * 200 {
		picture.Set(i%200, i/200, color.RGBA{uint8(i * 7), uint8(i / 200), uint8(i % 200), 255})
	}
	var data bytes.Buffer
	jpeg.Encode(&data, picture, &jpeg.Options{Quality: 98})
	cover, icon := filepath.Join(folder, strings.Repeat("a", 64)+".jpg"), filepath.Join(folder, extractedIconName("0100000000010"))
	size := func(path string) int64 {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	for _, path := range []string{cover, icon} {
		os.WriteFile(path, data.Bytes(), 0o644)
	}
	web.shrinkPictures()
	if size(cover) >= int64(data.Len()) || size(icon) != int64(data.Len()) {
		t.Fatalf("the ones of the titles database only: %d %d of %d", size(cover), size(icon), data.Len())
	}
	tasks := func() (found []tasklog.Task) {
		for _, task := range web.taskLog().Snapshot() {
			if task.Kind == tasklog.TASK_PICTURES {
				found = append(found, task)
			}
		}
		return found
	}
	if done := tasks(); len(done) != 1 || done[0].Files != 1 || done[0].Saved != int64(data.Len())-size(cover) {
		t.Fatalf("the task tells it: %+v", done)
	}
	// once only, also after the app starts again
	web.picturesLooked.Store(false)
	os.WriteFile(cover, data.Bytes(), 0o644)
	web.shrinkPictures()
	if size(cover) != int64(data.Len()) || len(tasks()) != 1 {
		t.Fatal("the cache is looked at once")
	}
}
