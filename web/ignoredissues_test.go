package web

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// damageForTest keeps that a check found a file damaged, as it is now.
func damageForTest(t *testing.T, web *Web, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	web.verifications().set(path, verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), Reason: "damaged file: a hash does not match", Checked: time.Now(), Checker: verifyChecker})
	web.invalidateDerived()
}

func TestIgnoreAnIssue(t *testing.T) {
	web, card, separate := keepWeb(t)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.Folder = filepath.Dir(card) })
	damageForTest(t, web, separate)
	kinds := func(issues []Issue) map[string]string {
		found := map[string]string{}
		for _, issue := range issues {
			found[issue.File] = issue.kind()
		}
		return found
	}
	if found := kinds(web.getIssues()); found[card] != ISSUE_DUPLICATE || found[separate] != ISSUE_DAMAGED {
		t.Fatalf("the issues: %+v", found)
	}
	post := func(path string, kind string, ignore string) int {
		return postForm(web, "/issues/ignore", url.Values{"path": {path}, "kind": {kind}, "ignore": {ignore}}).Code
	}
	// only an issue the library lists, by its kind
	for _, bad := range [][2]string{{separate, ISSUE_DUPLICATE}, {"", ISSUE_DAMAGED}, {filepath.Join(filepath.Dir(card), "none.nsp"), ISSUE_DAMAGED}} {
		if code := post(bad[0], bad[1], "true"); code != http.StatusBadRequest {
			t.Errorf("%v: %d", bad, code)
		}
	}
	if code := post(separate, ISSUE_DAMAGED, "false"); code != http.StatusBadRequest {
		t.Errorf("one not ignored has nothing to list again: %d", code)
	}
	if code := post(separate, ISSUE_DAMAGED, "true"); code != http.StatusOK {
		t.Fatalf("ignoring it: %d", code)
	}
	lists := web.issueLists()
	if _, listed := kinds(lists.shown)[separate]; listed || kinds(lists.ignored)[separate] != ISSUE_DAMAGED || len(web.issueKindCounts()) != 1 {
		t.Fatalf("it is listed apart and not counted: %+v", lists)
	}
	// what the check found is still known, and it is kept for the next start
	if len(web.verifications().damaged()) != 1 {
		t.Fatal("the file is still damaged")
	}
	_, localDB := web.state.get()
	if check := web.libraryChecks(localDB).title(localDB.TitlesMap["0100000000030"].File); check.State != CHECK_CORRUPTED || !check.Ignored {
		t.Fatalf("the mark of the game: %+v", check)
	}
	again := &Web{dataFolder: web.dataFolder}
	if !again.ignoredIssues().has(separate, ISSUE_DAMAGED) {
		t.Fatal("it is saved")
	}
	// listed again when the file changes
	later := time.Now().Add(time.Hour)
	os.Chtimes(separate, later, later)
	damageForTest(t, web, separate)
	if kinds(web.getIssues())[separate] != ISSUE_DAMAGED {
		t.Fatal("a changed file is looked at again")
	}
	post(separate, ISSUE_DAMAGED, "true")
	if code := post(separate, ISSUE_DAMAGED, "false"); code != http.StatusOK || kinds(web.getIssues())[separate] != ISSUE_DAMAGED {
		t.Fatalf("listed again when asked: %d", code)
	}
}

// Organize moves and renames an ignored file with the others instead of setting it aside, and the
// issue stays ignored where the file goes.
func TestOrganizeTakesAnIgnoredFile(t *testing.T) {
	web, library, _ := inboxWeb(t)
	settings.UpdateSettings(web.dataFolder, func(s *settings.AppSettings) { s.OrganizeOptions.SetAsideFailed = true })
	path := filepath.Join(library, "My own name", "one.nsp")
	damageForTest(t, web, path)
	kinds := func() map[string]int {
		operations, err := web.organizeFiles(ORGANIZE_ACTION_ORGANIZE, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]int{}
		for _, op := range operations {
			if op.From == path {
				found[op.Kind]++
			}
		}
		return found
	}
	if found := kinds(); found[process.OP_ASIDE] != 1 || found[process.OP_MOVE] != 0 {
		t.Fatalf("a damaged file is set aside: %v", found)
	}
	if err := web.ignoredIssues().set(path, ISSUE_DAMAGED, true); err != nil {
		t.Fatal(err)
	}
	if found := kinds(); found[process.OP_ASIDE] != 0 || found[process.OP_MOVE] != 1 {
		t.Fatalf("an ignored one is organized: %v", found)
	}
	operations, err := web.runOrganizeFiles(ORGANIZE_ACTION_ORGANIZE, nil, "manual")
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		if op.From == path && op.Kind == process.OP_MOVE {
			if !web.ignoredIssues().has(op.To, ISSUE_DAMAGED) || web.ignoredIssues().has(path, ISSUE_DAMAGED) {
				t.Fatal("it stays ignored where it is now")
			}
			return
		}
	}
	t.Fatalf("it was moved: %+v", operations)
}
