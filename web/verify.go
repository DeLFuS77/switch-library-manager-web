package web

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/awake"
	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

const (
	VERIFY_FILENAME = "verify.json"
	// a damaged file found by a verification, shown in Issues
	NOTE_VERIFY_DAMAGED = "The file is damaged: its data does not match its hashes."
	// a NUP whose files are as they were packed, made of a dump that lacks bytes of its code
	NOTE_VERIFY_CODE   = "The code of the game is damaged in the dump this NUP was made from: dump the game again."
	NOTE_VERIFY_FAILED = "The files could not be checked."
	// the warning of a damaged file in older versions, still in the history of the tasks
	NOTE_VERIFY_DAMAGED_OLD = "The file is damaged or was modified."
	// a file that could not be read (gone, in use, a disk or a share that failed): not damaged
	NOTE_VERIFY_UNREADABLE = "The file could not be read, it was left unchecked."
	// a check of the signatures only that could not read the headers of a file with the keys
	NOTE_VERIFY_NO_SIGNATURES = "The signatures could not be read, it was left unchecked."
	// a NUP checked whole that Eglantine and Lichii, the emulators that open NUP files, do not
	// open, or whose game they cannot start: no failure, the file is sound
	NOTE_VERIFY_EMULATORS_REFUSE   = "Eglantine and Lichii do not open this NUP: the file is whole, but it breaks a rule of these emulators."
	NOTE_VERIFY_EMULATORS_NO_START = "Eglantine and Lichii cannot start the game of this NUP, though the file is whole."
	// a NUP checked whole whose metadata has its types counted from 0
	NOTE_VERIFY_EMULATORS_ZERO_BASED = "Eglantine and Lichii show the name, version and icon of this NUP wrong: the types of its metadata are counted from 0, as a build of the packer of the format wrote them."
)

// what a check of a file ended in, besides sound: its data does not match its hashes (damaged),
// or an NCA is not signed by Nintendo while nothing is damaged (a tool rewrote it, and it usually
// installs and plays: no failure)
const (
	VERIFY_FAILED   = "failed"
	VERIFY_MODIFIED = "modified"
)

// verifyLevel gives the level asked, false for one not known: empty is both, as a check was
// before it had levels, full is hash, as NXPress named it before 1.4.0, and signatures is the
// scope the pages of older versions sent for a check of the signatures only.
func verifyLevel(value string) (string, bool) {
	switch value {
	case "", tasklog.VERIFY_LEVEL_BOTH:
		return tasklog.VERIFY_LEVEL_BOTH, true
	case tasklog.VERIFY_LEVEL_HASH, "full":
		return tasklog.VERIFY_LEVEL_HASH, true
	case tasklog.VERIFY_LEVEL_SIGNATURE, "signatures":
		return tasklog.VERIFY_LEVEL_SIGNATURE, true
	}
	return "", false
}

// allowed values of verify_interval_days; 0 disables scheduled verification
var allowedVerifyIntervals = map[int]struct{}{0: {}, 7: {}, 30: {}}

// verifyRecord is the result of checking a file, valid while its size and modification
// time do not change.
type verifyRecord struct {
	Size    int64     `json:"size"`
	ModTime int64     `json:"mod_time"`
	OK      bool      `json:"ok"`
	Reason  string    `json:"reason,omitempty"`
	Checked time.Time `json:"checked"`
	// NCA files rewritten by a tool whose data matched all its hashes
	Modified bool `json:"modified,omitempty"`
	// some sections of those files could not be checked on their own (the romfs of an
	// update): not damaged, but not proven sound enough to delete another copy for it
	Partial bool `json:"partial,omitempty"`
	// the version of the check that gave the result
	Checker int `json:"checker,omitempty"`
}

// verifyChecker is the version of the check. Version 2 reads every NCZ that nsz writes
// (updates with many sections, block compression) and tells NCA files rewritten by a tool
// apart from damaged ones: files found damaged by an older version are checked again.
// Version 3 reads the hashes of the sections past 4 GB of an NCA: rewritten NCA files of
// big games found intact by an older version are checked again. Version 4 tells a file that
// could not be read (in use, gone, a disk or a share that failed) from a damaged one: files
// found damaged by an older version are checked again. Version 5 reads the code modules of
// the ExeFS of a NUP by their headers: NUP files found sound by an older version are checked
// again.
const verifyChecker = 5

// verifyCheckerDamaged is the oldest version whose damaged files still stand.
const verifyCheckerDamaged = 4

// verifyCheckerNup is the oldest version whose sound NUP files still stand.
const verifyCheckerNup = 5

// verifyCheckerIntact is the oldest version whose rewritten NCA files found intact still stand.
const verifyCheckerIntact = 3

// sound tells a file checked whole and found sound: only such a copy lets another one be
// deleted.
func (r verifyRecord) sound() bool {
	return r.OK && !r.Partial
}

// stale tells a result an older version of the check may have got wrong for the file at path:
// a damage, a rewritten NCA found intact without the hashes of its sections past 4 GB, or a
// NUP found sound without its code read. Other sound files matched the SHA-256 of their
// content IDs, which no version got wrong.
func (r verifyRecord) stale(path string) bool {
	switch {
	case !r.OK:
		return r.Checker < verifyCheckerDamaged
	case switchfs.IsNupFile(path):
		return r.Checker < verifyCheckerNup
	}
	return r.Modified && r.Checker < verifyCheckerIntact
}

// signatureRecord is what a check of the signatures found in a file, valid while its size and
// modification time do not change: the NCA files not signed by Nintendo, or why its headers
// could not be read with the keys (they are not read again while the file does not change).
type signatureRecord struct {
	Size     int64     `json:"size"`
	ModTime  int64     `json:"mod_time"`
	Unsigned []string  `json:"unsigned,omitempty"`
	Error    string    `json:"error,omitempty"`
	Checked  time.Time `json:"checked"`
}

// verifyStore keeps the results in verify.json in the data folder.
type verifyStore struct {
	mutex   sync.Mutex
	path    string
	records map[string]verifyRecord
	// the signatures, checked with the whole files or on their own
	signatures map[string]signatureRecord
	// when the last verification finished
	LastRun time.Time
	// changed with every result, for what is computed from them, and the one last saved
	version atomic.Uint64
	saved   atomic.Uint64
	// one save at a time
	saving sync.Mutex
}

// SavedVersion is the version of the results last saved: while a check runs, every two
// minutes instead of with every file.
func (s *verifyStore) SavedVersion() uint64 {
	return s.saved.Load()
}

// Version changes with every result recorded.
func (s *verifyStore) Version() uint64 {
	return s.version.Load()
}

type verifyFile struct {
	LastRun    time.Time                  `json:"last_run"`
	Records    map[string]verifyRecord    `json:"records"`
	Signatures map[string]signatureRecord `json:"signatures,omitempty"`
}

