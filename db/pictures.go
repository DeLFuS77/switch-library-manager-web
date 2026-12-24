package db

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"time"
)

// The covers, banners and screenshots of the titles database come as JPEG files of a quality made
// for printing: kept at this one they look the same on a screen and take about a quarter (#266).
const (
	pictureQuality = 82
	// larger pictures are not decoded
	maxPicturePixels = 40_000_000
)

// pictureSlots are the pictures made smaller at once, so many covers downloading together do not
// take every CPU.
var pictureSlots = make(chan struct{}, 2)

// luminance is the table of the brightness every encoder starts from (annex K of the standard).
var luminance = [64]int{
	16, 11, 10, 16, 24, 40, 51, 61, 12, 12, 14, 19, 26, 58, 60, 55,
	14, 13, 16, 24, 40, 57, 69, 56, 14, 17, 22, 29, 51, 87, 80, 62,
	18, 22, 37, 56, 68, 109, 103, 77, 24, 35, 55, 64, 81, 104, 113, 92,
	49, 64, 78, 87, 103, 121, 120, 101, 72, 92, 95, 98, 112, 100, 103, 99,
}

// enoughCompressed is how coarse the table of a picture is at the quality they are kept at, with
// some room: one as coarse is left as it is, and one already made smaller is never made again.
var enoughCompressed = func() int {
	sum := 0
	for _, value := range luminance {
		sum += min(max((value*(200-2*pictureQuality)+50)/100, 1), 255)
	}
	return sum * 9 / 10
}()

// jpegSegments calls each with the segments of a JPEG file before its data: the marker, and the
// whole segment with its header. False when it is not one.
func jpegSegments(data []byte, each func(marker byte, segment []byte)) bool {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return false
	}
	for at := 2; at+4 <= len(data); {
		if data[at] != 0xFF {
			return false
		}
		marker := data[at+1]
		if marker == 0xFF {
			at++
			continue
		}
		if marker == 0xDA {
			return true
		}
		end := at + 2 + int(data[at+2])<<8 + int(data[at+3])
		if end < at+4 || end > len(data) {
			return false
		}
		each(marker, data[at:end])
		at = end
	}
	return false
}

// PictureCanShrink tells, from the first part of a file, whether it is a JPEG picture of a higher
// quality than the one they are kept at.
func PictureCanShrink(data []byte) bool {
	coarseness := 0
	jpegSegments(data, func(marker byte, segment []byte) {
		// the table 0, of 8 bits: the one of the brightness
		if marker == 0xDB && coarseness == 0 && len(segment) >= 4+65 && segment[4] == 0 {
			for _, value := range segment[5 : 5+64] {
				coarseness += int(value)
			}
		}
	})
	return coarseness > 0 && coarseness < enoughCompressed
}

// SmallerPicture is a JPEG picture at the quality they are kept at, of the same size in pixels and
// with its color profile and its orientation; data as it is for anything else, or when little would
// be gained.
func SmallerPicture(data []byte) []byte {
	if !PictureCanShrink(data) {
		return data
	}
	pictureSlots <- struct{}{}
	defer func() { <-pictureSlots }()
	config, err := jpeg.DecodeConfig(bytes.NewReader(data))
	// one for a printer (CMYK) would change its colors
	if err != nil || config.ColorModel == color.CMYKModel || config.Width*config.Height > maxPicturePixels {
		return data
	}
	picture, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, picture, &jpeg.Options{Quality: pictureQuality}); err != nil {
		return data
	}
	result := append(make([]byte, 0, encoded.Len()), encoded.Bytes()[:2]...)
	jpegSegments(data, func(marker byte, segment []byte) {
		if marker == 0xE1 && bytes.HasPrefix(segment[4:], []byte("Exif\x00")) || marker == 0xE2 && bytes.HasPrefix(segment[4:], []byte("ICC_PROFILE\x00")) {
			result = append(result, segment...)
		}
	})
	result = append(result, encoded.Bytes()[2:]...)
	if len(result) > len(data)*9/10 {
		return data
	}
	return result
}

// ShrinkPicture makes the picture of a file smaller, in its place: the one before stays until the
// new one is whole. It tells the bytes saved.
func ShrinkPicture(path string) (int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	smaller := SmallerPicture(data)
	if len(smaller) == len(data) {
		return 0, nil
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".smaller-*.tmp")
	if err != nil {
		return 0, err
	}
	name := temporary.Name()
	_, err = temporary.Write(smaller)
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		// readable as the ones downloaded
		err = os.Chmod(name, 0644)
	}
	// on Windows a picture a page is being shown refuses to be replaced for a moment
	for attempt := 0; err == nil; attempt++ {
		if err = os.Rename(name, path); err == nil {
			return int64(len(data) - len(smaller)), nil
		}
		if attempt < 20 {
			err = nil
			time.Sleep(10 * time.Millisecond)
		}
	}
	os.Remove(name)
	return 0, err
}
