package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// A form whose settings cannot be saved says so, as an error: it said "Saved", the settings in
// memory changed, and the change was gone at the next start.
func TestFormSaysWhenTheSettingsCannotBeSaved(t *testing.T) {
	web := newTestWeb(t)
	web.embedFS = os.DirFS("..")
	web.HandleOrganize()
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.RenameFiles = false })
	// a folder where the file is written aside: it cannot be
	if err := os.MkdirAll(filepath.Join(web.dataFolder, settings.SETTINGS_FILENAME+".tmp", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	form := url.Values{"rename_files": {"true"}, "file_name_template": {"{TITLE_NAME} [{TITLE_ID}]"}, "folder_name_template": {"{TITLE_NAME}"}}
	response := postForm(web, "/organize.html", form)
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), "The settings could not be saved") {
		t.Fatalf("an error: %d %s", response.Code, response.Body.String())
	}
	if settings.ReadSettings(web.dataFolder).OrganizeOptions.RenameFiles {
		t.Fatal("the settings stay as they were")
	}

	os.RemoveAll(filepath.Join(web.dataFolder, settings.SETTINGS_FILENAME+".tmp"))
	if response := postForm(web, "/organize.html", form); response.Code != http.StatusOK || !settings.ReadSettings(web.dataFolder).OrganizeOptions.RenameFiles {
		t.Fatalf("saved once it can be: %d %s", response.Code, response.Body.String())
	}
}

// The templates of each kind of file are saved from the form, and a wrong one is told on its own
// field (#253).
func TestOrganizeFormSavesTemplatesOfEachKind(t *testing.T) {
	web := newTestWeb(t)
	web.embedFS = os.DirFS("..")
	web.HandleOrganize()
	form := url.Values{"rename_files": {"true"}, "file_name_template": {"{TITLE_NAME} [{TITLE_ID}]"}, "folder_name_template": {"{TITLE_NAME}"},
		"base_file_name_template": {" {TITLE_NAME} [{TITLE_ID}][v{VERSION}] "}, "dlc_file_name_template": {"{TITLE_NAME} ({DLC_NAME})[{TITLE_ID}]"}}
	if response := postForm(web, "/organize.html", form); response.Code != http.StatusOK {
		t.Fatalf("saved: %d %s", response.Code, response.Body.String())
	}
	options := settings.ReadSettings(web.dataFolder).OrganizeOptions
	if options.BaseFileNameTemplate != "{TITLE_NAME} [{TITLE_ID}][v{VERSION}]" || options.UpdateFileNameTemplate != "" || options.DlcFileNameTemplate != "{TITLE_NAME} ({DLC_NAME})[{TITLE_ID}]" {
		t.Fatalf("the templates: %+v", options)
	}

	form.Set("update_file_name_template", "{VERSION}")
	response := postForm(web, "/organize.html", form)
	if response.Code == http.StatusOK || !strings.Contains(response.Body.String(), "update_file_name_template") {
		t.Fatalf("a wrong template of updates: %d %s", response.Code, response.Body.String())
	}
	if settings.ReadSettings(web.dataFolder).OrganizeOptions.UpdateFileNameTemplate != "" {
		t.Fatal("a wrong template is not saved")
	}
}

// The names of the DLC are short until the switch is turned off (#279).
func TestOrganizeFormDlcNames(t *testing.T) {
	web := newTestWeb(t)
	web.embedFS = os.DirFS("..")
	web.HandleOrganize()
	page := func() string {
		response := httptest.NewRecorder()
		web.router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/organize.html", nil))
		return response.Body.String()
	}
	if !strings.Contains(page(), `name="short_dlc_names" value="true" aria-describedby="short_dlc_names_help" checked`) {
		t.Fatal("on from the start")
	}
	form := url.Values{"rename_files": {"true"}, "file_name_template": {"{TITLE_NAME} [{TITLE_ID}]"}, "folder_name_template": {"{TITLE_NAME}"}, "short_dlc_names": {"true"}}
	if response := postForm(web, "/organize.html", form); response.Code != http.StatusOK || settings.ReadSettings(web.dataFolder).OrganizeOptions.WholeDlcNames {
		t.Fatalf("on: %d %s", response.Code, response.Body.String())
	}
	form.Del("short_dlc_names")
	if response := postForm(web, "/organize.html", form); response.Code != http.StatusOK || !settings.ReadSettings(web.dataFolder).OrganizeOptions.WholeDlcNames {
		t.Fatalf("off: %d", response.Code)
	}
	if strings.Contains(page(), `aria-describedby="short_dlc_names_help" checked`) {
		t.Fatal("off on the page too")
	}
}

// Keep the colons is saved from the form, and stays as it was while the names for the Switch,
// which turn it off, are on (#254).
func TestOrganizeFormKeepsColons(t *testing.T) {
	web := newTestWeb(t)
	web.embedFS = os.DirFS("..")
	web.HandleOrganize()
	form := url.Values{"rename_files": {"true"}, "file_name_template": {"{TITLE_NAME} [{TITLE_ID}]"}, "folder_name_template": {"{TITLE_NAME}"}, "keep_colons": {"true"}}
	if response := postForm(web, "/organize.html", form); response.Code != http.StatusOK || !settings.ReadSettings(web.dataFolder).OrganizeOptions.KeepColons {
		t.Fatalf("saved: %d %s", response.Code, response.Body.String())
	}
	// the switch is off, so the browser does not send it
	form.Del("keep_colons")
	form.Set("switch_safe_file_names", "true")
	if response := postForm(web, "/organize.html", form); response.Code != http.StatusOK || !settings.ReadSettings(web.dataFolder).OrganizeOptions.KeepColons {
		t.Fatalf("kept with the names for the Switch: %d", response.Code)
	}
	form.Del("switch_safe_file_names")
	if response := postForm(web, "/organize.html", form); response.Code != http.StatusOK || settings.ReadSettings(web.dataFolder).OrganizeOptions.KeepColons {
		t.Fatalf("turned off: %d", response.Code)
	}
}
