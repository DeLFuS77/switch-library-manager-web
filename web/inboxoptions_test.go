package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// inboxOptions chooses what the inbox does with the names and the folders, and what Organize does.
func inboxOptions(web *Web, rename bool, folders bool, organizeRename bool, organizeFolders bool) {
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
		s.InboxRename, s.InboxGameFolders = &rename, &folders
		s.OrganizeOptions.RenameFiles, s.OrganizeOptions.CreateFolderPerGame = organizeRename, organizeFolders
	})
}

// The inbox renames the new games and gives them a folder, or not, whatever Organize does (#266).
func TestInboxOptions(t *testing.T) {
	const named = "Second Game [0100000000020000][v0].nsp"
	for _, c := range []struct {
		rename, folders bool
		name, folder    string
	}{
		{true, true, named, "Second Game"},
		{true, false, named, ""},
		{false, true, "two.nsp", "Second Game"},
		{false, false, "two.nsp", ""},
	} {
		for _, organize := range []bool{true, false} {
			web, library, _ := inboxWeb(t)
			// the top of the library is shown by its path
			folder := c.folder
			if folder == "" {
				folder = library
			}
			inboxOptions(web, c.rename, c.folders, organize, organize)
			page := web.inboxPage("en")
			if game := page.Files[1]; page.Problem != "" || game.NewName != c.name || game.NewFolder != folder || !game.Ready {
				t.Errorf("rename %v, folders %v, Organize %v: %q in %q (%s)", c.rename, c.folders, organize, game.NewName, game.NewFolder, page.Problem)
			}
			if page.Rename != c.rename || page.GameFolders != c.folders {
				t.Errorf("the page tells them: %+v", page)
			}
		}
	}
	// never chosen, they are the ones of Organize
	for _, organize := range []bool{true, false} {
		web, _, _ := inboxWeb(t)
		settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) {
			s.OrganizeOptions.RenameFiles, s.OrganizeOptions.CreateFolderPerGame = organize, organize
		})
		if page := web.inboxPage("en"); page.Rename != organize || page.GameFolders != organize || (page.Files[1].NewName == named) != organize {
			t.Errorf("as Organize, %v: %+v", organize, page.Files[1])
		}
	}
}

// A game that left the inbox with its name and its folder stays so when Organize, which does
// neither, goes over the library.
func TestOrganizeLeavesWhatTheInboxNamed(t *testing.T) {
	for _, below := range []string{"", ".new"} {
		web, library, inbox := inboxWeb(t)
		inboxOptions(web, true, true, false, false)
		home := filepath.Join(library, below)
		if below != "" {
			settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.InboxTarget = home })
		}
		if _, err := web.organizeFiles(ORGANIZE_ACTION_INBOX, []string{filepath.Join(inbox, "Download", "two.nsp")}, false); err != nil {
			t.Fatal(err)
		}
		moved := db.ExtendedFileInfo{FileName: "Second Game [0100000000020000][v0].nsp", BaseFolder: filepath.Join(home, "Second Game")}
		if !exists(filepath.Join(moved.BaseFolder, moved.FileName)) {
			t.Fatalf("%q: the game is not where it goes: %s", below, tree(t, library))
		}
		_, localDB := web.state.get()
		localDB.TitlesMap["0100000000020"].File.ExtendedInfo = moved
		operations, err := web.organizeFiles(ORGANIZE_ACTION_ORGANIZE, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, op := range operations {
			if op.Kind == process.OP_MOVE && op.From != op.To {
				t.Errorf("%q: Organize moves %s to %s", below, op.From, op.To)
			}
		}
	}
}

// An update of a game that lies loose in the library gets the folder of the game, as any new file;
// the game itself is not of the inbox, and stays.
func TestInboxUpdateOfALooseGame(t *testing.T) {
	web, library, _ := inboxWeb(t)
	inboxOptions(web, true, true, false, false)
	loose := filepath.Join(library, "one.nsp")
	if err := os.Rename(filepath.Join(library, "My own name", "one.nsp"), loose); err != nil {
		t.Fatal(err)
	}
	_, localDB := web.state.get()
	localDB.TitlesMap["0100000000010"].File.ExtendedInfo = db.ExtendedFileInfo{FileName: "one.nsp", BaseFolder: library}
	if update := web.inboxPage("en").Files[0]; !update.Ready || update.NewFolder != "First Game" {
		t.Fatalf("the update: %+v", update)
	}
}

func TestInboxOptionsAreSaved(t *testing.T) {
	web, _, inbox := inboxWeb(t)
	save := func(fields url.Values) *settings.AppSettings {
		fields.Set("folder", inbox)
		if response := postForm(web, "/organize/inbox/folder", fields); response.Code != http.StatusOK {
			t.Fatalf("%v: %d %s", fields, response.Code, response.Body)
		}
		return settings.ReadSettings(web.dataFolder)
	}
	// not sent, or left as Organize does, they go on as Organize does
	for _, fields := range []url.Values{{}, {"rename": {"true"}, "game_folders": {"true"}}} {
		if s := save(fields); s.InboxRename != nil || s.InboxGameFolders != nil {
			t.Fatalf("%v: nothing was chosen", fields)
		}
	}
	if s := save(url.Values{"rename": {"false"}, "game_folders": {"true"}}); s.InboxRename == nil || *s.InboxRename || s.InboxGameFolders != nil {
		t.Fatalf("only the one changed is kept: %v %v", s.InboxRename, s.InboxGameFolders)
	}
	// kept when the rest is saved, and read again from the disk
	save(url.Values{})
	if rename, folders := settings.ReloadSettings(web.dataFolder).InboxOptions(); rename || !folders {
		t.Fatalf("read again: %v %v", rename, folders)
	}
	if s := save(url.Values{"rename": {"true"}}); s.InboxRename == nil || !*s.InboxRename {
		t.Fatal("chosen again")
	}
}
