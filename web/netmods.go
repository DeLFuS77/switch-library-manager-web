package web

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/activity"
	"github.com/dtrunk90/switch-library-manager-web/internal/diskfree"
	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/modzip"
	"github.com/gorilla/mux"
)

// The mods of a game kept in the library, as ZIP files NXDock installs on the console.
//
//   - On the page of a game, Mods lists them; a user who may upload files (an editor or an
//     administrator) uploads one (POST /api/mods/{TID16}) and deletes one (DELETE
//     /api/mods/{TID16}/{name}). They are kept in mods/{TID16}/ of the data folder.
//   - NXDock lists them with GET /install/mods/{TID16}, as [{"name", "size", "url"}], and downloads
//     one with GET /install/mods/{TID16}/{name}, behind the gate of the network install.
//
// A name is only the name of a file, ending with .zip: no folders, nothing that leads out of the
// folder of the game.
//
// The ZIP files of mods kept next to the games in the library, which the scan finds (see
// db.LibraryMod), are listed too, marked as in the library: they are given from where they are,
// only those the scan found, and never deleted from here. A mod of the data folder with the same
// name as one of the library is the one listed. Every mod is checked with the rules NXDock
// follows (see modzip): an upload without a file NXDock would install is refused, one with files
// left out is kept with a warning.

const (
	netInstallMods = NET_INSTALL_PREFIX + "mods/"
	netModsApi     = "/api/mods/"
	// the folder of the data folder with the mods, one folder per game
	netModsFolder = "mods"
	// the biggest mod taken: texture packs are big, a whole game is not a mod
	netModMaxSize = 2 << 30
	// what is left free on the disk after a mod at least
	netModMinFree = 256 << 20
	// the temporary name of a mod being uploaded, which the list leaves out
	netModPartPrefix = ".upload-"
)

var (
	errNetModName  = errors.New("Choose a ZIP file of the mod.")
	errNetModZip   = errors.New("The file is not a ZIP file that can be read.")
	errNetModSize  = errors.New("The mod is too big: at most 2 GB.")
	errNetModSpace = errors.New("Not enough free space in the data folder for this mod.")
	errNetModRole  = errors.New("Only a user who may upload files adds or deletes mods.")
	errNetModGone  = errors.New("The mod is no longer there.")
	// a ZIP without any file NXDock installs
	errNetModNoFiles   = "The ZIP has no folder romfs, exefs or cheats for this game (atmosphere/contents/{title ID}/romfs/…): it is not a mod NXDock can install."
	errNetModOtherGame = "The ZIP is a mod for another game (%v)."
	errNetModMethod    = "The files of the mod are compressed with a method NXDock cannot read: make the ZIP again with Deflate."
)

// netModWarnings are the texts of the warnings of a mod (see modzip.Result.Warnings).
var netModWarnings = map[string]string{
	modzip.WarnOtherGame: "Some files of the ZIP are for another game and are left out.",
	modzip.WarnMethod:    "Some files of the ZIP are compressed with a method NXDock cannot read and are left out.",
	modzip.WarnNoFiles:   "No file of the ZIP goes to this game.",
	modzip.WarnDamaged:   "The file is not a ZIP file that can be read.",
}

// netModWarningTexts are the warnings of a mod in a language.
func netModWarningTexts(lang string, warnings []string) []string {
	texts := []string{}
	for _, warning := range warnings {
		if text, ok := netModWarnings[warning]; ok {
			texts = append(texts, i18n.Translate(lang, text))
		}
	}
	return texts
}

// netModUploadPattern is the path a mod is uploaded to, and netModApiPattern the one of a mod.
var (
	netModUploadPattern = regexp.MustCompile(`^` + netModsApi + `[0-9A-Fa-f]{16}$`)
	netModApiPattern    = regexp.MustCompile(`^` + netModsApi + `[0-9A-Fa-f]{16}/[^/]+$`)
)

// netModUploadPath tells the path a mod is uploaded to, which takes a body bigger than a form.
func netModUploadPath(path string) bool {
	return netModUploadPattern.MatchString(path)
}

// netModChangePath tells a path that adds or deletes a mod, which an editor may ask.
func netModChangePath(r *http.Request) bool {
	return (r.Method == http.MethodPost && netModUploadPattern.MatchString(r.URL.Path)) ||
		(r.Method == http.MethodDelete && netModApiPattern.MatchString(r.URL.Path))
}

