package web

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// When the folder of the library changes, a file found at another path with the same name, size
// and modification time keeps the results of its checks and of its signatures; another size or
// time, a file with a result of its own, a file still at its old path and names shared by several
// files get nothing.
func TestResultsFollowRelocatedFiles(t *testing.T) {
	oldFolder, newFolder := t.TempDir(), t.TempDir()
	stamp := time.Date(2026, 11, 1, 10, 0, 0, 123456789, time.UTC)
	write := func(folder, name, content string) (string, os.FileInfo) {
		t.Helper()
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chtimes(path, stamp, stamp)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return path, info
	}
	result := func(info os.FileInfo) verifyRecord {
		return verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), OK: true, Checked: stamp, Checker: verifyChecker}
	}
	signed := func(info os.FileInfo) signatureRecord {
		return signatureRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), Unsigned: []string{"a.nca"}, Checked: stamp}
	}

	moved, movedInfo := write(newFolder, "Game [0100000000010000][v0].nsp", "game")
	resized, _ := write(newFolder, "Resized.nsp", "longer content")
	retimed, retimedInfo := write(newFolder, "Retimed.nsz", "same")
	os.Chtimes(retimed, stamp.Add(time.Second), stamp.Add(time.Second))
	checked, checkedInfo := write(newFolder, "Checked.xci", "xci")
	copied, copiedInfo := write(newFolder, "Copied.nsp", "copy")
	os.MkdirAll(filepath.Join(newFolder, "a"), 0o755)
	os.MkdirAll(filepath.Join(newFolder, "b"), 0o755)
	twinA, twinInfo := write(newFolder, filepath.Join("a", "Twin.nsp"), "twin")
	twinB, _ := write(newFolder, filepath.Join("b", "Twin.nsp"), "twin")
	// the old copy of Copied.nsp is still there
	stillThere, _ := write(oldFolder, "Copied.nsp", "copy")

	gone := func(name string) string { return filepath.Join(oldFolder, "gone", name) }
	ownResult := verifyRecord{Size: checkedInfo.Size(), ModTime: checkedInfo.ModTime().UnixNano(), OK: false, Reason: "own", Checked: stamp, Checker: verifyChecker}
	store := &verifyStore{path: filepath.Join(t.TempDir(), VERIFY_FILENAME),
		records: map[string]verifyRecord{
			gone(filepath.Base(moved)): result(movedInfo),
			gone("Resized.nsp"):        {Size: 4, ModTime: stamp.UnixNano(), OK: true, Checker: verifyChecker},
			gone("Retimed.nsz"):        {Size: retimedInfo.Size(), ModTime: stamp.UnixNano(), OK: true, Checker: verifyChecker},
			gone("Checked.xci"):        result(checkedInfo),
			checked:                    ownResult,
			stillThere:                 result(copiedInfo),
			gone("Twin.nsp"):           result(twinInfo),
		},
		signatures: map[string]signatureRecord{
			gone(filepath.Base(moved)): signed(movedInfo),
			// only the signatures of a file were checked
			gone("Checked.xci"): signed(checkedInfo),
		},
	}
	library := []string{moved, resized, retimed, checked, copied, twinA, twinB}
	if found := store.adoptRelocated(library); found != 3 {
		t.Fatalf("results moved: %d", found)
	}
	if _, ok := store.current(moved, movedInfo); !ok {
		t.Fatal("the moved file keeps its result")
	}
	if _, ok := store.records[gone(filepath.Base(moved))]; ok {
		t.Fatal("the old path is forgotten")
	}
	if _, ok := store.signatureResult(moved, movedInfo); !ok {
		t.Fatal("the moved file keeps its signatures")
	}
	if _, ok := store.signatureResult(checked, checkedInfo); !ok {
		t.Fatal("signatures follow on their own")
	}
	if store.records[checked] != ownResult {
		t.Fatalf("a file with a result keeps its own: %+v", store.records[checked])
	}
	for _, path := range []string{resized, retimed, copied, twinA, twinB} {
		if _, ok := store.records[path]; ok {
			t.Errorf("%s gets no result", filepath.Base(path))
		}
	}
	if _, ok := store.records[stillThere]; !ok {
		t.Fatal("the result of a file still at its path stays")
	}

	// nothing more moves the next time
	if found := store.adoptRelocated(library); found != 0 {
		t.Fatalf("again: %d", found)
	}
}

// After a scan, the results are moved and saved.
func TestScanKeepsRelocatedResults(t *testing.T) {
	web := newTestWeb(t)
	switchDB, localDB := testDatabases(t)
	web.state.set(switchDB, localDB)
	paths := []string{}
	for _, file := range web.libraryFiles(verifyExtensions...) {
		paths = append(paths, file.Path)
	}
	if len(paths) == 0 {
		t.Fatal("no files in the test library")
	}
	info, err := os.Stat(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	store := web.verifications()
	store.set(filepath.Join(t.TempDir(), "gone", filepath.Base(paths[0])), verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), OK: true, Checked: time.Now(), Checker: verifyChecker})
	web.keepRelocatedResults()
	if _, ok := web.verifications().current(paths[0], info); !ok {
		t.Fatal("the file keeps its result")
	}
	if _, ok := loadVerifyStore(web.dataFolder).records[paths[0]]; !ok {
		t.Fatal("saved")
	}
}