func loadVerifyStore(dataFolder string) *verifyStore {
	store := &verifyStore{path: filepath.Join(dataFolder, VERIFY_FILENAME), records: map[string]verifyRecord{}, signatures: map[string]signatureRecord{}}
	if data, ok := durable.ReadStore(store.path); ok {
		saved := verifyFile{}
		if durable.ParseStore(store.path, data, &saved) == nil && saved.Records != nil {
			store.records = saved.Records
			store.LastRun = saved.LastRun
			if saved.Signatures != nil {
				store.signatures = saved.Signatures
			}
		}
	}
	return store
}

// reload reads the results file again, after it was replaced.
func (s *verifyStore) reload() {
	loaded := loadVerifyStore(filepath.Dir(s.path))
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.records = loaded.records
	s.signatures = loaded.signatures
	s.LastRun = loaded.LastRun
}

func (s *verifyStore) save() error {
	// one save at a time: an older one never ends after a newer one
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mutex.Lock()
	// without indentation: tens of thousands of records, read only by the app
	data, err := json.Marshal(verifyFile{LastRun: s.LastRun, Records: s.records, Signatures: s.signatures})
	version := s.version.Load()
	s.mutex.Unlock()
	defer s.saved.Store(version)
	if err != nil {
		return err
	}
	return durable.WriteFile(s.path, data)
}

// current returns the record of a file if it is still valid for the file as it is now.
func (s *verifyStore) current(path string, info os.FileInfo) (verifyRecord, bool) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	record, ok := s.records[path]
	if !ok || record.Size != info.Size() || record.ModTime != info.ModTime().UnixNano() || record.stale(path) {
		return verifyRecord{}, false
	}
	return record, true
}

// follow keeps the results of the files the organizer moved, under their new path, and
// forgets the ones it deleted: a file moved keeps its content, and would otherwise be
// checked again as a new file.
func (s *verifyStore) follow(operations []process.Operation) {
	changed := false
	for _, op := range operations {
		if op.Error != "" {
			continue
		}
		switch op.Kind {
		case process.OP_MOVE:
			changed = s.carry(op.From, op.To, true) || changed
			changed = s.carrySignatures(op.From, op.To) || changed
		case process.OP_DELETE:
			s.mutex.Lock()
			if _, ok := s.records[op.From]; ok {
				delete(s.records, op.From)
				s.version.Add(1)
				changed = true
			}
			s.mutex.Unlock()
		}
	}
	if changed {
		s.save()
	}
}

// carry gives the file at to the result of the file at from, when the result is still
// valid for from as it was and to has the same size: the same content, written by the app
// (moved, or compressed and checked byte by byte against it). With moved the result of
// from is forgotten.
func (s *verifyStore) carry(from string, to string, moved bool) bool {
	info, err := os.Stat(to)
	if err != nil || info.IsDir() {
		return false
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	record, ok := s.records[from]
	if !ok {
		return false
	}
	if moved {
		delete(s.records, from)
		// a move keeps the size and the time of the file: a file changed after it was checked,
		// even to the same size, or a result too old, does not count as checked
		if record.Size != info.Size() || record.ModTime != info.ModTime().UnixNano() || record.stale(from) {
			s.version.Add(1)
			return true
		}
	}
	record.Size, record.ModTime = info.Size(), info.ModTime().UnixNano()
	s.records[to] = record
	s.version.Add(1)
	return true
}

// carrySignatures gives the file moved from one path to another the result of the check of its
// signatures, when it is still valid for the file: a file renamed, by {MODIFIED} too, stays
// known as modified (#255).
func (s *verifyStore) carrySignatures(from string, to string) bool {
	info, err := os.Stat(to)
	if err != nil || info.IsDir() {
		return false
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	record, ok := s.signatures[from]
	if !ok {
		return false
	}
	delete(s.signatures, from)
	s.version.Add(1)
	if record.Size == info.Size() && record.ModTime == info.ModTime().UnixNano() {
		s.signatures[to] = record
	}
	return true
}

// inherit gives a file the app made from another one and checked against it (an NSZ of an
// NSP, an NSP of an XCI) the results of that one, while they are still valid: it holds the
// same NCA files, signed or not.
func (s *verifyStore) inherit(original string, made string) {
	info, err := os.Stat(original)
	if err != nil {
		return
	}
	record, ok := s.current(original, info)
	if !ok {
		return
	}
	madeInfo, err := os.Stat(made)
	if err != nil {
		return
	}
	record.Size, record.ModTime = madeInfo.Size(), madeInfo.ModTime().UnixNano()
	s.set(made, record)
	if signed, ok := s.signatureResult(original, info); ok && signed.Error == "" {
		s.setSignatures(made, madeInfo, signed.Unsigned)
	}
	s.save()
}

// remember keeps the result of a check another task made of a file (a compression reads
// its original whole, a decompression or conversion checks what it wrote), so it is not
// checked again by the next file check. A failed check is left to the file check, which
// tells modified files from damaged ones.
func (s *verifyStore) remember(path string, check switchfs.FileCheck) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return
	}
	s.set(path, verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), OK: true, Checked: time.Now(),
		Modified: len(check.Modified) > 0, Partial: check.Partial, Checker: verifyChecker})
	s.save()
}

// markDamaged keeps a file another task found damaged while reading it whole (a compression
// hashes every NCA of the original with the check of the files), so it is listed in Issues and
// not offered again to compress while it does not change.
func (s *verifyStore) markDamaged(path string, reason string) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return
	}
	s.set(path, verifyRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), OK: false, Reason: reason, Checked: time.Now(), Checker: verifyChecker})
	s.save()
}

