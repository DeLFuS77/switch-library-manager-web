package web

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The setup wizard walks an administrator through every setting, one step at a time. It opens
// by itself the first time the app is used (no library yet), can always be closed, put off
// ("Later", asked again the next day) or turned off ("Do not show again"), and can be run again
// from Settings, showing how each option is set now. It saves with the same form and the same
// checks as the Settings page.

const (
	// "Later" puts the wizard off for this long
	wizardSnooze = 24 * time.Hour
	// how many game files the folder check counts at most, and for how long
	wizardCountLimit = 5000
	wizardCountTime  = 2 * time.Second
)

// WizardPageData is what the wizard shows: the settings, as on the Settings page, and whether
// login is on (otherwise its last step offers to create an administrator).
type WizardPageData struct {
	SettingsPageData
	AuthEnabled bool
	// the wizard opened by itself: it offers "Later" and "Do not show again"
	Auto bool
	// the app runs in a container: its folders are the paths inside it
	InContainer bool
	// a folder of games written the way of the system of the server, as an example
	FolderExample string
	// the order of the files the options of Organize have now (WIZARD_LAYOUT_...)
	OrganizeLayout string
	// the languages the names of the files can be written in, by code
	NameLanguages []string
}

// runningInContainer tells an app started by Docker or Podman.
func runningInContainer() bool {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
}

// folderExample is a folder of games as the system of the server writes it.
func folderExample(inContainer bool) string {
	switch {
	case inContainer:
		return "/mnt/roms"
	case runtime.GOOS == "windows":
		return `D:\Switch`
	case runtime.GOOS == "darwin":
		return "/Volumes/Games/Switch"
	}
	return "/mnt/roms"
}

// WizardFolders is a folder of the server with its subfolders, for the folder browser.
type WizardFolders struct {
	Path    string   `json:"path"`
	Parent  string   `json:"parent,omitempty"`
	Folders []string `json:"folders"`
	// where to start: the drives on Windows, the root and the usual places elsewhere
	Places []string `json:"places"`
	// more subfolders than are listed
	More  bool   `json:"more,omitempty"`
	Error string `json:"error,omitempty"`
}

// wizardFolderLimit is how many subfolders the browser lists at most.
const wizardFolderLimit = 500

