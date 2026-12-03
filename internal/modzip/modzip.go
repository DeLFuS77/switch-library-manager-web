// Package modzip tells whether a ZIP file is a mod NXDock can install, with the same rules
// NXDock follows when it puts the files of a mod on the SD card.
//
// A file of the ZIP goes to the folder of the game on the SD card when its path, after an
// optional "atmosphere/" and "contents/" in front, is:
//
//   - {title ID}/romfs|exefs|cheats/... : the title ID must be the one of the game, or the file
//     is for another game and left out;
//   - {name of the mod}/romfs|exefs|cheats/...
//   - romfs|exefs|cheats/...
//
// The folders romfs, exefs and cheats are told apart without minding the case. A name that could
// lead out of the folder of the game is never taken, and only the files stored or compressed
// with Deflate are, the two methods NXDock reads. A ZIP without any file that goes to the game is
// not a mod.
package modzip

import (
	"archive/zip"
	"errors"
	"io"
	"sort"
	"strings"
)

// The warnings of a check, which the interface turns into a text.
const (
	// files of the ZIP are for another game (another title ID in their path) and are left out
	WarnOtherGame = "other-game"
	// no file of the ZIP goes to the game: it is not a mod NXDock can install
	WarnNoFiles = "no-files"
	// files of the mod are compressed with a method NXDock cannot read and are left out
	WarnMethod = "method"
	// the ZIP cannot be read
	WarnDamaged = "damaged"
)

// Counts are the files of a ZIP that go to a game: those NXDock can read, with their size, and
// those compressed with a method it cannot.
type Counts struct {
	Files  int
	Bytes  uint64
	Method int
}

// Summary is what a ZIP holds for any game, so it is read once and checked for the game chosen
// later: the files of the mod by the title ID in their path, "" for the files without one.
type Summary struct {
	Damaged bool
	ByTitle map[string]Counts
}

// Result is a ZIP checked for a game.
type Result struct {
	// the files that go to the game, and their size
	Files int
	Bytes uint64
	// files of the mod for other games, and files compressed with a method NXDock cannot read
	OtherGame int
	Method    int
	Damaged   bool
	// the title IDs of the other games, when there are files for them
	OtherTitles []string
}

// Valid tells a mod of the game: at least one of its files goes to it.
func (r Result) Valid() bool {
	return !r.Damaged && r.Files > 0
}

// Warnings are the issues of the check, in the order they are shown.
func (r Result) Warnings() []string {
	if r.Damaged {
		return []string{WarnDamaged}
	}
	warnings := []string{}
	if r.Files == 0 {
		warnings = append(warnings, WarnNoFiles)
	}
	if r.OtherGame > 0 {
		warnings = append(warnings, WarnOtherGame)
	}
	if r.Method > 0 {
		warnings = append(warnings, WarnMethod)
	}
	return warnings
}

// SafeName tells a name of a file of a ZIP that stays inside the folder it is put in: not empty,
// not from the root, no backslash, no drive, no "..", no "." or empty part in the middle, no
// control character. A name ending with "/" is a folder.
func SafeName(name string) bool {
	if name == "" || name[0] == '/' || strings.ContainsAny(name, `\:`) {
		return false
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		if part == ".." || part == "." || (part == "" && i < len(parts)-1) {
			return false
		}
		for j := 0; j < len(part); j++ {
			if c := part[j]; c < 0x20 || c == 0x7F {
				return false
			}
		}
	}
	return true
}

// isHex16 tells a title ID: 16 hexadecimal digits.
func isHex16(s string) bool {
	if len(s) != 16 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// asciiUpper changes only the ASCII letters, as NXDock does: the folders of a mod are never
// told by other letters that look alike.
func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 'a' + 'A'
		}
	}
	return string(b)
}

// known tells the folders of the game a mod puts files in, and gives their name on the SD card.
func known(part string) (string, bool) {
	switch asciiUpper(part) {
	case "ROMFS":
		return "romfs", true
	case "EXEFS":
		return "exefs", true
	case "CHEATS":
		return "cheats", true
	}
	return "", false
}