// adoptMoved gives the files of the library without a result the result of a file that is
// gone, when both have exactly the same size and modification time (to the nanosecond): a
// file moved on the same disk keeps them, as the organizer of older versions moved files
// without their results. A size and time shared by several files are left alone. It gives
// how many files got their result back.
func (s *verifyStore) adoptMoved(paths []string, infos []os.FileInfo) int {
	type key struct{ size, time int64 }
	current := make(map[string]bool, len(paths))
	for _, path := range paths {
		current[path] = true
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	// the results of files gone, by size and time; nil when several share them
	orphans := map[key]*string{}
	for path, record := range s.records {
		if current[path] {
			continue
		}
		k := key{record.Size, record.ModTime}
		if _, seen := orphans[k]; seen {
			orphans[k] = nil
			continue
		}
		owner := path
		orphans[k] = &owner
	}
	if len(orphans) == 0 {
		return 0
	}
	// the files without a result, by size and time; two of the same are left alone too
	homeless := map[key]int{}
	for i, path := range paths {
		if infos[i] == nil {
			continue
		}
		if _, ok := s.records[path]; !ok {
			homeless[key{infos[i].Size(), infos[i].ModTime().UnixNano()}]++
		}
	}
	adopted := 0
	for i, path := range paths {
		info := infos[i]
		if info == nil || info.IsDir() {
			continue
		}
		if _, ok := s.records[path]; ok {
			continue
		}
		k := key{info.Size(), info.ModTime().UnixNano()}
		owner := orphans[k]
		if owner == nil || homeless[k] != 1 {
			continue
		}
		s.records[path] = s.records[*owner]
		delete(s.records, *owner)
		delete(orphans, k)
		adopted++
	}
	if adopted > 0 {
		s.version.Add(1)
	}
	return adopted
}

// adoptRelocated gives the files of the library without a result the result of a file that is
// gone and had the same name, size and modification time: the folder of the library changed (a
// path changed in Docker, a disk mounted somewhere else) or the files were moved outside Organize.
// The results of the check and those of the signatures follow their files each on their own; a
// file that has one keeps it, and a name, size and time shared by several files are left alone.
// Only the files whose names match are looked at. It gives how many results moved.
func (s *verifyStore) adoptRelocated(paths []string) int {
	current := make(map[string]bool, len(paths))
	for _, path := range paths {
		current[path] = true
	}
	// the files without a result and the results of files no longer in the library, by name
	type candidates struct {
		homeless map[string][]string
		orphans  map[string][]string
	}
	gather := func(has func(string) bool, recorded func(func(string))) candidates {
		found := candidates{homeless: map[string][]string{}, orphans: map[string][]string{}}
		for _, path := range paths {
			if !has(path) {
				name := filepath.Base(path)
				found.homeless[name] = append(found.homeless[name], path)
			}
		}
		if len(found.homeless) == 0 {
			return found
		}
		recorded(func(path string) {
			if name := filepath.Base(path); !current[path] && found.homeless[name] != nil {
				found.orphans[name] = append(found.orphans[name], path)
			}
		})
		return found
	}
	s.mutex.Lock()
	results := gather(func(path string) bool { _, ok := s.records[path]; return ok }, func(each func(string)) {
		for path := range s.records {
			each(path)
		}
	})
	signatures := gather(func(path string) bool { _, ok := s.signatures[path]; return ok }, func(each func(string)) {
		for path := range s.signatures {
			each(path)
		}
	})
	s.mutex.Unlock()
	if len(results.orphans) == 0 && len(signatures.orphans) == 0 {
		return 0
	}

	// the files of the library whose names match, and whether the old paths are gone
	toStat, toCheck := []string{}, []string{}
	looked := map[string]bool{}
	for _, found := range []candidates{results, signatures} {
		for name, orphans := range found.orphans {
			for _, path := range found.homeless[name] {
				if !looked[path] {
					looked[path] = true
					toStat = append(toStat, path)
				}
			}
			for _, path := range orphans {
				if !looked[path] {
					looked[path] = true
					toCheck = append(toCheck, path)
				}
			}
		}
	}
	infos := map[string]os.FileInfo{}
	for i, info := range statFiles(toStat, 16) {
		if info != nil && !info.IsDir() {
			infos[toStat[i]] = info
		}
	}
	gone := map[string]bool{}
	for i, missing := range goneFiles(toCheck, 16) {
		gone[toCheck[i]] = missing
	}

	type key struct {
		name        string
		size, mtime int64
	}
	// pairs a file gone with the file of the library of the same name, size and time
	pairs := func(found candidates, stamp func(string) (int64, int64, bool)) map[string]string {
		sources, targets := map[key][]string{}, map[key][]string{}
		for name, orphans := range found.orphans {
			for _, path := range orphans {
				if size, mtime, ok := stamp(path); ok && gone[path] {
					k := key{name, size, mtime}
					sources[k] = append(sources[k], path)
				}
			}
			for _, path := range found.homeless[name] {
				if info := infos[path]; info != nil {
					k := key{name, info.Size(), info.ModTime().UnixNano()}
					targets[k] = append(targets[k], path)
				}
			}
		}
		moves := map[string]string{}
		for k, from := range sources {
			if to := targets[k]; len(from) == 1 && len(to) == 1 {
				moves[from[0]] = to[0]
			}
		}
		return moves
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	moved := 0
	for from, to := range pairs(results, func(path string) (int64, int64, bool) {
		record, ok := s.records[path]
		return record.Size, record.ModTime, ok
	}) {
		// never over a result found meanwhile
		if _, taken := s.records[to]; taken {
			continue
		}
		s.records[to] = s.records[from]
		delete(s.records, from)
		moved++
	}
	for from, to := range pairs(signatures, func(path string) (int64, int64, bool) {
		record, ok := s.signatures[path]
		return record.Size, record.ModTime, ok
	}) {
		if _, taken := s.signatures[to]; taken {
			continue
		}
		s.signatures[to] = s.signatures[from]
		delete(s.signatures, from)
		moved++
	}
	if moved > 0 {
		s.version.Add(1)
	}
	return moved
}

// goneFiles tells, with several workers at once, which files do not exist: a file that cannot be
// looked at for another reason (a share not answering) is not taken as gone.
func goneFiles(paths []string, workers int) []bool {
	gone := make([]bool, len(paths))
	jobs := make(chan int)
	var wait sync.WaitGroup
	for w := 0; w < workers; w++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for i := range jobs {
				_, err := os.Stat(paths[i])
				gone[i] = errors.Is(err, fs.ErrNotExist)
			}
		}()
	}
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	wait.Wait()
	return gone
}

// why tells why a file without a valid record is checked: it was never checked, it changed
// since, or an older version of the check may have got it wrong.
func (s *verifyStore) why(path string, info os.FileInfo) string {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	record, ok := s.records[path]
	switch {
	case !ok:
		return VERIFY_WHY_NEW
	case record.Size != info.Size() || record.ModTime != info.ModTime().UnixNano():
		return VERIFY_WHY_CHANGED
	case record.stale(path):
		return VERIFY_WHY_IMPROVED
	}
	return VERIFY_WHY_AGAIN
}

// the reasons a file is checked; signature: its data was checked before, only its signatures
// are checked
const (
	VERIFY_WHY_NEW       = "new"
	VERIFY_WHY_CHANGED   = "changed"
	VERIFY_WHY_IMPROVED  = "improved"
	VERIFY_WHY_AGAIN     = "again"
	VERIFY_WHY_SIGNATURE = "signature"
)

func (s *verifyStore) set(path string, record verifyRecord) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.records[path] = record
	s.version.Add(1)
}

// setSignatures keeps what a check of the signatures of a file found.
func (s *verifyStore) setSignatures(path string, info os.FileInfo, unsigned []string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.signatures[path] = signatureRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), Unsigned: unsigned, Checked: time.Now()}
	s.version.Add(1)
}

// signaturesFailed keeps that the headers of a file could not be read with the keys, so they are
// not read again while the file does not change.
func (s *verifyStore) signaturesFailed(path string, info os.FileInfo, reason string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.signatures[path] = signatureRecord{Size: info.Size(), ModTime: info.ModTime().UnixNano(), Error: reason, Checked: time.Now()}
	s.version.Add(1)
}

// signatureResult returns what the check of the signatures of a file found, if it is still
// valid for the file as it is now.
func (s *verifyStore) signatureResult(path string, info os.FileInfo) (signatureRecord, bool) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	record, ok := s.signatures[path]
	if !ok || record.Size != info.Size() || record.ModTime != info.ModTime().UnixNano() {
		return signatureRecord{}, false
	}
	return record, true
}

