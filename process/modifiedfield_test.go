package process

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// {MODIFIED} marks the files the last check found modified, each on its own: a modified game
// does not mark its update, and a file not checked gets nothing (#255).
func TestModifiedField(t *testing.T) {
	source, target := t.TempDir(), t.TempDir()
	local, remote := fixtureLibrary(t, source)
	options := organizeOptions()
	options.FolderNameTemplate = "{TITLE_NAME} [{MODIFIED}]"
	options.FileNameTemplate = "{TITLE_NAME} [{MODIFIED}][{TITLE_ID}][{TYPE}]"
	// the paths as the checks keep them, in another case
	options.Modified = []string{filepath.Join(source, "base.nsp"), filepath.Join(source, "DLC-ONE.nsp")}
	if !options.UsesModified() {
		t.Fatal("the templates use {MODIFIED}")
	}

	ops, err := OrganizeByFolders(target, local, remote, options, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, op := range ops {
		if op.Kind == OP_MOVE {
			names[filepath.Base(op.From)] = op.To
		}
	}
	want := map[string]string{
		"base.nsp":    "Test Game [Modified][0100E95004039000][BASE].nsp",
		"update.nsp":  "Test Game [0100E95004039800][UPD].nsp",
		"dlc-two.nsp": "Test Game [0100E9500403A002][DLC].nsp",
	}
	if !samePath("x", "X") {
		// a disk that tells the case of names apart: the DLC with its path in another case is
		// another file
		want["dlc-one.nsp"] = "Test Game [0100E9500403A001][DLC].nsp"
	} else {
		want["dlc-one.nsp"] = "Test Game [Modified][0100E9500403A001][DLC].nsp"
	}
	for from, name := range want {
		to := names[from]
		if filepath.Base(to) != name {
			t.Errorf("%s: %q, want %q", from, filepath.Base(to), name)
		}
		// the folder of the game is never marked
		if !strings.Contains(to, filepath.Join(target, "Test Game")+string(filepath.Separator)) {
			t.Errorf("%s: folder of %q", from, to)
		}
	}

	// without results of the checks, nothing is marked
	options.Modified = nil
	ops, _ = OrganizeByFolders(target, local, remote, options, true, nil)
	for _, op := range ops {
		if strings.Contains(filepath.Base(op.To), "Modified") {
			t.Errorf("not checked: %q", op.To)
		}
	}
}

// {MODIFIED} works in the templates of each kind of file too, and only those using it make the
// checks be looked at.
func TestModifiedFieldInTemplatesOfEachKind(t *testing.T) {
	options := settings.OrganizeOptions{FolderNameTemplate: "{TITLE_NAME}", FileNameTemplate: settings.DEFAULT_FILE_NAME_TEMPLATE}
	if options.UsesModified() {
		t.Fatal("no template uses it")
	}
	options.DlcFileNameTemplate = "[{MODIFIED}] {TITLE_NAME} ({DLC_NAME})[{TITLE_ID}]"
	if !options.UsesModified() {
		t.Fatal("the template of DLC uses it")
	}
	data := map[string]string{settings.TEMPLATE_TITLE_NAME: "Game", settings.TEMPLATE_TITLE_ID: "0100000000011001", settings.TEMPLATE_TYPE: "DLC",
		settings.TEMPLATE_DLC_NAME: "Game - Pack", settings.TEMPLATE_MODIFIED: settings.TEMPLATE_MODIFIED_TEXT}
	options.RenameFiles = true
	if got := getFileName(options, "a.nsp", data, 0); got != "[Modified] Game (Pack)[0100000000011001].nsp" {
		t.Errorf("modified: %q", got)
	}
	data[settings.TEMPLATE_MODIFIED] = ""
	if got := getFileName(options, "a.nsp", data, 0); got != "Game (Pack)[0100000000011001].nsp" {
		t.Errorf("signed: %q", got)
	}
}