// classify tells where a file of a ZIP goes: the title ID in its path ("" without one) and its
// path inside the folder of the game, or false when it goes nowhere.
func classify(entry string) (string, string, bool) {
	if !SafeName(entry) || strings.HasSuffix(entry, "/") {
		return "", "", false
	}
	parts := strings.Split(entry, "/")
	if len(parts) > 0 && asciiUpper(parts[0]) == "ATMOSPHERE" {
		parts = parts[1:]
	}
	if len(parts) > 0 && asciiUpper(parts[0]) == "CONTENTS" {
		parts = parts[1:]
	}
	title := ""
	if len(parts) > 0 && isHex16(parts[0]) {
		title = asciiUpper(parts[0])
		parts = parts[1:]
	} else if len(parts) > 1 {
		// the folder of the name of the mod
		if _, first := known(parts[0]); !first {
			if _, second := known(parts[1]); second {
				parts = parts[1:]
			}
		}
	}
	if len(parts) < 2 {
		return "", "", false
	}
	folder, ok := known(parts[0])
	if !ok {
		return "", "", false
	}
	return title, folder + "/" + strings.Join(parts[1:], "/"), true
}

// Target is the path in the folder of the game a file of a ZIP goes to, or "" when it goes
// nowhere: not a file of a mod, a name that is not safe, or a file for another game.
func Target(entry string, titleId string) string {
	title, target, ok := classify(entry)
	if !ok || (title != "" && title != asciiUpper(titleId)) {
		return ""
	}
	return target
}

// supportedMethod tells the methods NXDock reads: stored and Deflate.
func supportedMethod(method uint16) bool {
	return method == zip.Store || method == zip.Deflate
}

// Summarize reads what a ZIP holds for any game from its list of files.
func Summarize(reader *zip.Reader) Summary {
	summary := Summary{ByTitle: map[string]Counts{}}
	for _, file := range reader.File {
		title, _, ok := classify(file.Name)
		if !ok {
			continue
		}
		counts := summary.ByTitle[title]
		if supportedMethod(file.Method) {
			counts.Files++
			counts.Bytes += file.UncompressedSize64
		} else {
			counts.Method++
		}
		summary.ByTitle[title] = counts
	}
	return summary
}

// Read reads what a ZIP holds from r, of size bytes. Only its list of files is read.
func Read(r io.ReaderAt, size int64) Summary {
	reader, err := zip.NewReader(r, size)
	// a name that could lead out of the folder is left out by the checks, not the whole ZIP
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return Summary{Damaged: true}
	}
	return Summarize(reader)
}

// ReadFile reads what the ZIP of a path holds.
func ReadFile(path string) Summary {
	reader, err := zip.OpenReader(path)
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return Summary{Damaged: true}
	}
	defer reader.Close()
	return Summarize(&reader.Reader)
}

// Check tells what the ZIP holds for the game of a title ID.
func (s Summary) Check(titleId string) Result {
	if s.Damaged {
		return Result{Damaged: true}
	}
	titleId = asciiUpper(titleId)
	result := Result{}
	for title, counts := range s.ByTitle {
		if title == "" || title == titleId {
			result.Files += counts.Files
			result.Bytes += counts.Bytes
			result.Method += counts.Method
			continue
		}
		result.OtherGame += counts.Files + counts.Method
		result.OtherTitles = append(result.OtherTitles, title)
	}
	sort.Strings(result.OtherTitles)
	return result
}

// TitleIds are the title IDs in the paths of the files of the mod, in order.
func (s Summary) TitleIds() []string {
	titles := []string{}
	for title, counts := range s.ByTitle {
		if title != "" && counts.Files+counts.Method > 0 {
			titles = append(titles, title)
		}
	}
	sort.Strings(titles)
	return titles
}

// LooksLikeMod tells a ZIP with files of a mod for some game, readable by NXDock.
func (s Summary) LooksLikeMod() bool {
	if s.Damaged {
		return false
	}
	for _, counts := range s.ByTitle {
		if counts.Files > 0 {
			return true
		}
	}
	return false
}