// whySignatures tells why the signatures of a file without a valid record are checked: they
// were never checked, or the file changed since.
func (s *verifyStore) whySignatures(path string, info os.FileInfo) string {
	if _, ok := s.signatureResult(path, info); ok {
		return VERIFY_WHY_AGAIN
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	if _, ok := s.signatures[path]; ok {
		return VERIFY_WHY_CHANGED
	}
	return VERIFY_WHY_NEW
}

// unsigned lists the files with NCA files not signed by Nintendo, while they did not change.
func (s *verifyStore) unsigned() map[string][]string {
	s.mutex.Lock()
	records := make(map[string]signatureRecord, len(s.signatures))
	for path, record := range s.signatures {
		if len(record.Unsigned) > 0 {
			records[path] = record
		}
	}
	s.mutex.Unlock()
	result := map[string][]string{}
	for path, record := range records {
		if info, err := os.Stat(path); err == nil && info.Size() == record.Size && info.ModTime().UnixNano() == record.ModTime {
			result[path] = record.Unsigned
		}
	}
	return result
}

// foundDamaged tells whether a file, unchanged since, was found damaged, also by an older
// version of the check: a deletion must not rely on it until it is checked again.
func (s *verifyStore) foundDamaged(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	record, ok := s.records[path]
	return ok && !record.OK && record.Size == info.Size() && record.ModTime == info.ModTime().UnixNano()
}

// stillDamaged tells whether a file is, as it is now, the one the current check found damaged
// by its contents: what deleting it as of no use relies on.
func (s *verifyStore) stillDamaged(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	record, ok := s.records[path]
	return ok && !record.OK && !record.stale(path) && record.Size == info.Size() && record.ModTime == info.ModTime().UnixNano()
}

// damaged returns the files found damaged that are still unchanged, by path.
func (s *verifyStore) damaged() map[string]string {
	s.mutex.Lock()
	records := make(map[string]verifyRecord, len(s.records))
	for path, record := range s.records {
		records[path] = record
	}
	s.mutex.Unlock()

	result := map[string]string{}
	for path, record := range records {
		if record.OK || record.stale(path) {
			continue
		}
		if info, err := os.Stat(path); err == nil && info.Size() == record.Size && info.ModTime().UnixNano() == record.ModTime {
			result[path] = record.Reason
		}
	}
	return result
}

// flaggedNow gives why a file was found damaged and the names of its NCA files not signed by
// Nintendo, as damaged and unsigned list them: the file is looked at on the disk only when it has
// one or the other, to see it did not change since.
func (s *verifyStore) flaggedNow(path string) (reason string, damaged bool, unsigned []string) {
	s.mutex.Lock()
	record, hasRecord := s.records[path]
	hasRecord = hasRecord && !record.OK && !record.stale(path)
	signature, hasSignature := s.signatures[path]
	hasSignature = hasSignature && len(signature.Unsigned) > 0
	s.mutex.Unlock()
	if !hasRecord && !hasSignature {
		return "", false, nil
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", false, nil
	}
	if hasRecord && record.Size == info.Size() && record.ModTime == info.ModTime().UnixNano() {
		reason, damaged = record.Reason, true
	}
	if hasSignature && signature.Size == info.Size() && signature.ModTime == info.ModTime().UnixNano() {
		unsigned = signature.Unsigned
	}
	return reason, damaged, unsigned
}

// checkedSizes gives the size each file had for its last result of its hashes that stands, by
// clean path: a file of the library of the same size counts as checked, without looking at it on
// the disk. A result of the signatures alone does not count: it does not read the data.
func (s *verifyStore) checkedSizes() map[string]int64 {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	hashes := make(map[string]int64, len(s.records))
	for path, record := range s.records {
		if !record.stale(path) {
			hashes[filepath.Clean(path)] = record.Size
		}
	}
	return hashes
}

// checkedPartly tells whether the last check of a file, still the same, could not check all of
// it: a copy whose NCA files a tool rewrote, with sections that cannot be checked on their own.
func (web *Web) checkedPartly(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	record, ok := web.verifications().current(path, info)
	return ok && record.Partial
}

// checkedSignatures tells what the last check of a file, still the same, found: an original, checked
// whole and sound with every NCA signed by Nintendo, or a modified one, with an NCA that is not or
// that a tool rewrote. Neither when it is not known: not checked, or found damaged.
func (web *Web) checkedSignatures(path string) (original bool, modified bool) {
	info, err := os.Stat(path)
	if err != nil {
		return false, false
	}
	store := web.verifications()
	record, hashed := store.current(path, info)
	signed, ok := store.signatureResult(path, info)
	if len(signed.Unsigned) > 0 || (hashed && record.Modified) {
		return false, true
	}
	return ok && signed.Error == "" && hashed && record.sound(), false
}

// maybeOnlyOriginal tells whether deleting a file for the copy that stays may lose the only original
// (#274): that copy is modified, and this one is not known to be.
func (web *Web) maybeOnlyOriginal(path string, kept string) bool {
	if _, modified := web.checkedSignatures(kept); !modified {
		return false
	}
	_, modified := web.checkedSignatures(path)
	return !modified
}

// keptSignatures tells whether an original would go for a copy whose signatures are not known: only
// its hashes were checked, by the check of the files or by the task that wrote it. waits is false when
// checking it again would not tell: its headers could not be read, or it is a NUP or a .nx.
func (web *Web) keptSignatures(path string, kept string) (unknown bool, waits bool) {
	info, err := os.Stat(kept)
	if err != nil {
		return false, false
	}
	signed, ok := web.verifications().signatureResult(kept, info)
	if ok && signed.Error == "" {
		return false, false
	}
	original, _ := web.checkedSignatures(path)
	return original, original && !ok && !switchfs.IsEmulatorFile(kept)
}

// maybeOriginals are the duplicates that may be the only original of what they hold, as the copy the
// library keeps is modified: the check of the library looks at them too, as nothing else would.
func (web *Web) maybeOriginals() []string {
	_, localDB := web.state.get()
	if localDB == nil {
		return nil
	}
	paths := []string{}
	for file, skipped := range localDB.Skipped {
		if skipped.ReasonCode == db.REASON_DUPLICATE && !skipped.OtherVersion && !db.KeptInOtherFormat(file, skipped) &&
			slices.Contains(verifyExtensions, strings.ToLower(filepath.Ext(file.FileName))) && web.maybeOnlyOriginal(file.Path(), keptBy(skipped.ReasonText)) {
			paths = append(paths, file.Path())
		}
	}
	sort.Strings(paths)
	return paths
}

// originalLeftOut tells whether a check of files found one of them modified that the library keeps
// instead of an original, or the original: with the app choosing, a scan puts that in its place
// (see db.LocalSwitchDBManager.CheckedSignatures).
func (web *Web) originalLeftOut(checked map[string]bool) bool {
	options := settings.ReadSettings(web.dataFolder).OrganizeOptions
	_, localDB := web.state.get()
	if options.KeepDuplicate != settings.KEEP_AUTO || localDB == nil {
		return false
	}
	// a copy chosen in Issues stays
	chosen := map[string]bool{}
	for _, path := range options.KeepFiles {
		chosen[filepath.Clean(path)] = true
	}
	for file, skipped := range localDB.Skipped {
		kept := filepath.Clean(keptBy(skipped.ReasonText))
		if skipped.ReasonCode != db.REASON_DUPLICATE || skipped.OtherVersion || db.KeptInOtherFormat(file, skipped) || chosen[kept] || (!checked[file.Path()] && !checked[kept]) {
			continue
		}
		if original, _ := web.checkedSignatures(file.Path()); original {
			if _, modified := web.checkedSignatures(kept); modified {
				return true
			}
		}
	}
	return false
}

func (web *Web) verifications() *verifyStore {
	web.verifyOnce.Do(func() {
		if web.verify == nil {
			web.verify = loadVerifyStore(web.dataFolder)
		}
	})
	return web.verify
}

// NOTE_VERIFY_PREPARING is the message of a verification while it makes its list of files.
const NOTE_VERIFY_PREPARING = "Preparing the list of files to check..."

// statFiles looks at files with several workers at once, as a NAS answers each one slowly;
// a file that cannot be looked at is nil.
func statFiles(paths []string, workers int) []os.FileInfo {
	infos := make([]os.FileInfo, len(paths))
	jobs := make(chan int)
	var wait sync.WaitGroup
	for w := 0; w < workers; w++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for i := range jobs {
				if info, err := os.Stat(paths[i]); err == nil {
					infos[i] = info
				}
			}
		}()
	}
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	wait.Wait()
	return infos
}

