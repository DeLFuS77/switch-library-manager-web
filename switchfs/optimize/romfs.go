//go:build cgo

package optimize

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/switchfs/optimize/native"
)

// OpenRomfs opens the RomFS of a game with its newest update among files (NSP only: the others
// would be unpacked whole first), as the game reads it: an update over a sparse base, sections in
// compressed storage, every block checked by its IVFC. close closes the files.
func OpenRomfs(ctx context.Context, files []string) (r io.ReaderAt, size uint64, close func() error, err error) {
	k, err := loadKeys()
	if err != nil {
		return nil, 0, nil, err
	}
	var pkgs []*pkgFile
	closeAll := func() error {
		for _, p := range pkgs {
			p.Close()
		}
		return nil
	}
	fail := func(e error) (io.ReaderAt, uint64, func() error, error) {
		closeAll()
		return nil, 0, nil, e
	}
	for _, file := range files {
		if !strings.EqualFold(filepath.Ext(file), ".nsp") {
			return fail(fmt.Errorf("%s is not an NSP", filepath.Base(file)))
		}
		p, err := openNsp(file)
		if err != nil {
			return fail(err)
		}
		pkgs = append(pkgs, p)
	}
	if ctx.Err() != nil {
		return fail(ctx.Err())
	}
	g, err := readGame(k, pkgs, readCnmt)
	if err != nil {
		return fail(err)
	}
	base, update, err := g.pair()
	if err != nil {
		return fail(err)
	}
	bprog, _, err := g.program(base, 0)
	if err != nil {
		return fail(err)
	}
	titleKeys := map[string][]byte{}
	for r, t := range g.tickets {
		titleKeys[r] = t.titleKey
	}
	if err := bprog.unlock(k, titleKeys); err != nil {
		return fail(err)
	}
	uprog := bprog
	if update != nil {
		if uprog, _, err = g.program(update, 0); err != nil {
			return fail(err)
		}
		if err := uprog.unlock(k, titleKeys); err != nil {
			return fail(err)
		}
	}
	bi, ui := bprog.romfsIndex(), uprog.romfsIndex()
	if bi < 0 || ui < 0 {
		return fail(errors.New("the game has no RomFS"))
	}
	job := &native.Job{NCAs: []io.ReaderAt{bprog, uprog}}
	var romfs *native.Romfs
	if update == nil {
		romfs, err = native.OpenRomfs(job, sectionOf(0, bprog, bi), nil)
	} else {
		usec := sectionOf(1, uprog, ui)
		romfs, err = native.OpenRomfs(job, sectionOf(0, bprog, bi), &usec)
	}
	if err != nil {
		return fail(err)
	}
	return romfs, romfs.Size(), func() error {
		romfs.Close()
		return closeAll()
	}, nil
}
