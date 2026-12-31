package web

import (
	"archive/zip"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
)

// The archives of the inbox: a game that comes in a ZIP, RAR or 7z file is not seen until it is
// extracted, so the page tells each of them instead of saying that nothing is waiting.

// inboxArchive is an archive waiting in the inbox: one split in volumes counts once.
type inboxArchive struct {
	// the only file of it, or the first volume
	Path string
	// its name without what tells its volumes and its kind
	Name string
	// "ZIP", "RAR" or "7z"
	Kind string
	// all its volumes together
	Size int64
}

var (
	rarPart   = regexp.MustCompile(`^(.+)\.part0*(\d+)\.rar$`)
	rarVolume = regexp.MustCompile(`^(.+)\.r\d{2,3}$`)
	zipVolume = regexp.MustCompile(`^(.+)\.z\d{2}$`)
	// what the name of an archive ends in: .zip, .part01.rar, .7z.001
	archiveVolume = regexp.MustCompile(`(?i)(?:\.part\d+)?\.(?:rar|zip|7z|r\d{2,3}|z\d{2})(?:\.\d{3})?$`)
	splitInOne    = regexp.MustCompile(`^(.+\.(?:zip|7z))\.(\d{3})$`)
	// a name that speaks of a game of the Switch: a title ID, a version or the kind of its file
	gameArchiveName = regexp.MustCompile(`(?i)01[0-9a-f]{14}|\[v\d+\]|\b(?:ns[pz]|xc[iz]|nup|switch|nsw)\b`)
)

// archiveOf tells an archive by its name: the name all its volumes share, its kind, and whether
// this is the file it is opened by. "" when it is no archive.
func archiveOf(name string) (whole string, kind string, first bool) {
	name = strings.ToLower(name)
	first = true
	if m := rarPart.FindStringSubmatch(name); m != nil {
		name, first = m[1]+".rar", m[2] == "1"
	} else if m := rarVolume.FindStringSubmatch(name); m != nil {
		name, first = m[1]+".rar", false
	} else if m := zipVolume.FindStringSubmatch(name); m != nil {
		name, first = m[1]+".zip", false
	} else if m := splitInOne.FindStringSubmatch(name); m != nil {
		name, first = m[1], m[2] == "001"
	}
	switch filepath.Ext(name) {
	case ".zip":
		return name, "ZIP", first
	case ".rar":
		return name, "RAR", first
	case ".7z":
		return name, "7z", first
	}
	return "", "", false
}

// inboxArchives are the archives of the inbox that may hold games: the files the last scan saw, or
// the ones right in an inbox that is flat, whose other files the scan does not list.
func inboxArchives(localDB *db.LocalSwitchFilesDB, inbox process.Inbox) []inboxArchive {
	sizes := map[string]int64{}
	if inbox.Flat {
		entries, _ := os.ReadDir(inbox.Folder)
		for _, entry := range entries {
			if _, kind, _ := archiveOf(entry.Name()); kind == "" || entry.IsDir() || strings.HasPrefix(entry.Name(), "._") {
				continue
			}
			if info, err := entry.Info(); err == nil {
				sizes[filepath.Join(inbox.Folder, entry.Name())] = info.Size()
			}
		}
	} else {
		for file, why := range localDB.Skipped {
			if _, kind, _ := archiveOf(file.FileName); kind != "" && why.ReasonCode == db.REASON_UNSUPPORTED_TYPE && inbox.HasFile(checkPath(file)) {
				sizes[checkPath(file)] = file.Size
			}
		}
	}
	found := map[string]*inboxArchive{}
	for path, size := range sizes {
		whole, kind, first := archiveOf(filepath.Base(path))
		key := filepath.Join(filepath.Dir(path), whole)
		archive := found[key]
		if archive == nil {
			archive = &inboxArchive{Path: path, Kind: kind}
			found[key] = archive
		}
		if _, _, known := archiveOf(filepath.Base(archive.Path)); first || !known && path < archive.Path {
			archive.Path = path
		}
		archive.Size += size
	}
	archives := []inboxArchive{}
	for _, archive := range found {
		games, known := false, false
		if archive.Kind == "ZIP" && archive.Size == sizes[archive.Path] {
			games, known = zipHoldsGames(archive.Path)
		}
		if !known {
			// a flat inbox is often the top of a drive, with archives of anything: only by their name
			games = !inbox.Flat || gameArchiveName.MatchString(filepath.Base(archive.Path))
		}
		if games {
			archive.Name = archiveVolume.ReplaceAllString(filepath.Base(archive.Path), "")
			archives = append(archives, *archive)
		}
	}
	return archives
}

// zipHoldsGames tells a ZIP with a game or another archive in it from one of a mod or of anything
// else; not known when it cannot be read, as one still being copied.
func zipHoldsGames(path string) (games bool, known bool) {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return false, false
	}
	defer reader.Close()
	for _, file := range reader.File {
		name := strings.TrimSuffix(file.Name, "/")
		if _, kind, _ := archiveOf(filepath.Base(name)); kind != "" || db.IsGameFileType(filepath.Ext(name)) {
			return true, true
		}
	}
	return false, true
}