// the game files a check goes through: NUP and .nx files have their hashes checked, not signatures
var verifyExtensions = []string{".nsp", ".nsz", ".xci", ".xcz", ".nup", ".nx"}

// verifyLibraryFile checks one file: every NCA against its content ID (NSZ and XCZ files
// decompressed), and an NCA that does not match it against the hashes of its data, to
// tell one rewritten by a tool from a damaged one; every file of a NUP against its SHA-256.
var verifyLibraryFile = func(ctx context.Context, path string, progress func(int64, int64)) (switchfs.FileCheck, error) {
	return switchfs.VerifyFile(ctx, path, progress)
}

// checkFileSignatures checks the signature of Nintendo on the header of every NCA of a file.
var checkFileSignatures = switchfs.CheckSignatures

// missingKey tells a failure for a key prod.keys does not have: the file is not to blame, and
// it is checked again once the keys are there.
func missingKey(err error) bool {
	var missing *switchfs.MissingKeyError
	return errors.As(err, &missing)
}

// notContentError is a failure that tells nothing of what a file holds: the file could not be
// read (gone, in use by another program, a disk or a network share that failed, changed while
// it was read), or what failed was the copy written from it. Only what a file holds tells it
// damaged.
type notContentError struct{ err error }

func (e *notContentError) Error() string { return e.err.Error() }
func (e *notContentError) Unwrap() error { return e.err }

// notContent tells a failure that is not of what the file holds (see notContentError).
func notContent(err error) bool {
	var wrapped *notContentError
	return errors.As(err, &wrapped)
}

// readFailure gives the error of reading the file at path, as it was before (its size and
// time), as a notContentError when the file could not be read: else as it is.
func readFailure(path string, before os.FileInfo, err error) error {
	if err == nil || errors.Is(err, context.Canceled) || notContent(err) || !unreadable(path, before, err) {
		return err
	}
	return &notContentError{err}
}

// unreadable tells a check that failed on reading the file, not on what it holds: the system
// refused or failed a read (the file is gone or in use, the disk or the share failed), or the
// file is no longer there as it was (a share that dropped, a file still being copied).
func unreadable(path string, before os.FileInfo, err error) bool {
	var pathError *fs.PathError
	if errors.As(err, &pathError) {
		return true
	}
	// the error of a read can reach the check in other words: the file must still be there,
	// the same, and open
	info, statErr := os.Stat(path)
	if statErr != nil || before == nil || info.Size() != before.Size() || !info.ModTime().Equal(before.ModTime()) {
		return true
	}
	file, openErr := os.Open(path)
	if openErr != nil {
		return true
	}
	file.Close()
	return false
}

// files checked again by a scheduled verification once their last check is this old
// (see recheckAfter); new and changed files are always checked
const (
	verifyRecheckChanged = time.Duration(0)
	verifyRecheckAll     = time.Duration(-1)
	// the results are saved this often, so a stopped verification goes on where it was
	verifySaveInterval = 2 * time.Minute
)

// verify speeds: how many files are checked at the same time
const (
	VERIFY_SPEED_LOW    = "low"
	VERIFY_SPEED_NORMAL = "normal"
	VERIFY_SPEED_FAST   = "fast"
)

var allowedVerifySpeeds = map[string]struct{}{"": {}, VERIFY_SPEED_LOW: {}, VERIFY_SPEED_NORMAL: {}, VERIFY_SPEED_FAST: {}}

// verifyWorkers returns how many files are checked at the same time. Compressed files are
// decompressed to be checked, which keeps one processor core busy per file; the files of a
// NAS are spread over several disks, so reading a few at once costs little.
func verifyWorkers(speed string, cores int) int {
	workers := 1
	switch speed {
	case VERIFY_SPEED_LOW:
		return 1
	case VERIFY_SPEED_FAST:
		workers = min(cores-1, 8)
	default:
		workers = min(cores/2, 4)
	}
	return max(workers, 1)
}

// startVerification checks the files of the library in the background; with onlyChanged
// only the files that are new or changed since they were last checked. It returns false
// if a compression or verification is already running.
func (web *Web) startVerification(onlyChanged bool, trigger string) bool {
	recheck := verifyRecheckAll
	if onlyChanged {
		recheck = verifyRecheckChanged
	}
	return web.startVerificationOf(nil, recheck, trigger)
}

// startVerificationOf checks the given files at the level both (see startVerificationAt).
func (web *Web) startVerificationOf(paths []string, recheck time.Duration, trigger string) bool {
	return web.startVerificationAt(tasklog.VERIFY_LEVEL_BOTH, paths, recheck, trigger)
}

// startVerificationAt checks the given files, or every file of the library when paths is nil, at
// a level: the signatures of Nintendo from the headers, the hashes of all the data, or both. It
// checks all of them (verifyRecheckAll), the new and changed ones (verifyRecheckChanged), or also
// the ones last checked longer ago than recheck. The files never checked go first, then the ones
// checked the longest ago. A file whose data does not match its hashes ends failed; one with an
// NCA not signed by Nintendo and nothing damaged ends modified, which is no failure. With both,
// the hashes are checked even when the signatures fail.
func (web *Web) startVerificationAt(level string, paths []string, recheck time.Duration, trigger string) bool {
	return web.startVerificationSince(level, paths, recheck, trigger, time.Now())
}

// resumeVerification goes on with a check the app was stopped in the middle of: the files it
// checked since it began are left out, whatever it was asked to check again.
func (web *Web) resumeVerification(resume *tasklog.Resume) bool {
	recheck := resume.Recheck
	if recheck != 0 {
		// all the files, or the ones of a check that went on before: those checked since the check
		// began are done. Counted again each time: kept as it was the first one, a check stopped
		// every night had the files of its first nights due again, and never ended
		recheck = max(time.Since(resume.Since), time.Second)
	}
	return web.startVerificationSince(resume.Level, resume.Paths, recheck, tasklog.TRIGGER_RESUME, resume.Since)
}

