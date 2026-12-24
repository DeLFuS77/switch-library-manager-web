package web

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
	"github.com/dtrunk90/switch-library-manager-web/process"
)

// IGNORED_ISSUES_FILENAME holds the issues the user looked at and lets be (#266): they are not
// counted nor listed with the others, and Organize does not set their files aside. An issue is
// known by its file and its kind: a file ignored as modified is listed again when a check finds it
// damaged, and any of them when the file changes.
const IGNORED_ISSUES_FILENAME = "ignoredissues.json"

type ignoredIssueStore struct {
	mutex sync.Mutex
	path  string
	// by the clean path of the file, then by kind
	files map[string]map[string]ignoredIssue
}

// ignoredIssue is the file as it was when its issue was ignored.
type ignoredIssue struct {
	Size    int64 `json:"size"`
	ModTime int64 `json:"mtime"`
}

func (web *Web) ignoredIssues() *ignoredIssueStore {
	web.ignoredIssuesOnce.Do(func() {
		store := &ignoredIssueStore{path: filepath.Join(web.dataFolder, IGNORED_ISSUES_FILENAME)}
		store.reload()
		web.ignoredIssuesStore = store
	})
	return web.ignoredIssuesStore
}

// reload reads the file again, as after a backup was put back.
func (s *ignoredIssueStore) reload() {
	files := map[string]map[string]ignoredIssue{}
	if data, ok := durable.ReadStore(s.path); ok {
		durable.ParseStore(s.path, data, &files)
	}
	if files == nil {
		files = map[string]map[string]ignoredIssue{}
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.files = files
}

// save must be called with the mutex held.
func (s *ignoredIssueStore) save() error {
	data, err := json.Marshal(s.files)
	if err != nil {
		return err
	}
	return durable.WriteFile(s.path, data)
}

// has tells whether an issue of a file is ignored: only a file with one is looked at on the disk.
func (s *ignoredIssueStore) has(path string, kind string) bool {
	s.mutex.Lock()
	record, ok := s.files[filepath.Clean(path)][kind]
	s.mutex.Unlock()
	if !ok {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && record == ignoredIssueOf(info)
}

func ignoredIssueOf(info os.FileInfo) ignoredIssue {
	return ignoredIssue{Size: info.Size(), ModTime: info.ModTime().UnixNano()}
}

// set ignores an issue of a file, or lists it again.
func (s *ignoredIssueStore) set(path string, kind string, ignored bool) error {
	record := ignoredIssue{}
	if ignored {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		record = ignoredIssueOf(info)
	}
	path = filepath.Clean(path)
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if ignored {
		if s.files[path] == nil {
			s.files[path] = map[string]ignoredIssue{}
		}
		s.files[path][kind] = record
	} else {
		delete(s.files[path], kind)
		if len(s.files[path]) == 0 {
			delete(s.files, path)
		}
	}
	return s.save()
}

// follow keeps the issues of the files moved under their new path, and forgets the ones of the
// files deleted.
func (s *ignoredIssueStore) follow(operations []process.Operation) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	changed := false
	for _, op := range operations {
		from := filepath.Clean(op.From)
		records, ok := s.files[from]
		if !ok || op.Error != "" || (op.Kind != process.OP_MOVE && op.Kind != process.OP_DELETE) {
			continue
		}
		delete(s.files, from)
		if op.Kind == process.OP_MOVE {
			s.files[filepath.Clean(op.To)] = records
		}
		changed = true
	}
	if changed {
		s.save()
	}
}

// issueLists are the issues of the library: the ones to look at, and the ones ignored.
type issueLists struct {
	shown, ignored []Issue
}

func (web *Web) issueLists() issueLists {
	return web.derived("issues", func() any {
		lists := issueLists{shown: []Issue{}}
		store := web.ignoredIssues()
		for _, issue := range web.buildIssues() {
			if store.has(issue.File, issue.kind()) {
				lists.ignored = append(lists.ignored, issue)
			} else {
				lists.shown = append(lists.shown, issue)
			}
		}
		return lists
	}).(issueLists)
}

// getIssues lists the problems of the library but the ones ignored, sorted by file. The result is
// shared, it must not be modified.
func (web *Web) getIssues() []Issue {
	return web.issueLists().shown
}

func (web *Web) handleIgnoreIssue() {
	// ignore an issue of a file, or list it again
	web.router.HandleFunc("/issues/ignore", func(w http.ResponseWriter, r *http.Request) {
		lang := web.requestLanguage(r)
		path, kind, ignored := r.PostFormValue("path"), r.PostFormValue("kind"), r.PostFormValue("ignore") != "false"
		lists := web.issueLists()
		issues := lists.shown
		if !ignored {
			issues = lists.ignored
		}
		// the issue the library lists, never the one of the request
		for _, issue := range issues {
			if path == "" || issue.File != path || issue.kind() != kind {
				continue
			}
			if err := web.ignoredIssues().set(issue.File, issue.kind(), ignored); err != nil {
				writeGlobalError(w, http.StatusInternalServerError, lang, err.Error())
				return
			}
			web.invalidateDerived()
			writeJSON(w, http.StatusOK, map[string]any{"ignored": ignored, "issues": len(web.getIssues())})
			return
		}
		writeGlobalError(w, http.StatusBadRequest, lang, "Invalid request")
	}).Methods("POST")
}