// browsePlaces are the places the folder browser starts from: the drives of Windows, or the
// root, the home folder and the usual places of disks and shares.
func browsePlaces() []string {
	places := []string{}
	if runtime.GOOS == "windows" {
		for letter := 'A'; letter <= 'Z'; letter++ {
			drive := string(letter) + `:\`
			if _, err := os.Stat(drive); err == nil {
				places = append(places, drive)
			}
		}
		return places
	}
	places = append(places, "/")
	candidates := []string{"/mnt", "/media", "/Volumes", "/volume1", "/share", "/data"}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append([]string{home}, candidates...)
	}
	for _, place := range candidates {
		if info, err := os.Stat(place); err == nil && info.IsDir() {
			places = append(places, place)
		}
	}
	return places
}

// browseFolders lists the subfolders of a folder of the server, the ones whose name starts with a dot
// after the others; the ones of Windows ("$RECYCLE.BIN") and the quarantine, which is never part of
// the library, are left out. An empty path starts at the first place.
func browseFolders(path string, lang string) WizardFolders {
	result := WizardFolders{Places: browsePlaces(), Folders: []string{}}
	path = strings.TrimSpace(path)
	if path == "" && len(result.Places) > 0 {
		path = result.Places[0]
	}
	// only inside the places it starts from, a drive on Windows or the root elsewhere (a network
	// path of Windows is written by hand instead): the folder is rebuilt from its place and a
	// path relative to it, that cannot go up
	requested := filepath.Clean(path)
	path = ""
	for _, place := range result.Places {
		base := filepath.Clean(place)
		if rel, err := filepath.Rel(base, requested); err == nil && filepath.IsLocal(rel) {
			path = filepath.Join(base, rel)
			break
		}
	}
	if path == "" {
		result.Error = i18n.Translatef(lang, "Folder not found: %v", requested)
		return result
	}
	result.Path = path
	if parent := filepath.Dir(path); parent != path {
		result.Parent = parent
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		if os.IsNotExist(err) {
			result.Error = i18n.Translatef(lang, "Folder not found: %v", path)
		} else {
			result.Error = i18n.Translate(lang, "The folder exists but cannot be read: check the permissions.")
		}
		return result
	}
	dotted := func(name string) bool { return strings.HasPrefix(name, ".") }
	// the ones with a dot last here too: many of them must not take the place of the others
	sort.SliceStable(entries, func(i, j int) bool { return !dotted(entries[i].Name()) && dotted(entries[j].Name()) })
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "$") || name == QUARANTINE_FOLDER {
			continue
		}
		// a link to a folder counts as a folder
		if !entry.IsDir() {
			if info, err := os.Stat(filepath.Join(path, name)); err != nil || !info.IsDir() {
				continue
			}
		}
		if len(result.Folders) == wizardFolderLimit {
			result.More = true
			break
		}
		result.Folders = append(result.Folders, name)
	}
	sort.Slice(result.Folders, func(i, j int) bool {
		if a, b := dotted(result.Folders[i]), dotted(result.Folders[j]); a != b {
			return b
		}
		return strings.ToLower(result.Folders[i]) < strings.ToLower(result.Folders[j])
	})
	return result
}

// The orders of the files the wizard offers: the files where they are, a folder for each game,
// or a folder for each game with a subfolder for each kind of file.
const (
	WIZARD_LAYOUT_NONE   = "none"
	WIZARD_LAYOUT_FOLDER = "folder"
	WIZARD_LAYOUT_SUB    = "sub"
)

// The subfolders a folder of a game gets when the wizard is asked for them and has none.
const (
	wizardBaseFolder    = "Base"
	wizardUpdatesFolder = "Updates"
	wizardDlcFolder     = "DLC"
)

// wizardLayout is the order the options of Organize have now, as the wizard offers it.
func wizardLayout(options settings.OrganizeOptions) string {
	switch {
	case !options.CreateFolderPerGame:
		return WIZARD_LAYOUT_NONE
	case options.BaseFolder != "" || options.UpdatesFolder != "" || options.DlcFolder != "":
		return WIZARD_LAYOUT_SUB
	}
	return WIZARD_LAYOUT_FOLDER
}

// validWizardOrganize tells an order and a copy of a duplicate the wizard can send; no order is
// the Settings page, which leaves the options of Organize alone.
func validWizardOrganize(layout string, keepDuplicate string) bool {
	switch layout {
	case "":
		return true
	case WIZARD_LAYOUT_NONE, WIZARD_LAYOUT_FOLDER, WIZARD_LAYOUT_SUB:
	default:
		return false
	}
	for _, choice := range settings.KeepDuplicateChoices {
		if keepDuplicate == choice {
			return true
		}
	}
	return false
}

// wizardOrder is what the wizard asks of the order of the files, besides their layout.
type wizardOrder struct {
	keepFolders, rename, keepNames, deleteEmpty, moveExtras, deleteDuplicates bool
	keepDuplicate                                                             string
	// the language of the names, and whether the files that fail a check are set aside
	nameLanguage   string
	setAsideFailed bool
}

// wizardOrganize applies the order chosen in the wizard to the options of Organize; the rest of
// them (the templates, the IDs in the folders...) stay as they are. Subfolders the user named
// keep their names.
func wizardOrganize(options settings.OrganizeOptions, layout string, order wizardOrder) settings.OrganizeOptions {
	switch layout {
	case WIZARD_LAYOUT_NONE:
		options.CreateFolderPerGame = false
		options.BaseFolder, options.UpdatesFolder, options.DlcFolder = "", "", ""
	case WIZARD_LAYOUT_FOLDER:
		options.CreateFolderPerGame = true
		options.BaseFolder, options.UpdatesFolder, options.DlcFolder = "", "", ""
	case WIZARD_LAYOUT_SUB:
		options.CreateFolderPerGame = true
		if options.BaseFolder == "" {
			options.BaseFolder = wizardBaseFolder
		}
		if options.UpdatesFolder == "" {
			options.UpdatesFolder = wizardUpdatesFolder
		}
		if options.DlcFolder == "" {
			options.DlcFolder = wizardDlcFolder
		}
	}
	options.KeepGameFolders = order.keepFolders
	options.RenameFiles = order.rename
	options.KeepNamesWithId = order.keepNames
	options.DeleteEmptyFolders = order.deleteEmpty
	options.LeaveExtraFiles = !order.moveExtras
	options.DeleteDuplicateFiles = order.deleteDuplicates
	options.KeepDuplicate = order.keepDuplicate
	options.NameLanguage = nameLanguage(order.nameLanguage)
	options.SetAsideFailed = order.setAsideFailed
	options.SetAsideModified = options.SetAsideModified && order.setAsideFailed
	return options
}

// checkWizardAdmin checks the first administrator the wizard creates, before anything is saved:
// a wrong password made the last step fail again and again with no reason given.
func checkWizardAdmin(name string, password string, lang string) WizardCheck {
	name = strings.TrimSpace(name)
	if name == "" && password == "" {
		return WizardCheck{Ok: true}
	}
	if name == "" || password == "" {
		return WizardCheck{Message: i18n.Translate(lang, "Fill in the user name and the password, or leave both empty.")}
	}
	if !validUserName.MatchString(name) {
		return WizardCheck{Message: i18n.Translate(lang, ErrUserName.Error())}
	}
	if err := checkPassword(name, password); err != nil {
		return WizardCheck{Message: i18n.Translate(lang, err.Error())}
	}
	return WizardCheck{Ok: true}
}

// wizardAuto reports whether the wizard opens by itself: the first use, not put off nor turned off.
func (web *Web) wizardAuto() bool {
	if isDemoMode() {
		return false
	}
	appSettings := settings.ReadSettings(web.dataFolder)
	if appSettings.WizardDone || time.Now().Before(appSettings.WizardLater) {
		return false
	}
	_, localDB := web.state.get()
	return localDB == nil || len(localDB.TitlesMap) == 0
}

// WizardCheck is the answer of a live check of a folder or of the keys.
type WizardCheck struct {
	Ok      bool   `json:"ok"`
	Message string `json:"message"`
	// game files found in a folder (at most wizardCountLimit), and the decrypted games of the
	// Switch 2 (NUP files) among them: the wizard turns on "I have a Switch 2" for them
	Games   int  `json:"games"`
	More    bool `json:"more"`
	Switch2 int  `json:"switch2,omitempty"`
	// the field the message is about, when it is not the one checked (the setup code of the
	// administrator)
	Field string `json:"field,omitempty"`
}

// countGameFiles counts the game files of a folder and its subfolders, up to a limit and a time,
// and the NUP files among them.
func countGameFiles(folder string) (int, int, bool) {
	count, nup := 0, 0
	deadline := time.Now().Add(wizardCountTime)
	stop := false
	filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if count >= wizardCountLimit || time.Now().After(deadline) {
			stop = true
			return filepath.SkipAll
		}
		if !entry.IsDir() {
			switch strings.ToLower(filepath.Ext(entry.Name())) {
			case ".nup":
				nup++
				count++
			case ".nsp", ".nsz", ".xci", ".xcz", ".nx":
				count++
			}
		}
		return nil
	})
	return count, nup, stop
}

// WIZARD_NETWORK_PATH tells why a path of another computer is not checked, translated
const WIZARD_NETWORK_PATH = "Network paths are not checked here: the app reads them when it uses them."

// networkPath tells a path of another computer (\\server\share, //server/share): the checks of
// the wizard never open one, or Windows would send the credentials of the user to that computer.
// A drive letter mapped to a share is a path of this computer and is checked.
func networkPath(path string) bool {
	path = strings.TrimSpace(path)
	return len(path) >= 2 && (path[0] == '\\' || path[0] == '/') && (path[1] == '\\' || path[1] == '/')
}

// checkWizardFolder checks a folder of games: it exists, can be read, and has games. A network
// path is not opened; the wizard goes on with it.
func checkWizardFolder(folder string, lang string) WizardCheck {
	folder = strings.TrimSpace(folder)
	if folder == "" {
		return WizardCheck{Message: i18n.Translate(lang, "Please provide at least one Folder to scan")}
	}
	if networkPath(folder) {
		return WizardCheck{Ok: true, Message: i18n.Translate(lang, WIZARD_NETWORK_PATH)}
	}
	info, err := os.Stat(folder)
	if err != nil || !info.IsDir() {
		return WizardCheck{Message: i18n.Translatef(lang, "Folder not found: %v", folder)}
	}
	if _, err := os.ReadDir(folder); err != nil {
		return WizardCheck{Message: i18n.Translate(lang, "The folder exists but cannot be read: check the permissions.")}
	}
	games, nup, more := countGameFiles(folder)
	if games == 0 {
		return WizardCheck{Ok: true, Message: i18n.Translate(lang, "Found, but there are no game files in it yet.")}
	}
	if more {
		return WizardCheck{Ok: true, Games: games, More: true, Switch2: nup, Message: i18n.Translatef(lang, "Found, with more than %v game files.", games)}
	}
	return WizardCheck{Ok: true, Games: games, Switch2: nup, Message: i18n.Translatef(lang, "Found, with %v game files.", games)}
}

// checkWizardKeys checks a path to the keys; empty is the default places.
func checkWizardKeys(path string, lang string) WizardCheck {
	path = strings.TrimSpace(path)
	if path == "" {
		if settings.IsKeysFileAvailable() {
			return WizardCheck{Ok: true, Message: i18n.Translate(lang, "Keys found")}
		}
		return WizardCheck{Message: i18n.Translate(lang, "Keys not found")}
	}
	if networkPath(path) {
		return WizardCheck{Message: i18n.Translate(lang, WIZARD_NETWORK_PATH)}
	}
	keys, err := settings.GetSwitchKeys(path)
	if err != nil {
		return WizardCheck{Message: i18n.Translatef(lang, "Error trying to read Product Keys (%v)", err)}
	}
	if keys["header_key"] == "" {
		return WizardCheck{Message: i18n.Translate(lang, "Please provide a valid Product Keys Path")}
	}
	return WizardCheck{Ok: true, Message: i18n.Translate(lang, "Keys found")}
}

func (web *Web) HandleWizard() {
	templates := web.mustParseTemplates(web.embedFS, "resources/partials/wizard.html", "resources/partials/folderbrowser.html", "resources/partials/notifications.html")

	web.router.HandleFunc("/wizard", func(w http.ResponseWriter, r *http.Request) {
		inContainer := runningInContainer()
		data := WizardPageData{
			SettingsPageData: web.settingsPageData(),
			AuthEnabled:      web.auth != nil && web.auth.Enabled(),
			Auto:             r.URL.Query().Get("auto") == "1",
			InContainer:      inContainer,
			FolderExample:    folderExample(inContainer),
			NameLanguages:    i18n.SupportedLanguages[1:],
		}
		data.OrganizeLayout = wizardLayout(data.Settings.OrganizeOptions)
		data.SettingsPageData.GlobalPageData.Auth = web.authInfo(r)
		// its step of the administrator asks for the setup code, written again at the end of the log
		web.logSetupCode(false)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := templates.executeTemplate(w, web.requestLanguage(r), "wizard", data); err != nil {
			web.sugarLogger.Errorf("executing template failed: %v", err)
		}
	}).Methods("GET")

	// a POST, so that another site cannot make the server open a path (see sameOriginOnly)
	web.router.HandleFunc("/wizard/check", func(w http.ResponseWriter, r *http.Request) {
		lang := web.requestLanguage(r)
		value := r.PostFormValue("value")
		if len(value) > 4096 {
			value = value[:4096]
		}
		var result WizardCheck
		switch kind := r.PostFormValue("kind"); kind {
		case "folder", "keys":
			switch {
			case isDemoMode():
				// the demo goes through the wizard without telling what the server holds
				result = WizardCheck{Ok: true, Message: i18n.Translate(lang, DEMO_HIDDEN)}
			case kind == "folder":
				result = checkWizardFolder(value, lang)
			default:
				result = checkWizardKeys(value, lang)
			}
		case "inbox":
			// the inbox, written after the folders of the library, one per line
			lines := SplitAndTrimSpaceArray(value, "\n")
			if isDemoMode() || len(lines) == 0 {
				result = WizardCheck{Ok: true}
				break
			}
			message := inboxError(lines[0], lines[1:], lang)
			result = WizardCheck{Ok: message == "", Message: message}
			if result.Ok {
				result.Message = i18n.Translate(lang, "The new games wait here.")
			}
		case "folders":
			// a folder twice, or one inside another: what Settings refuse when saving
			message := repeatedFolders(SplitAndTrimSpaceArray(value, "\n"), lang)
			result = WizardCheck{Ok: message == "", Message: message}
		default:
			http.Error(w, "unknown check", http.StatusBadRequest)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, result)
	}).Methods("POST")

	// the folders of the server, to choose the folder of the games instead of writing it; only
	// inside the places it starts from, never a network path (see browseFolders)
	web.router.HandleFunc("/wizard/folders", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Query().Get("path")
		if len(path) > 4096 {
			path = path[:4096]
		}
		w.Header().Set("Cache-Control", "no-store")
		if isDemoMode() {
			writeJSON(w, http.StatusOK, WizardFolders{Folders: []string{}, Places: []string{}, Error: i18n.Translate(web.requestLanguage(r), DEMO_HIDDEN)})
			return
		}
		writeJSON(w, http.StatusOK, browseFolders(path, web.requestLanguage(r)))
	}).Methods("GET")

	// the administrator is checked before the settings are saved; the password goes in the
	// body of a POST, never in an address
	web.router.HandleFunc("/wizard/admin", func(w http.ResponseWriter, r *http.Request) {
		result := checkWizardAdmin(r.FormValue("name"), r.FormValue("password"), web.requestLanguage(r))
		if result.Ok && strings.TrimSpace(r.FormValue("name")) != "" && web.auth != nil {
			if web.auth.Enabled() {
				result = WizardCheck{Message: i18n.Translate(web.requestLanguage(r), "Login is on")}
			} else if err := web.auth.checkSetupCode(r.FormValue("setup_code")); err != nil {
				// the code is checked here too, limited as when the administrator is created
				web.setupCodeFailed(err)
				result = WizardCheck{Message: i18n.Translate(web.requestLanguage(r), err.Error()), Field: "setup_code"}
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, result)
	}).Methods("POST")

	// "later" puts the wizard off for a day, "done" stops it from opening by itself
	web.router.HandleFunc("/wizard/state", func(w http.ResponseWriter, r *http.Request) {
		switch r.FormValue("state") {
		case "later":
			settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.WizardLater = time.Now().Add(wizardSnooze) })
		case "done":
			settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.WizardDone = true })
			// saved by the wizard: the covers of the games it finds are downloaded at once, also
			// outside the background hours, like "Search covers again"
			if r.FormValue("covers") == "1" {
				web.background.mutex.Lock()
				web.background.forced = true
				web.background.mutex.Unlock()
				// the scan the saved settings started downloads them when it ends
				if !web.state.IsSynchronizing() {
					web.startCoverDownloads()
				}
			}
		default:
			http.Error(w, "unknown state", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}).Methods("POST")
}