// startVerificationSince is startVerificationAt for a check that began at since, before the app
// was started again. A check asked by the user (or by the queue) goes on after a restart; a
// scheduled one waits for the next background hours, and the automations start theirs again.
func (web *Web) startVerificationSince(level string, paths []string, recheck time.Duration, trigger string, since time.Time) bool {
	level, _ = verifyLevel(level)
	hashes, signatures := level != tasklog.VERIFY_LEVEL_SIGNATURE, level != tasklog.VERIFY_LEVEL_HASH
	web.compressor.mutex.Lock()
	if web.filesTaken() {
		web.compressor.mutex.Unlock()
		return false
	}
	ctx, cancel := context.WithCancel(context.Background())
	web.compressor.cancel, web.compressor.kind, web.compressor.taskId = cancel, tasklog.TASK_VERIFY, 0
	web.compressor.awake = awake.Keep()
	web.compressor.mutex.Unlock()

	store := web.verifications()
	taskId := web.taskLog().Start(tasklog.TASK_VERIFY, trigger)
	web.taskLog().SetVerifyLevel(taskId, level, false)
	resumable := trigger == tasklog.TRIGGER_MANUAL || trigger == tasklog.TRIGGER_RESUME
	if resumable {
		// the files as asked: nil for the whole library, read again then
		web.taskLog().SetResume(taskId, &tasklog.Resume{Paths: paths, Level: level, Recheck: recheck, Since: since})
	}
	go func() {
		defer func() {
			web.releaseFiles()
			cancel()
			// the files are free: the next task of the queue
			go web.runQueue()
		}()
		// a panic outside the check of a file (each file has its own): the task ends failed with
		// the results it has, the files are let go, and it is not started again after a restart
		defer func() {
			if recovered := recover(); recovered != nil {
				note := web.crashed(tasklog.TASK_VERIFY, recovered)
				if err := store.save(); err != nil {
					web.sugarLogger.Warnf("Failed to save the verification results: %v", err)
				}
				web.taskLog().SetResume(taskId, nil)
				web.taskLog().Finish(taskId, note)
			}
		}()

		// making the list of a big library on a NAS takes a while: the task says so
		web.taskLog().Progress(taskId, 0, 0, NOTE_VERIFY_PREPARING)
		files, breakdown, total := web.filesToVerify(store, paths, hashes, signatures, recheck)
		web.taskLog().SetBreakdown(taskId, breakdown)
		// a check that reads no file whole counts its files, not megabytes
		byFiles := total == 0
		web.taskLog().SetVerifyLevel(taskId, level, byFiles)
		names := make([]string, len(files))
		for i, file := range files {
			names[i] = filepath.Base(file.path)
		}
		web.taskLog().SetPlan(taskId, names)

		workers := min(verifyWorkers(settings.ReadSettings(web.dataFolder).VerifySpeed, runtime.NumCPU()), max(len(files), 1))
		// a check keeps one processor busy per file, as Settings tells: the LZ4 blocks of the
		// extra compression of NXPress (NCZSECT3) are made again on one thread, not on every
		// processor of the server for each file checked at once
		run := &verifyRun{web: web, ctx: switchfs.WithThreads(ctx, 1), store: store, taskId: taskId, trigger: trigger, hashes: hashes, signatures: signatures,
			files: files, total: total, byFiles: byFiles, partial: make([]int64, workers), laneNames: make([]string, workers),
			laneSizes: make([]int64, workers), lastSave: time.Now()}
		web.taskLog().SetWorkers(taskId, workers, 0)
		var wait sync.WaitGroup
		for worker := 0; worker < workers; worker++ {
			wait.Add(1)
			go func(worker int) {
				defer wait.Done()
				run.work(worker)
			}(worker)
		}
		wait.Wait()
		run.finish(resumable)
	}()
	return true
}

// verifyPending is a file a check goes through, and what of it is due.
type verifyPending struct {
	path    string
	info    os.FileInfo
	checked time.Time
	// what the file needs checked: its hashes, its signatures
	hash, signature bool
}

// filesToCheck are the files a check of the whole library goes through.
func (web *Web) filesToCheck() []string {
	paths := []string{}
	for _, candidate := range web.libraryFiles(verifyExtensions...) {
		paths = append(paths, candidate.Path)
	}
	return append(paths, web.maybeOriginals()...)
}

// filesToVerify lists the files of paths (the whole library when nil) whose hashes or
// signatures are due, the files never checked or checked longest ago first, and among them by
// name: the count moves from the start, instead of waiting for the biggest files. It tells why
// they are checked, and the bytes the hashes read.
func (web *Web) filesToVerify(store *verifyStore, paths []string, hashes bool, signatures bool, recheck time.Duration) ([]verifyPending, tasklog.VerifyBreakdown, int64) {
	files := []verifyPending{}
	breakdown := tasklog.VerifyBreakdown{}
	var total int64
	// the files of a whole library: results of files gone may belong to files moved
	whole := paths == nil
	if paths == nil {
		paths = web.filesToCheck()
	}
	// the library may still have the paths from before Organize moved the files
	paths = web.moves.resolveAll(paths)
	now := time.Now()
	infos := statFiles(paths, 16)
	if whole {
		if found := store.adoptMoved(paths, infos); found > 0 {
			web.sugarLogger.Infof("[File check] %d files moved by an older version keep their results", found)
		}
	}
	// a result is due when there is none for the file as it is now, or it is older than asked
	due := func(ok bool, checked time.Time) bool {
		return !ok || recheck < 0 || (recheck > 0 && now.Sub(checked) >= recheck)
	}
	for i, path := range paths {
		info := infos[i]
		if info == nil || info.IsDir() {
			continue
		}
		file := verifyPending{path: path, info: info}
		// the task says why its files are checked
		why := VERIFY_WHY_AGAIN
		if hashes {
			record, ok := store.current(path, info)
			if file.hash = due(ok, record.Checked); file.hash {
				file.checked = record.Checked
				if !ok {
					why = store.why(path, info)
				}
			}
		}
		// a NUP or a .nx holds decrypted files, which have no signature to check
		if signatures && !switchfs.IsEmulatorFile(path) {
			signed, ok := store.signatureResult(path, info)
			if file.signature = due(ok, signed.Checked); file.signature && !file.hash {
				file.checked = signed.Checked
				switch {
				case hashes:
					why = VERIFY_WHY_SIGNATURE
				case !ok:
					why = store.whySignatures(path, info)
				}
			}
		}
		if !file.hash && !file.signature {
			continue
		}
		files = append(files, file)
		if file.hash {
			total += info.Size()
		}
		switch why {
		case VERIFY_WHY_NEW:
			breakdown.New++
		case VERIFY_WHY_CHANGED:
			breakdown.Changed++
		case VERIFY_WHY_IMPROVED:
			breakdown.Improved++
		case VERIFY_WHY_SIGNATURE:
			breakdown.Signatures++
		default:
			breakdown.Again++
		}
	}
	sort.SliceStable(files, func(i, j int) bool {
		if !files[i].checked.Equal(files[j].checked) {
			return files[i].checked.Before(files[j].checked)
		}
		return strings.ToLower(filepath.Base(files[i].path)) < strings.ToLower(filepath.Base(files[j].path))
	})
	return files, breakdown, total
}

