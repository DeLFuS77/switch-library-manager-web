package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"github.com/dtrunk90/switch-library-manager-web/switchfs/nup"
	"github.com/dtrunk90/switch-library-manager-web/switchfs/nxpack"
	"github.com/dtrunk90/switch-library-manager-web/switchfs/optimize"
)

// One NUP (or .nx) per game, for emulators and nx2-flow, as NXPress makes it: the game, its
// newest update and all its DLC, read with prod.keys. Each file of the game is checked by the
// hashes of its NCA first (a file the library checked since it last changed is not read again),
// and the new file is read back whole and checked by the SHA-256 of its files before it gets its
// name next to the game. The files of the game are deleted only then, if asked.

const (
	EMU_PACK_ACTION         = "NUP for emulators"
	NOTE_EMU_PACK_FAILED    = "The NUP of the game could not be made, its files are kept."
	NOTE_EMU_PACK_EXISTS    = "A NUP or .nx of the game with the same name already exists."
	NOTE_EMU_PACK_NOT_BUILT = "This build of the app cannot make NUP files of games."
	NOTE_EMU_PACK_DAMAGED   = "A file of the game is damaged: its NUP is not made, its files are kept."
	NOTE_EMU_PACK_SPARSE    = "This game holds only what its update reads: its NUP needs the update too."
	NOTE_EMU_PACK_KEYS      = "prod.keys is needed to make a NUP of a game."
	NOTE_EMU_PACK_OLD_KEYS  = "This game needs keys of a newer firmware than your prod.keys: its files are kept. Dump the keys of your console again, updated."

	// the formats of the new file, as the task keeps them
	EMU_FORMAT_NUP = "nup"
	EMU_FORMAT_NX  = "nx"

	// the level of zstd of the files of a NUP, as the packer of the format and NXPress
	emuPackLevel = 3
)

var (
	errEmuPackExists  = errors.New("the NUP of the game already exists")
	errEmuPackDamaged = errors.New("a file of the game is damaged")
)

// emuPackName is the name of the NUP (or .nx) of a game, next to its base file, as NXPress
// names it: the game at the version of its newest update.
func emuPackName(name string, titleId string, local *db.SwitchGameFiles, nx bool) string {
	result := safeFileName(name) + " [" + strings.ToUpper(titleId) + "][v" + strconv.Itoa(local.UpdateLevel()) + "]"
	if nx {
		return result + ".nx"
	}
	return result + ".nup"
}

// emuPackSources are the paths of the files a NUP of the game is made of.
func emuPackSources(local *db.SwitchGameFiles) []string {
	sources := []string{}
	for _, file := range gameFiles(local) {
		sources = append(sources, filepath.Join(file.BaseFolder, file.FileName))
	}
	if len(sources) == 0 {
		return nil
	}
	return sources
}

// emuPackUpdate is the version of the update file the NUP of the game holds, 0 without one: a
// game whose base file is of a newer version holds no update.
func emuPackUpdate(local *db.SwitchGameFiles) int {
	if _, ok := local.Updates[local.LatestUpdate]; ok && local.LatestUpdate > 0 && local.LatestUpdate >= local.UpdateLevel() {
		return local.LatestUpdate
	}
	return 0
}

// emuPackTitles are the titles the NUP of the game holds: the game, its update and its DLC.
func emuPackTitles(local *db.SwitchGameFiles) int {
	titles := 1 + len(local.Dlc)
	if emuPackUpdate(local) > 0 {
		titles++
	}
	return titles
}

// emuPackCandidates are the games of the library with no NUP or .nx made of them yet, biggest
// first: the path of a candidate is the one of the base file of the game.
func (web *Web) emuPackCandidates() []CompressCandidate {
	return web.derived("emuPackCandidates", func() any {
		switchDB, localDB := web.state.get()
		candidates := []CompressCandidate{}
		if localDB == nil || !optimize.Built {
			return candidates
		}
		scanned := web.scannedPaths()
		for _, local := range localDB.TitlesMap {
			files := gameFiles(local)
			if files == nil || local.File.Metadata == nil {
				continue
			}
			base := filepath.Join(files[0].BaseFolder, files[0].FileName)
			name := web.gameName(switchDB, local, base)
			made := false
			for _, nx := range []bool{false, true} {
				if scanned[filepath.Clean(filepath.Join(files[0].BaseFolder, emuPackName(name, local.File.Metadata.TitleId, local, nx)))] {
					made = true
				}
			}
			if made {
				continue
			}
			var size int64
			for _, file := range files {
				size += file.Size
			}
			candidates = append(candidates, CompressCandidate{Path: base, Name: name, Kind: "Base", Size: size, Files: len(files),
				Contents: packContents(local), Titles: emuPackTitles(local), Latest: emuPackUpdate(local), Dlcs: len(local.Dlc)})
		}
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].Size == candidates[j].Size {
				return candidates[i].Path < candidates[j].Path
			}
			return candidates[i].Size > candidates[j].Size
		})
		return candidates
	}).([]CompressCandidate)
}