// netModName is the name a mod is kept under, or "" when it is not the name of a ZIP file.
func netModName(name string) string {
	if strings.ContainsAny(name, `/\`) {
		return ""
	}
	extension := filepath.Ext(name)
	if !strings.EqualFold(extension, ".zip") {
		return ""
	}
	base := strings.TrimLeft(netSafeName(strings.TrimSuffix(name, extension)), ".")
	if base == "" {
		return ""
	}
	return base + ".zip"
}

// netModFolder is the folder of the mods of a game, by its title ID.
func (web *Web) netModFolder(titleId string) string {
	return filepath.Join(web.dataFolder, netModsFolder, strings.ToUpper(titleId))
}

// netMod is a mod of a game.
type netMod struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Url   string `json:"url"`
	Added int64  `json:"added,omitempty"`
	// a mod of the library, next to the games: the folder it is in, for the page of the game
	Library bool   `json:"library,omitempty"`
	Folder  string `json:"folder,omitempty"`
	// the issues of a mod of the library, for the page of the game
	Warnings []string `json:"warnings,omitempty"`
}

// netMods lists the mods of a game, by name, with the address given under prefix: those of the
// data folder and those of the library. For the page of the game (page), the mods of the library
// tell their folder and their warnings in the language lang.
func (web *Web) netMods(titleId string, prefix string, page bool, lang string) []netMod {
	mods := []netMod{}
	address := func(name string) string {
		return prefix + strings.ToUpper(titleId) + "/" + url.PathEscape(name)
	}
	taken := map[string]bool{}
	if entries, err := os.ReadDir(web.netModFolder(titleId)); err == nil {
		for _, entry := range entries {
			name := entry.Name()
			if !entry.Type().IsRegular() || netModName(name) != name {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				continue
			}
			taken[strings.ToLower(name)] = true
			mods = append(mods, netMod{Name: name, Size: info.Size(), Added: info.ModTime().Unix(), Url: address(name)})
		}
	}
	for _, mod := range web.libraryMods(titleId) {
		name := netModName(filepath.Base(mod.Path))
		// the mod of the data folder of the same name is the one listed
		if taken[strings.ToLower(name)] {
			continue
		}
		taken[strings.ToLower(name)] = true
		listed := netMod{Name: name, Size: mod.Size, Added: mod.ModTime, Url: address(name), Library: true}
		if page {
			listed.Folder = filepath.Dir(mod.Path)
			if warnings := netModWarningTexts(lang, mod.Warnings); len(warnings) > 0 {
				listed.Warnings = warnings
			}
		}
		mods = append(mods, listed)
	}
	sort.Slice(mods, func(i, j int) bool { return strings.ToLower(mods[i].Name) < strings.ToLower(mods[j].Name) })
	return mods
}

// libraryMods are the mods of a game the last scan found in the library, whose names can be
// given to the console, the first one of each name.
func (web *Web) libraryMods(titleId string) []db.LibraryMod {
	_, localDB := web.state.get()
	if localDB == nil {
		return nil
	}
	mods := []db.LibraryMod{}
	names := map[string]bool{}
	for _, mod := range localDB.Mods {
		name := strings.ToLower(netModName(filepath.Base(mod.Path)))
		if !strings.EqualFold(mod.TitleId, titleId) || name == "" || names[name] {
			continue
		}
		names[name] = true
		mods = append(mods, mod)
	}
	return mods
}

// netModServed is the path of a mod of a game by its name, if it is there: one of the data
// folder, or else one the scan found in the library. The path of a mod of the library is the one
// the scan found, never made from the name asked.
func (web *Web) netModServed(titleId string, name string) (string, bool) {
	if path, ok := web.netModFile(titleId, name); ok {
		return path, true
	}
	if netModName(name) != name || web.dataModNamed(titleId, name) {
		return "", false
	}
	for _, mod := range web.libraryMods(titleId) {
		if netModName(filepath.Base(mod.Path)) != name {
			continue
		}
		if info, err := os.Lstat(mod.Path); err != nil || !info.Mode().IsRegular() {
			return "", false
		}
		return mod.Path, true
	}
	return "", false
}

// dataModNamed tells a mod of the data folder of a game with this name, in any case: it is the
// one of the name, never a mod of the library.
func (web *Web) dataModNamed(titleId string, name string) bool {
	entries, _ := os.ReadDir(web.netModFolder(titleId))
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), name) && netModName(entry.Name()) == entry.Name() {
			return true
		}
	}
	return false
}

// netModFile is the path of a mod of the data folder of a game by its name, if it is there.
func (web *Web) netModFile(titleId string, name string) (string, bool) {
	if netModName(name) != name {
		return "", false
	}
	path := filepath.Join(web.netModFolder(titleId), name)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return path, true
}

// serveNetMod gives a mod, with range requests.
func (web *Web) serveNetMod(w http.ResponseWriter, r *http.Request) {
	path, ok := web.netModServed(mux.Vars(r)["titleId"], mux.Vars(r)["name"])
	if !ok {
		http.NotFound(w, r)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(filepath.Base(path)))
	http.ServeContent(w, r, "", info.ModTime(), file)
}

// handleNetModsList gives the console the mods of a game.
func (web *Web) handleNetModsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := web.netInstallGate(w, r); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, web.netMods(mux.Vars(r)["titleId"], netInstallMods, false, ""))
}

// handleNetModsFile gives the console a mod of a game.
func (web *Web) handleNetModsFile(w http.ResponseWriter, r *http.Request) {
	if _, ok := web.netInstallGate(w, r); !ok {
		return
	}
	web.serveNetMod(w, r)
}

// netModUploader tells whether the user of a request may add and delete mods: who may upload
// files, never in the demo.
func netModUploader(r *http.Request) bool {
	principal := principalFrom(r)
	return !isDemoMode() && principal.Source != "key" && roleRank(principal.Role) >= roleRank(ROLE_EDITOR)
}

// handleModsPage gives the page of a game its mods, and whether the user may add them.
func (web *Web) handleModsPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"mods": web.netMods(mux.Vars(r)["titleId"], netModsApi, true, web.requestLanguage(r)),
		"canUpload": netModUploader(r)})
}

// handleModUpload keeps a ZIP file uploaded as a mod of a game, in place of one of the same name.
func (web *Web) handleModUpload(w http.ResponseWriter, r *http.Request) {
	lang := web.requestLanguage(r)
	if !netModUploader(r) {
		writeGlobalError(w, http.StatusForbidden, lang, errNetModRole.Error())
		return
	}
	titleId := strings.ToUpper(mux.Vars(r)["titleId"])
	reader, err := r.MultipartReader()
	if err != nil {
		writeGlobalError(w, http.StatusBadRequest, lang, errNetModName.Error())
		return
	}
	var part io.Reader
	name := ""
	for {
		next, err := reader.NextPart()
		if err != nil {
			break
		}
		if next.FormName() == "file" {
			part, name = next, netModName(next.FileName())
			break
		}
	}
	if part == nil || name == "" {
		writeGlobalError(w, http.StatusBadRequest, lang, errNetModName.Error())
		return
	}
	if r.ContentLength > netModMaxSize+(1<<20) {
		writeGlobalError(w, http.StatusRequestEntityTooLarge, lang, errNetModSize.Error())
		return
	}
	folder := web.netModFolder(titleId)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		web.sugarLogger.Warnf("Mods: %s cannot be made: %v", folder, err)
		writeGlobalError(w, http.StatusInternalServerError, lang, "Error!")
		return
	}
	limit := int64(netModMaxSize)
	if free, err := diskfree.Free(folder); err == nil {
		if r.ContentLength > 0 && int64(free) < r.ContentLength+netModMinFree {
			writeGlobalError(w, http.StatusInsufficientStorage, lang, errNetModSpace.Error())
			return
		}
		limit = min(limit, max(int64(free)-netModMinFree, 0))
	}
	temporary, err := os.CreateTemp(folder, netModPartPrefix+"*.part")
	if err != nil {
		writeGlobalError(w, http.StatusInternalServerError, lang, "Error!")
		return
	}
	defer os.Remove(temporary.Name())
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	written, err := io.Copy(temporary, io.LimitReader(part, limit+1))
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err == nil && written > limit {
		if limit < netModMaxSize {
			writeGlobalError(w, http.StatusInsufficientStorage, lang, errNetModSpace.Error())
		} else {
			writeGlobalError(w, http.StatusRequestEntityTooLarge, lang, errNetModSize.Error())
		}
		return
	}
	if err != nil {
		writeGlobalError(w, http.StatusBadRequest, lang, "The upload was cut short.")
		return
	}
	// only a ZIP file with files NXDock installs on the game
	check := modzip.ReadFile(temporary.Name()).Check(titleId)
	if !check.Valid() {
		message := i18n.Translate(lang, errNetModNoFiles)
		switch {
		case check.Damaged:
			message = i18n.Translate(lang, errNetModZip.Error())
		case check.Method > 0:
			message = i18n.Translate(lang, errNetModMethod)
		case check.OtherGame > 0:
			message = i18n.Translatef(lang, errNetModOtherGame, strings.Join(check.OtherTitles, ", "))
		}
		writeGlobalError(w, http.StatusBadRequest, lang, message)
		return
	}
	if err := durable.CommitFile(temporary.Name(), filepath.Join(folder, name)); err != nil {
		web.sugarLogger.Warnf("Mods: %s could not take its name: %v", name, err)
		writeGlobalError(w, http.StatusInternalServerError, lang, "Error!")
		return
	}
	principal := principalFrom(r)
	web.sugarLogger.Infof("Mods: %s uploaded %s for %s (%d bytes)", principal.Name, name, titleId, written)
	web.activities().Add(activity.Entry{Time: time.Now(), User: principal.Name, Action: activity.ACTION_MOD_UPLOAD,
		Detail: titleId + ": " + name, IP: clientIp(r)})
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "size": written, "warnings": netModWarningTexts(lang, check.Warnings())})
}

// handleModDelete deletes a mod of a game.
func (web *Web) handleModDelete(w http.ResponseWriter, r *http.Request) {
	lang := web.requestLanguage(r)
	if !netModUploader(r) {
		writeGlobalError(w, http.StatusForbidden, lang, errNetModRole.Error())
		return
	}
	titleId := strings.ToUpper(mux.Vars(r)["titleId"])
	path, ok := web.netModFile(titleId, mux.Vars(r)["name"])
	if !ok {
		writeGlobalError(w, http.StatusNotFound, lang, errNetModGone.Error())
		return
	}
	if err := os.Remove(path); err != nil {
		web.sugarLogger.Warnf("Mods: %s could not be deleted: %v", path, err)
		writeGlobalError(w, http.StatusInternalServerError, lang, "Error!")
		return
	}
	// the folder of a game without mods goes too
	os.Remove(filepath.Dir(path))
	principal := principalFrom(r)
	web.activities().Add(activity.Entry{Time: time.Now(), User: principal.Name, Action: activity.ACTION_MOD_DELETE,
		Detail: titleId + ": " + filepath.Base(path), IP: clientIp(r)})
	writeJSON(w, http.StatusOK, map[string]string{"state": "deleted"})
}

// handleNetModsPaths adds the paths of the mods, for the consoles and for the page of a game.
func (web *Web) handleNetModsPaths() {
	web.router.HandleFunc(netInstallMods+"{titleId:[0-9A-Fa-f]{16}}", web.handleNetModsList).Methods(http.MethodGet, http.MethodHead)
	web.router.HandleFunc(netInstallMods+"{titleId:[0-9A-Fa-f]{16}}/{name}", web.handleNetModsFile).Methods(http.MethodGet, http.MethodHead)
	web.router.HandleFunc(netModsApi+"{titleId:[0-9A-Fa-f]{16}}", web.handleModsPage).Methods(http.MethodGet)
	web.router.HandleFunc(netModsApi+"{titleId:[0-9A-Fa-f]{16}}", web.handleModUpload).Methods(http.MethodPost)
	web.router.HandleFunc(netModsApi+"{titleId:[0-9A-Fa-f]{16}}/{name}", web.serveNetMod).Methods(http.MethodGet, http.MethodHead)
	web.router.HandleFunc(netModsApi+"{titleId:[0-9A-Fa-f]{16}}/{name}", web.handleModDelete).Methods(http.MethodDelete)
}