// verifyRun is what the workers of a check share: take gives each the next file, check checks
// it and record keeps how it ended, report tells the progress and finish how the check went.
// What follows mutex is kept with it held.
type verifyRun struct {
	web        *Web
	ctx        context.Context
	store      *verifyStore
	taskId     int64
	trigger    string
	hashes     bool
	signatures bool
	files      []verifyPending
	// the bytes the hashes read, and whether the progress counts files instead
	total   int64
	byFiles bool

	mutex      sync.Mutex
	next       int
	completed  int64
	partial    []int64
	laneNames  []string
	laneSizes  []int64
	checked    int
	damaged    int
	modified   int
	unread     int // files that could not be read, left unchecked
	lastReport time.Time
	lastSave   time.Time
}

// report tells the progress, at most twice a second unless forced. Called with the mutex held.
func (r *verifyRun) report(name string, force bool) {
	if !force && time.Since(r.lastReport) < 500*time.Millisecond {
		return
	}
	r.lastReport = time.Now()
	// the files checked: one being read is counted once it is done
	if r.byFiles {
		r.web.taskLog().ProgressFiles(r.taskId, r.checked+r.unread, len(r.files), name, r.checked+r.unread, len(r.files), nil)
		return
	}
	done := r.completed
	for _, value := range r.partial {
		done += value
	}
	lanes := []tasklog.Lane{}
	for i, laneName := range r.laneNames {
		if laneName != "" {
			lanes = append(lanes, tasklog.Lane{Name: laneName, Done: r.partial[i], Total: r.laneSizes[i], Kind: tasklog.LaneKind(laneName)})
		}
	}
	r.web.taskLog().ProgressFiles(r.taskId, int(done>>20), int(r.total>>20), name, r.checked+r.unread, len(r.files), lanes)
}

// stopped reports whether the check ends now: it was cancelled, or a scheduled one is out of the
// background hours, and goes on the next time.
func (r *verifyRun) stopped() bool {
	return r.ctx.Err() != nil || (r.trigger == tasklog.TRIGGER_SCHEDULE && !r.web.backgroundAllowed())
}

// work checks the files one after the other until none is left or the check stops.
func (r *verifyRun) work(worker int) {
	for {
		file, ok := r.take(worker)
		if !ok || !r.check(worker, file) {
			return
		}
	}
}

// take gives the next file to a worker, false when none is left or the check stops.
func (r *verifyRun) take(worker int) (verifyPending, bool) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	if r.next >= len(r.files) || r.stopped() {
		return verifyPending{}, false
	}
	file := r.files[r.next]
	r.next++
	name := filepath.Base(file.path)
	r.laneNames[worker], r.laneSizes[worker] = name, file.info.Size()
	r.report(name, true)
	return file, true
}

// check reads the signatures and the hashes of a file, as due, and records how it ended. It
// returns false when the check was cancelled meanwhile.
func (r *verifyRun) check(worker int, file verifyPending) bool {
	name := filepath.Base(file.path)
	// the signatures first: the headers only, read in a moment
	var signed *switchfs.SignatureCheck
	var signErr error
	if file.signature {
		if result, err := safely(func() (switchfs.SignatureCheck, error) { return checkFileSignatures(file.path) }); err == nil {
			signed = &result
		} else {
			signErr = err
		}
	}
	// the hashes even when the signatures fail: only damage makes a file fail
	var check switchfs.FileCheck
	var err error
	if file.hash {
		check, err = safely(func() (switchfs.FileCheck, error) {
			return verifyLibraryFile(r.ctx, file.path, func(fileDone int64, fileTotal int64) {
				r.mutex.Lock()
				r.partial[worker] = fileDone
				r.report(name, false)
				r.mutex.Unlock()
			})
		})
	}

	r.mutex.Lock()
	r.partial[worker] = 0
	r.laneNames[worker] = ""
	if file.hash {
		r.completed += file.info.Size()
	}
	if errors.Is(err, context.Canceled) {
		r.mutex.Unlock()
		return false
	}
	saveNow := r.record(file, name, signed, signErr, check, err)
	r.mutex.Unlock()
	if saveNow {
		if err := r.store.save(); err != nil {
			r.web.sugarLogger.Warnf("Failed to save the verification results: %v", err)
		}
	}
	return true
}

// record keeps the results of a file and tells how it ended, at the level of the check. Called
// with the mutex held; it returns whether the results are to be saved now.
func (r *verifyRun) record(file verifyPending, name string, signed *switchfs.SignatureCheck, signErr error, check switchfs.FileCheck, err error) bool {
	store, taskId := r.store, r.taskId
	// a file that could not be read stays unchecked: in use, gone, or on a disk or a
	// share that failed, it is not damaged
	readErr := err
	if !file.hash {
		readErr = signErr
	}
	// nor is one the check itself failed on
	if readErr != nil && (unreadable(file.path, file.info, readErr) || errors.Is(readErr, errUnexpected)) {
		r.unread++
		r.web.taskLog().Warn(taskId, NOTE_VERIFY_UNREADABLE, name+": "+readErr.Error())
		r.web.taskLog().SkipFileTile(taskId, name, NOTE_VERIFY_UNREADABLE)
		r.report(name, true)
		return false
	}
	switch {
	case signed != nil:
		// Issues lists the files not signed
		store.setSignatures(file.path, file.info, signed.Unsigned)
	case signErr != nil && !missingKey(signErr) && !unreadable(file.path, file.info, signErr):
		// headers the keys cannot read are not read again while the file stays the same
		store.signaturesFailed(file.path, file.info, signErr.Error())
	}
	// a check of the signatures alone that could not read them tells nothing of the file
	if !r.hashes && signed == nil {
		r.unread++
		r.web.taskLog().SkipFileTile(taskId, name, NOTE_VERIFY_NO_SIGNATURES)
		r.report(name, true)
		return false
	}
	if file.hash {
		record := verifyRecord{Size: file.info.Size(), ModTime: file.info.ModTime().UnixNano(), OK: err == nil, Checked: time.Now(),
			Modified: err == nil && len(check.Modified) > 0, Partial: err == nil && check.Partial, Checker: verifyChecker}
		if err != nil {
			record.Reason = "damaged file: " + err.Error()
		}
		store.set(file.path, record)
	}
	// how the file ended, at the level of the check; what was not checked again stands
	// as it was found
	verdict, reason := "", ""
	if r.hashes {
		if file.hash && err != nil {
			verdict, reason = VERIFY_FAILED, err.Error()
		} else if record, ok := store.current(file.path, file.info); !file.hash && ok && !record.OK {
			verdict, reason = VERIFY_FAILED, strings.TrimPrefix(record.Reason, "damaged file: ")
		}
	}
	if r.signatures && verdict == "" {
		if signed == nil && !file.signature {
			if saved, ok := store.signatureResult(file.path, file.info); ok {
				signed = &switchfs.SignatureCheck{Unsigned: saved.Unsigned}
			}
		}
		if signed != nil && len(signed.Unsigned) > 0 {
			verdict = VERIFY_MODIFIED
		}
	}
	switch verdict {
	case VERIFY_FAILED:
		r.damaged++
		note := damagedNote(reason)
		r.web.taskLog().Warn(taskId, note, name+": "+reason)
		r.web.taskLog().AddFileTile(taskId, name, true, note)
	case VERIFY_MODIFIED:
		// told on its cover and in Issues, not as a warning: it is no failure
		r.modified++
		r.web.taskLog().ModifiedFileTile(taskId, name, tasklog.NOTE_VERIFY_UNSIGNED)
	default:
		r.web.taskLog().AddFileTile(taskId, name, false, "")
	}
	if file.hash && err == nil {
		r.tellEmulators(name, check.Emulators)
	}
	r.checked++
	r.web.taskLog().SetVerifyResult(taskId, r.checked, r.damaged, r.modified)
	r.report(name, true)
	saveNow := time.Since(r.lastSave) >= verifySaveInterval
	if saveNow {
		r.lastSave = time.Now()
	}
	return saveNow
}