// emuPackTarget is where the NUP (or .nx) of the game whose base file is at path goes, with the
// files it is made of and their size.
func (web *Web) emuPackTarget(path string, name string, nx bool) (target string, sources []string, size int64, err error) {
	local, titleId := web.packGame(path)
	if local == nil {
		return "", nil, 0, errorString("The game is not in your library.")
	}
	sources = web.moves.resolveAll(emuPackSources(local))
	if len(sources) == 0 {
		// the game is the NUP or .nx made of it already, as the library reads it now
		if switchfs.IsEmulatorFile(local.File.ExtendedInfo.FileName) {
			return "", nil, 0, errEmuPackExists
		}
		return "", nil, 0, errorString(NOTE_EMU_PACK_FAILED)
	}
	for _, source := range sources {
		if info, err := os.Stat(source); err == nil {
			size += info.Size()
		}
	}
	if name == "" {
		switchDB, _ := web.state.get()
		name = web.gameName(switchDB, local, path)
	}
	return filepath.Join(filepath.Dir(sources[0]), emuPackName(name, titleId, local, nx)), sources, size, nil
}

// emuFormat is the format a request asks for: a .nx, or a NUP else.
func emuFormat(value string) string {
	if value == EMU_FORMAT_NX {
		return EMU_FORMAT_NX
	}
	return EMU_FORMAT_NUP
}

// emuPackTask is the NUP of a game to make in the background, from its page.
func (web *Web) emuPackTask(titleId string, name string, format string, deleteOriginals bool) (QueuedTask, error) {
	if !optimize.Built {
		return QueuedTask{}, errorString(NOTE_EMU_PACK_NOT_BUILT)
	}
	_, localDB := web.state.get()
	prefix, err := db.TitleIDPrefix(titleId)
	if err != nil || localDB == nil || localDB.TitlesMap[prefix] == nil {
		return QueuedTask{}, errorString("The game is not in your library.")
	}
	sources := emuPackSources(localDB.TitlesMap[prefix])
	if len(sources) == 0 {
		return QueuedTask{}, errorString(NOTE_EMU_PACK_FAILED)
	}
	return QueuedTask{Kind: tasklog.TASK_EMU_PACK, Paths: []string{sources[0]}, Names: map[string]string{sources[0]: name},
		Level: emuFormat(format), Delete: deleteOriginals}, nil
}

// startEmuPacks makes the NUP (or .nx) of the games whose base files are at paths, one after the
// other, as one task that goes on after a restart. names gives the name of a game, when known.
func (web *Web) startEmuPacks(paths []string, names map[string]string, nx bool, deleteOriginals bool, trigger string) bool {
	sizes := make([]int64, len(paths))
	for i, path := range paths {
		if _, _, size, err := web.emuPackTarget(path, "", nx); err == nil {
			sizes[i] = size
		}
	}
	names = web.moves.resolveKeys(names)
	format := EMU_FORMAT_NUP
	if nx {
		format = EMU_FORMAT_NX
	}
	return web.runFileTaskFull(tasklog.TASK_EMU_PACK, trigger, paths, sizes, 1, &tasklog.Resume{Delete: deleteOriginals, Level: format}, func(ctx context.Context, path string, report func(int64) func(int64, int64)) (int64, error) {
		target, sources, size, err := web.emuPackTarget(path, names[path], nx)
		if err != nil {
			return 0, err
		}
		return 0, web.makeEmuPack(ctx, sources, target, size, nx, deleteOriginals, report)
	})
}

// emuSteps are the steps of a NUP, in their order, each a share of the bar of the game; a .nx
// is written of the files read instead.
var emuSteps = []string{"Checking", "Reading", "Packaging", "Verifying"}
var emuNxSteps = []string{"Checking", "Reading", "Writing", "Verifying the .nx"}

