package process

import (
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// A colon of a name is written as U+A789 when asked, and removed as before otherwise; the other
// characters Windows does not take are still removed (#254).
func TestKeepColons(t *testing.T) {
	data := map[string]string{settings.TEMPLATE_TITLE_NAME: "Animal Crossing: New Horizons", settings.TEMPLATE_TITLE_ID: "01006F8002326000", settings.TEMPLATE_VERSION: "0"}
	template := settings.DEFAULT_FILE_NAME_TEMPLATE
	if got := applyTemplate(data, nameStyle{}, template, 0); got != "Animal Crossing New Horizons [01006F8002326000][v0]" {
		t.Errorf("off: %q", got)
	}
	if got := applyTemplate(data, nameStyle{colons: true}, template, 0); got != "Animal Crossing꞉ New Horizons [01006F8002326000][v0]" {
		t.Errorf("on: %q", got)
	}

	// the names for the Switch keep ASCII only: the same name with the option or without it
	for _, name := range []string{"Animal Crossing: New Horizons", "Game : Subtitle", "Game:Subtitle", "NieR:Automata? / Fate*"} {
		data[settings.TEMPLATE_TITLE_NAME] = name
		safe := applyTemplate(data, nameStyle{safe: true}, template, 0)
		if got := applyTemplate(data, nameStyle{safe: true, colons: true}, template, 0); got != safe {
			t.Errorf("%q for the Switch: %q, without the option %q", name, got, safe)
		}
		if strings.Contains(safe, "  ") || strings.ContainsAny(safe, ":꞉") {
			t.Errorf("%q for the Switch: %q", name, safe)
		}
	}

	// only the colon changes
	data[settings.TEMPLATE_TITLE_NAME] = "NieR:Automata? Fate/EXTELLA*"
	if got := applyTemplate(data, nameStyle{colons: true}, "{TITLE_NAME}", 0); got != "NieR\uA789Automata FateEXTELLA" {
		t.Errorf("the other characters: %q", got)
	}

	// in the names of the folders too
	options := settings.OrganizeOptions{FolderNameTemplate: "{TITLE_NAME}", KeepColons: true}
	if got := getFolderName(options, map[string]string{settings.TEMPLATE_TITLE_NAME: "Game: Subtitle"}); got != "Game꞉ Subtitle" {
		t.Errorf("a folder: %q", got)
	}
	options.SwitchSafeFileNames = true
	if got := getFolderName(options, map[string]string{settings.TEMPLATE_TITLE_NAME: "Game: Subtitle"}); got != "Game Subtitle" {
		t.Errorf("a folder for the Switch: %q", got)
	}
}

// The name of a DLC that starts with the one of its game and a colon is the rest of it, without
// a colon in front (#254).
func TestKeepColonsInDlcNames(t *testing.T) {
	data := map[string]string{settings.TEMPLATE_TITLE_NAME: "Game: Subtitle", settings.TEMPLATE_DLC_NAME: "Game: Subtitle: Big Pack",
		settings.TEMPLATE_TITLE_ID: "0100000000011001", settings.TEMPLATE_VERSION: "0"}
	if got := applyTemplate(data, nameStyle{colons: true}, settings.DEFAULT_FILE_NAME_TEMPLATE, 0); got != "Game꞉ Subtitle (Big Pack)[0100000000011001][v0]" {
		t.Errorf("on: %q", got)
	}
	// without the option the colons go, and so does the space after them
	if got := applyTemplate(data, nameStyle{}, settings.DEFAULT_FILE_NAME_TEMPLATE, 0); got != "Game Subtitle (Big Pack)[0100000000011001][v0]" {
		t.Errorf("off: %q", got)
	}
}