// damagedNote is how a damaged file is told: a NUP whose files are whole but whose code is
// damaged needs the game dumped again, which its data does not tell.
func damagedNote(reason string) string {
	if strings.HasPrefix(reason, switchfs.NupCodeDamaged) {
		return NOTE_VERIFY_CODE
	}
	return NOTE_VERIFY_DAMAGED
}

// tellEmulators warns of a NUP checked whole that Eglantine and Lichii do not read well, on a
// line of its own: its tile stays sound.
func (r *verifyRun) tellEmulators(name string, emulators *switchfs.NupEmulators) {
	if emulators == nil {
		return
	}
	switch {
	case len(emulators.Refused) > 0:
		reasons := make([]string, len(emulators.Refused))
		for i, issue := range emulators.Refused {
			reasons[i] = issue.String()
		}
		r.web.taskLog().Warn(r.taskId, NOTE_VERIFY_EMULATORS_REFUSE, name+": "+strings.Join(reasons, "; "))
	case emulators.NoStart != nil:
		r.web.taskLog().Warn(r.taskId, NOTE_VERIFY_EMULATORS_NO_START, name+": "+emulators.NoStart.String())
	}
	if emulators.ZeroBased {
		r.web.taskLog().Warn(r.taskId, NOTE_VERIFY_EMULATORS_ZERO_BASED, name+": the types of its metadata are counted from 0")
	}
}

// finish saves the results and ends the task: cancelled, paused until the next background hours,
// or done.
func (r *verifyRun) finish(resumable bool) {
	var failure *tasklog.Note
	// a file that could not be read was gone through too: the next run of the schedule does
	// not start again at once for it
	finished := r.checked+r.unread == len(r.files)
	switch {
	case r.ctx.Err() != nil:
		failure = &tasklog.Note{Text: tasklog.NOTE_COMPRESS_CANCELED}
	case !finished && r.trigger == tasklog.TRIGGER_SCHEDULE:
		// the next scheduled run goes on with the files not checked yet
		r.web.taskLog().Warn(r.taskId, tasklog.NOTE_PAUSED_FOR_HOURS, "")
	}
	// the date of the last check, and the schedule, are of the checks that read the data
	if finished && r.hashes {
		r.store.mutex.Lock()
		r.store.LastRun = time.Now()
		r.store.mutex.Unlock()
	}
	if err := r.store.save(); err != nil {
		r.web.sugarLogger.Warnf("Failed to save the verification results: %v", err)
	}
	// Issues lists the damaged files and the ones not signed
	r.web.invalidateDerived()
	// ended by itself or cancelled: nothing goes on after a restart
	if resumable {
		r.web.taskLog().SetResume(r.taskId, nil)
	}
	r.web.taskLog().Finish(r.taskId, failure)
	// which of two copies the library keeps was chosen before their check
	checked := map[string]bool{}
	for _, file := range r.files[:r.next] {
		checked[file.path] = true
	}
	if r.ctx.Err() == nil && r.web.originalLeftOut(checked) {
		r.web.Rescan(r.trigger)
	}
}

// verifyDue reports whether a scheduled verification should run now.
func verifyDue(s *settings.AppSettings, lastRun time.Time, now time.Time) bool {
	if s.VerifyIntervalDays <= 0 {
		return false
	}
	return lastRun.IsZero() || !now.Before(lastRun.Add(time.Duration(s.VerifyIntervalDays)*24*time.Hour))
}

func (web *Web) HandleVerify() {
	web.router.HandleFunc("/verify/start", func(w http.ResponseWriter, r *http.Request) {
		level, ok := verifyLevel(r.FormValue("level"))
		if !ok {
			writeGlobalError(w, http.StatusBadRequest, web.requestLanguage(r), "Invalid request")
			return
		}
		var paths []string
		switch r.FormValue("scope") {
		case "signatures":
			// the button of the pages of older versions: the signatures only
			level = tasklog.VERIFY_LEVEL_SIGNATURE
		case "space":
			// only the files the Space page needs checked before deleting
			paths = web.spaceVerifyPaths()
		case "inbox":
			// and the files of the library they are copies of, or take the place of
			_, localDB := web.state.get()
			own, others := web.inboxChecks(localDB, inboxOf(settings.ReadSettings(web.dataFolder)))
			paths = append(own, others...)
			if len(paths) == 0 {
				writeJSON(w, http.StatusOK, map[string]any{"nothing": true})
				return
			}
		}
		recheck := verifyRecheckChanged
		if r.FormValue("all") == "true" {
			recheck = verifyRecheckAll
		}
		// nothing new nor changed, and no task that could change files before the check: the
		// page says so, instead of a task that checks nothing (pressed again, as it seemed to do
		// nothing)
		if recheck == verifyRecheckChanged && !web.filesBusy() && len(web.queue().list()) == 0 && web.nothingToVerify(paths, level) {
			writeJSON(w, http.StatusOK, map[string]any{"nothing": true})
			return
		}
		web.startOrQueue(w, QueuedTask{Kind: tasklog.TASK_VERIFY, Paths: paths, Recheck: recheck, Level: level})
	}).Methods("POST")
}

// nothingToVerify tells whether a check of the new and changed files of paths (of the library
// when nil) at a level would find none: each of them was checked as it is now.
func (web *Web) nothingToVerify(paths []string, level string) bool {
	if paths == nil {
		paths = web.filesToCheck()
	}
	paths = web.moves.resolveAll(paths)
	store := web.verifications()
	for i, info := range statFiles(paths, 16) {
		if info == nil || info.IsDir() {
			continue
		}
		if _, ok := store.current(paths[i], info); !ok && level != tasklog.VERIFY_LEVEL_SIGNATURE {
			return false
		}
		if _, ok := store.signatureResult(paths[i], info); !ok && level != tasklog.VERIFY_LEVEL_HASH && !switchfs.IsEmulatorFile(paths[i]) {
			return false
		}
	}
	return true
}

func (s *verifyStore) lastRun() time.Time {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return s.LastRun
}