// checkEmuSources checks each file of a game by the hashes of its NCA, unless the library checked
// it since it last changed. It tells whether all of them are whole and unchanged by a tool.
func (web *Web) checkEmuSources(ctx context.Context, sources []string, progress func(int64, int64)) (bool, error) {
	var total, done int64
	for _, source := range sources {
		if info, err := os.Stat(source); err == nil {
			total += info.Size()
		}
	}
	whole := true
	for _, source := range sources {
		info, err := os.Stat(source)
		if err != nil {
			return false, err
		}
		if record, ok := web.verifications().current(source, info); ok && record.OK {
			whole = whole && !record.Modified && !record.Partial
			done += info.Size()
			progress(done, total)
			continue
		}
		at := done
		check, err := switchfs.VerifyFile(ctx, source, func(d int64, t int64) {
			if t > 0 {
				progress(at+int64(float64(d)/float64(t)*float64(info.Size())), total)
			}
		})
		if err != nil {
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			web.verifications().markDamaged(source, err.Error())
			return false, fmt.Errorf("%w: %s: %v", errEmuPackDamaged, filepath.Base(source), err)
		}
		web.verifications().remember(source, check)
		whole = whole && fullyChecked(check)
		done += info.Size()
		progress(done, total)
	}
	return whole, nil
}

// makeEmuPack writes the NUP (or .nx) in a hidden folder beside it, checked whole, and only then
// gives it its name. The files of the game are deleted last, if asked, all of them were whole and
// none is left out of the new file.
func (web *Web) makeEmuPack(ctx context.Context, sources []string, target string, size int64, nx bool, deleteOriginals bool, report func(step int64) func(int64, int64)) error {
	if !optimize.Built {
		return optimize.ErrNotBuilt
	}
	if keys, _ := settings.SwitchKeys(); keys == nil || keys.GetKey("header_key") == "" {
		return errorString(NOTE_EMU_PACK_KEYS)
	}
	if _, err := os.Stat(target); err == nil {
		return errEmuPackExists
	}
	// room for the NSP made of an NSZ or XCZ given, and for the new file, at most their size,
	// besides what the other files being written at the same time take
	release, err := web.reserveSpace(filepath.Dir(target), 2*size)
	if err != nil {
		return err
	}
	defer release()
	// a folder left by a task the app stopped in the middle of is made again
	work := temporaryOf(target, target) + "-work"
	os.RemoveAll(work)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return err
	}
	defer os.RemoveAll(work)

	steps := emuSteps
	if nx {
		steps = emuNxSteps
	}
	bar := filling(size, report(0))
	step := func(name string) func(int64, int64) {
		at := 0
		for i, s := range steps {
			if s == name {
				at = i
			}
		}
		return func(done int64, total int64) {
			share := float64(at) / float64(len(steps))
			if total > 0 {
				share += float64(done) / float64(total) / float64(len(steps))
			}
			bar(int64(share*float64(size)), size)
		}
	}

	whole, err := web.checkEmuSources(ctx, sources, step("Checking"))
	if err != nil {
		return err
	}
	reading := step("Reading")
	game, err := optimize.OpenNupGame(ctx, sources, work, func(_ string, done int64, total int64) { reading(done, total) })
	if err != nil {
		return err
	}
	defer game.Close()
	workers := max(1, switchfs.UsableProcessors())
	var titles, files, modules int
	var fileSize int64
	written := filepath.Join(work, "game.nup")
	if nx {
		// a .nx is written of the files of the game as they are read, not of a NUP unpacked
		// into a folder: the code is checked as the check of a NUP reads it
		code, err := nup.CheckPackedCode(ctx, game.Packages)
		if err != nil {
			return err
		}
		if len(code.Damaged) > 0 {
			return fmt.Errorf("%w: %s: %s", errEmuPackDamaged, code.Damaged[0].Path, code.Damaged[0].Reason)
		}
		made, err := nxpack.FromPackages(game.Packages)
		if err != nil {
			return err
		}
		written = filepath.Join(work, "game.nx")
		result, err := nxpack.Write(ctx, written, []nxpack.Game{made}, nxpack.Options{Level: emuPackLevel, Workers: workers}, step("Writing"))
		if err != nil {
			return err
		}
		if err := switchfs.VerifyNx(ctx, written, step("Verifying the .nx")); err != nil {
			return fmt.Errorf("the new .nx cannot be read back: %w", err)
		}
		titles, files, fileSize, modules = len(made.Versions), result.Files, result.FileSize, code.Modules
		if out := emptyDlcs(game.Packages); out > 0 {
			whole = false
			web.sugarLogger.Infof("%s leaves out %d DLC without files: the files of the game are kept", target, out)
		}
	} else {
		result, err := nup.PackFiles(ctx, game.Packages, filepath.Base(sources[0]), written,
			nup.PackOptions{Level: emuPackLevel, Workers: workers, Readers: workers, RawOver: nup.RawBig}, step("Packaging"))
		if err != nil {
			return err
		}
		container, check, err := nup.Verify(ctx, written, workers, 1, step("Verifying"))
		if err != nil {
			return fmt.Errorf("the new NUP cannot be read back: %w", err)
		}
		if len(check.Damaged) > 0 {
			return fmt.Errorf("the new NUP does not read back whole: %d files are not what was packed", len(check.Damaged))
		}
		titles, files, fileSize, modules = len(container.Packages), result.Files, result.FileSize, check.Modules
	}
	if err := durable.CommitFile(written, target); err != nil {
		return err
	}
	web.verifications().remember(target, switchfs.FileCheck{})
	web.sugarLogger.Infof("Made %s of %d files: %d titles, %d files, %d bytes, %d NSO modules checked", target, len(sources),
		titles, files, fileSize, modules)
	if deleteOriginals && whole {
		folders := []string{}
		for _, source := range sources {
			if err := web.discardOriginal(source, QUARANTINE_PACK); err != nil {
				return fmt.Errorf("could not delete the original: %w", err)
			}
			folders = append(folders, filepath.Dir(source))
		}
		appSettings := settings.ReadSettings(web.dataFolder)
		if appSettings.OrganizeOptions.DeleteEmptyFolders {
			if removed := process.RemoveEmptyFolders(folders, scanFolders(appSettings)); len(removed) > 0 {
				web.sugarLogger.Infof("Deleted %d empty folders left by %s", len(removed), target)
			}
		}
	}
	return nil
}

