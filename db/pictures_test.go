package db

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// noisyPicture is a JPEG file of the quality asked for, with detail to compress.
func noisyPicture(t *testing.T, quality int) []byte {
	t.Helper()
	picture := image.NewRGBA(image.Rect(0, 0, 320, 200))
	seed := uint32(7)
	for y := 0; y < 200; y++ {
		for x := 0; x < 320; x++ {
			seed = seed*1664525 + 1013904223
			noise := uint8(seed >> 28)
			picture.Set(x, y, color.RGBA{uint8(x/2) + noise, uint8(y) + noise, uint8(x+y)/2 + noise, 255})
		}
	}
	var data bytes.Buffer
	if err := jpeg.Encode(&data, picture, &jpeg.Options{Quality: quality}); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestSmallerPicture(t *testing.T) {
	original := noisyPicture(t, 98)
	profile := append([]byte{0xFF, 0xE2, 0, 18}, []byte("ICC_PROFILE\x00\x01\x01ab")...)
	original = append(append(append([]byte{}, original[:2]...), profile...), original[2:]...)
	smaller := SmallerPicture(original)
	if len(smaller) >= len(original)*2/3 {
		t.Fatalf("it takes less: %d of %d", len(smaller), len(original))
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(smaller))
	if err != nil || config.Width != 320 || config.Height != 200 {
		t.Fatalf("of the same size: %+v %v", config, err)
	}
	if !bytes.Contains(smaller, profile) {
		t.Error("its color profile stays")
	}
	if PictureCanShrink(smaller) || !bytes.Equal(SmallerPicture(smaller), smaller) {
		t.Error("one made smaller is not made again")
	}
	for name, data := range map[string][]byte{"low quality": noisyPicture(t, 75), "the same quality": noisyPicture(t, pictureQuality),
		"no picture": []byte("nothing"), "cut short": original[:300], "empty": {}} {
		if !bytes.Equal(SmallerPicture(data), data) {
			t.Errorf("%s stays as it is", name)
		}
	}
	// damaged after its tables: kept as it came
	broken := append([]byte{}, original[:len(original)/2]...)
	if !bytes.Equal(SmallerPicture(broken), broken) {
		t.Error("a picture that cannot be read stays as it is")
	}
}

func TestPicturesAreKeptSmaller(t *testing.T) {
	original := noisyPicture(t, 98)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(original) }))
	defer server.Close()
	folder := t.TempDir()
	downloaded, cached := filepath.Join(folder, "a.jpg"), filepath.Join(folder, "b.jpg")
	if err := DownloadFile(server.URL, downloaded); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(cached, original, 0644)
	saved, err := ShrinkPicture(cached)
	first, _ := os.ReadFile(downloaded)
	second, _ := os.ReadFile(cached)
	if err != nil || saved != int64(len(original)-len(second)) || saved == 0 || !bytes.Equal(first, second) {
		t.Fatalf("a download and one in the cache: %d %d %d %v", len(first), len(second), saved, err)
	}
	if saved, err := ShrinkPicture(cached); err != nil || saved != 0 {
		t.Fatalf("once only: %d %v", saved, err)
	}
	if files, _ := os.ReadDir(folder); len(files) != 2 {
		t.Fatalf("nothing is left behind: %v", files)
	}
}
