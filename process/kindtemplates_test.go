package process

import (
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// Each kind of file takes its own template when it has one, else the one of every file (#253).
func TestFileNameTemplateOfEachKind(t *testing.T) {
	options := settings.OrganizeOptions{RenameFiles: true, FileNameTemplate: settings.DEFAULT_FILE_NAME_TEMPLATE}
	data := map[string]string{settings.TEMPLATE_TITLE_NAME: "Game", settings.TEMPLATE_TITLE_ID: "0100000000010000", settings.TEMPLATE_VERSION: "0"}
	names := func() map[string]string {
		got := map[string]string{}
		for _, kind := range []string{"BASE", "UPD", "DLC", ""} {
			data[settings.TEMPLATE_TYPE] = kind
			got[kind] = getFileName(options, "file.nsp", data, 0)
		}
		return got
	}
	for kind, name := range names() {
		if name != "Game [0100000000010000][v0].nsp" {
			t.Errorf("without templates of their own, %q: %q", kind, name)
		}
	}

	options.BaseFileNameTemplate = "{TITLE_NAME} [{TITLE_ID}]"
	options.UpdateFileNameTemplate = "{TITLE_NAME} [UPD][v{VERSION}]"
	options.DlcFileNameTemplate = "{TITLE_NAME} - {DLC_NAME} [{TITLE_ID}]"
	data[settings.TEMPLATE_DLC_NAME] = "Game - Pack"
	want := map[string]string{
		"BASE": "Game [0100000000010000].nsp",
		"UPD":  "Game [UPD][v0].nsp",
		"DLC":  "Game - Pack [0100000000010000].nsp",
		"":     "Game (Pack)[0100000000010000][v0].nsp",
	}
	for kind, name := range names() {
		if name != want[kind] {
			t.Errorf("%q: %q, want %q", kind, name, want[kind])
		}
	}

	// a template of spaces only is none
	options.UpdateFileNameTemplate = "  "
	data[settings.TEMPLATE_TYPE] = "UPD"
	if got := getFileName(options, "file.nsp", data, 0); got != "Game (Pack)[0100000000010000][v0].nsp" {
		t.Errorf("an empty template takes the one of every file: %q", got)
	}
}

// The template of a kind of file, when given, needs to identify the file as the one of every
// file does.
func TestValidateTemplatesOfEachKind(t *testing.T) {
	options := settings.OrganizeOptions{RenameFiles: true, FileNameTemplate: settings.DEFAULT_FILE_NAME_TEMPLATE}
	if err := ValidateOptions(options); err != nil {
		t.Fatalf("no templates of their own: %v", err)
	}
	for _, c := range []struct {
		set  func(*settings.OrganizeOptions)
		want string
	}{
		{func(o *settings.OrganizeOptions) { o.BaseFileNameTemplate = "{VERSION}" }, ERROR_BASE_TEMPLATE},
		{func(o *settings.OrganizeOptions) { o.UpdateFileNameTemplate = "update" }, ERROR_UPDATE_TEMPLATE},
		{func(o *settings.OrganizeOptions) { o.DlcFileNameTemplate = "{DLC_NAME}" }, ERROR_DLC_TEMPLATE},
	} {
		broken := options
		c.set(&broken)
		if err := ValidateOptions(broken); err == nil || err.Error() != c.want {
			t.Errorf("want %q, got %v", c.want, err)
		}
		// they are only used to rename
		broken.RenameFiles = false
		if err := ValidateOptions(broken); err != nil {
			t.Errorf("without renaming: %v", err)
		}
	}
	options.BaseFileNameTemplate = "[{TITLE_ID}]"
	options.DlcFileNameTemplate = "{TITLE_NAME} {DLC_NAME}"
	if err := ValidateOptions(options); err != nil {
		t.Errorf("good templates: %v", err)
	}
}