// emptyDlcs are the DLC of a game that hold no files: a NUP lists them, a .nx leaves them out.
func emptyDlcs(packages []nup.PackedPackage) int {
	count := 0
	for _, pkg := range packages {
		if pkg.Source.Kind == nup.KindAddon && len(pkg.Files) == 0 {
			count++
		}
	}
	return count
}

// emuPackNote is the note of a NUP that failed.
func emuPackNote(err error) string {
	switch {
	case errors.Is(err, errCompressSpace):
		return NOTE_COMPRESS_SPACE
	case errors.Is(err, errEmuPackExists):
		return NOTE_EMU_PACK_EXISTS
	case errors.Is(err, optimize.ErrNotBuilt):
		return NOTE_EMU_PACK_NOT_BUILT
	case errors.Is(err, errEmuPackDamaged):
		return NOTE_EMU_PACK_DAMAGED
	case strings.Contains(err.Error(), "sparse storage"):
		return NOTE_EMU_PACK_SPARSE
	case err.Error() == NOTE_EMU_PACK_KEYS:
		return NOTE_EMU_PACK_KEYS
	// a file encrypted with keys of a firmware newer than the ones of prod.keys
	case strings.Contains(err.Error(), "prod.keys has no "):
		return NOTE_EMU_PACK_OLD_KEYS
	case strings.Contains(err.Error(), "could not delete"):
		return NOTE_COMPRESS_DELETE
	}
	return NOTE_EMU_PACK_FAILED
}

func (web *Web) handleEmuPack() {
	web.router.HandleFunc("/title/emupack", func(w http.ResponseWriter, r *http.Request) {
		lang := web.requestLanguage(r)
		id := strings.ToUpper(strings.TrimSpace(r.FormValue("id")))
		if !titleIdPattern.MatchString(id) {
			writeGlobalError(w, http.StatusBadRequest, lang, "Invalid Title ID (16 hexadecimal characters)")
			return
		}
		detail, ok := web.getTitleDetail(id, lang)
		if !ok {
			writeGlobalError(w, http.StatusBadRequest, lang, "The game is not in your library.")
			return
		}
		task, err := web.emuPackTask(detail.Id, detail.Name, r.FormValue("format"), r.FormValue("delete_originals") == "true")
		if err != nil {
			writeGlobalError(w, http.StatusBadRequest, lang, err.Error())
			return
		}
		web.startOrQueue(w, task)
	}).Methods("POST")
	web.router.HandleFunc("/emupack/start", func(w http.ResponseWriter, r *http.Request) {
		lang := web.requestLanguage(r)
		if err := r.ParseForm(); err != nil {
			writeGlobalError(w, http.StatusBadRequest, lang, "Invalid request")
			return
		}
		if !optimize.Built {
			writeGlobalError(w, http.StatusBadRequest, lang, NOTE_EMU_PACK_NOT_BUILT)
			return
		}
		if keys, _ := settings.SwitchKeys(); keys == nil || keys.GetKey("header_key") == "" {
			writeGlobalError(w, http.StatusBadRequest, lang, NOTE_EMU_PACK_KEYS)
			return
		}
		paths := web.selectedPaths(r, web.emuPackCandidates())
		if len(paths) == 0 {
			writeGlobalError(w, http.StatusBadRequest, lang, "Select the games to combine.")
			return
		}
		web.startWriting(w, r, QueuedTask{Kind: tasklog.TASK_EMU_PACK, Paths: paths, Level: emuFormat(r.FormValue("format")),
			Delete: r.FormValue("delete_originals") == "true"})
	}).Methods("POST")
}
