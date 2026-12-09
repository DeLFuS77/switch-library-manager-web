package web

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
)

// The groups the page sends ticked are the only ones a run applies, nil when it sends none (#250).
func TestChosenGroupsOfTheRun(t *testing.T) {
	cases := []struct {
		form url.Values
		want []string
	}{
		{url.Values{"action": {"organize"}}, nil},
		{url.Values{"groups": {"rename,move,rename,nonsense"}}, []string{"rename", "move"}},
		{url.Values{"groups": {""}}, []string{}},
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "/organize/run", strings.NewReader(c.form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if got := chosenGroups(r); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%v: got %#v, want %#v", c.form, got, c.want)
		}
	}
}

// Each change goes in the group of the preview the page shows it in.
func TestOperationGroups(t *testing.T) {
	cases := []struct {
		op   process.Operation
		want string
	}{
		{process.Operation{Kind: process.OP_MOVE, From: "/l/a [0100000000010000][v0].nsp", To: "/l/Game/a [0100000000010000][v0].nsp"}, process.GROUP_MOVE},
		{process.Operation{Kind: process.OP_MOVE, From: "/l/a [0100000000010000][v0].nsp", To: "/l/b [0100000000010000][v0].nsp"}, process.GROUP_RENAME},
		{process.Operation{Kind: process.OP_MOVE, From: "/l/a [0100000000010000][v0].nsp", To: "/l/a [0100000000020000][v0].nsp"}, process.GROUP_REVIEW},
		{process.Operation{Kind: process.OP_MOVE, From: "/l/a.nsp", To: "/l/b.nsp", Reason: "renamed in place"}, process.GROUP_REVIEW},
		{process.Operation{Kind: process.OP_DELETE, From: "/l/x", Reason: process.REASON_EMPTY_FOLDER}, process.GROUP_CLEANUP},
		{process.Operation{Kind: process.OP_DELETE, From: "/l/x.nsp", Reason: "duplicate"}, process.GROUP_DELETE},
		{process.Operation{Kind: process.OP_CLEANUP, From: "/l"}, process.GROUP_CLEANUP},
		{process.Operation{Kind: process.OP_ASIDE, From: "/l/x.nsp"}, process.GROUP_ASIDE},
		{process.Operation{Kind: process.OP_MKDIR, To: "/l/Game"}, ""},
	}
	for _, c := range cases {
		if got := operationGroup(c.op); got != c.want {
			t.Fatalf("%+v: got %q, want %q", c.op, got, c.want)
		}
	}
}

// A run with the moves left out moves nothing; with them, the files go to the folder of their game.
func TestOrganizeAppliesOnlyTheGroupsChosen(t *testing.T) {
	web, _, paths := asideLibrary(t, false, false, settings.QuarantineOptions{})
	operations, err := web.runOrganizeGroups(ORGANIZE_ACTION_ORGANIZE, nil, []string{process.GROUP_RENAME}, tasklog.TRIGGER_MANUAL)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range operations {
		if op.Kind == process.OP_MOVE || op.Kind == process.OP_MKDIR {
			t.Fatalf("the moves were left out: %+v", op)
		}
	}
	for _, path := range paths {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s must stay where it is", filepath.Base(path))
		}
	}

	operations, err = web.runOrganizeGroups(ORGANIZE_ACTION_ORGANIZE, nil, []string{process.GROUP_MOVE}, tasklog.TRIGGER_MANUAL)
	if err != nil {
		t.Fatal(err)
	}
	if !movedFrom(operations, paths["base"]) {
		t.Fatalf("with the moves the game goes to its folder: %+v", operations)
	}
	if _, err := os.Stat(paths["base"]); !os.IsNotExist(err) {
		t.Fatal("the game must have left the library folder")
	}
}

// With the files set aside left out of the run, a damaged file stays where it is: neither set
// aside nor organized with the others.
func TestOrganizeLeavesADamagedFileWhenAsideIsLeftOut(t *testing.T) {
	web, _, paths := asideLibrary(t, true, false, settings.QuarantineOptions{})
	operations, err := web.runOrganizeGroups(ORGANIZE_ACTION_ORGANIZE, nil, []string{process.GROUP_MOVE}, tasklog.TRIGGER_MANUAL)
	if err != nil {
		t.Fatal(err)
	}
	if len(asideOps(operations)) != 0 || movedFrom(operations, paths["base"]) {
		t.Fatalf("the damaged game is neither set aside nor moved: %+v", operations)
	}
	if _, err := os.Stat(paths["base"]); err != nil {
		t.Fatal("it must stay where it is")
	}
	if len(web.quarantine().list()) != 0 {
		t.Fatal("nothing goes to the quarantine")
	}
	if !movedFrom(operations, paths["update"]) {
		t.Fatalf("the others are organized: %+v", operations)
	}
}

// The preview tells each change its group.
func TestOrganizePreviewTellsTheGroups(t *testing.T) {
	web, library, _ := asideLibrary(t, true, false, settings.QuarantineOptions{})
	operations, err := web.organize(ORGANIZE_ACTION_ORGANIZE, true)
	if err != nil {
		t.Fatal(err)
	}
	response := newOrganizeResponse(operations, true, library, "en")
	groups := map[string]int{}
	for _, op := range response.Operations {
		groups[op.Group]++
	}
	if groups[process.GROUP_ASIDE] != 1 || groups[process.GROUP_MOVE] == 0 {
		t.Fatalf("the groups of the preview: %v", groups)
	}
}
