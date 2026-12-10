package web

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// {MODIFIED} marks the file the last check found with an NCA not signed by Nintendo, from the
// results the checks keep: the damaged game and the update not checked get nothing. Once renamed
// the file keeps its result, so the next run leaves it as it is (#255).
func TestOrganizeMarksModifiedFiles(t *testing.T) {
	web, library, paths := asideLibrary(t, false, false, settings.QuarantineOptions{})
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.OrganizeOptions.CreateFolderPerGame = false
		s.OrganizeOptions.RenameFiles = true
		s.OrganizeOptions.FileNameTemplate = "{TITLE_NAME} [{MODIFIED}][{TITLE_ID}]"
	})
	operations, err := web.organize(ORGANIZE_ACTION_ORGANIZE, true)
	if err != nil {
		t.Fatal(err)
	}
	moves := map[string]string{}
	for _, op := range operations {
		if op.Kind == process.OP_MOVE {
			moves[op.From] = filepath.Base(op.To)
		}
	}
	marked := filepath.Join(library, "Game [Modified][0100000000011001].nsp")
	if moves[paths["dlc"]] != filepath.Base(marked) {
		t.Fatalf("the modified DLC: %+v", moves)
	}
	for _, key := range []string{"base", "update"} {
		if strings.Contains(moves[paths[key]], "Modified") || strings.Contains(moves[paths[key]], "[]") {
			t.Errorf("%s: %q", key, moves[paths[key]])
		}
	}

	operations, err = web.organizeGroups(ORGANIZE_ACTION_ORGANIZE, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	web.verifications().follow(operations)
	if _, ok := web.verifications().unsigned()[marked]; !ok {
		t.Fatalf("the result follows the file: %v", web.verifications().unsigned())
	}
	if _, ok := web.verifications().unsigned()[paths["dlc"]]; ok {
		t.Fatal("the old path has no result")
	}

	// the library as the next scan finds it
	_, localDB := web.state.get()
	game := localDB.TitlesMap["0100000000010"]
	dlc := game.Dlc["0100000000011001"]
	dlc.ExtendedInfo = db.ExtendedFileInfo{FileName: filepath.Base(marked), BaseFolder: library, Size: 4}
	game.Dlc["0100000000011001"] = dlc
	operations, err = web.organize(ORGANIZE_ACTION_ORGANIZE, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		if op.From == marked && op.Kind == process.OP_MOVE {
			t.Fatalf("renamed again: %+v", op)
		}
	}
}
