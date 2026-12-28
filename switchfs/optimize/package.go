package optimize

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/switchfs"
)

// pkgFile is an NSP or an XCI opened: its files by name.
type pkgFile struct {
	path    string
	f       *os.File
	entries map[string]pfsEntry
	order   []string
}

type pfsEntry struct {
	offset, size int64
}

func (p *pkgFile) ReadAt(b []byte, off int64) (int, error) { return p.f.ReadAt(b, off) }

func (p *pkgFile) Close() error { return p.f.Close() }

// openNsp opens an NSP (a PFS0): its file list.
func openNsp(path string) (*pkgFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	p := &pkgFile{path: path, f: f, entries: map[string]pfsEntry{}}
	fail := func(err error) (*pkgFile, error) {
		f.Close()
		return nil, err
	}
	head := make([]byte, 0x10)
	if _, err := f.ReadAt(head, 0); err != nil || string(head[:4]) != "PFS0" {
		return fail(fmt.Errorf("%s is not an NSP", filepath.Base(path)))
	}
	count := binary.LittleEndian.Uint32(head[4:])
	strSize := binary.LittleEndian.Uint32(head[8:])
	if count > 0x10000 || strSize > 1<<20 {
		return fail(fmt.Errorf("%s is not an NSP", filepath.Base(path)))
	}
	table := make([]byte, int(count)*0x18+int(strSize))
	if _, err := f.ReadAt(table, 0x10); err != nil {
		return fail(err)
	}
	strs := table[count*0x18:]
	data := int64(0x10) + int64(len(table))
	for i := range int(count) {
		e := table[i*0x18:]
		off, size := int64(binary.LittleEndian.Uint64(e)), int64(binary.LittleEndian.Uint64(e[8:]))
		at := binary.LittleEndian.Uint32(e[16:])
		if at >= strSize || off < 0 || size < 0 {
			return fail(fmt.Errorf("%s is damaged", filepath.Base(path)))
		}
		name := string(strs[at:])
		if z := strings.IndexByte(name, 0); z >= 0 {
			name = name[:z]
		}
		p.entries[name] = pfsEntry{offset: data + off, size: size}
		p.order = append(p.order, name)
	}
	return p, nil
}

func (p *pkgFile) read(name string) ([]byte, error) {
	e, ok := p.entries[name]
	if !ok {
		return nil, fmt.Errorf("%s has no %s", filepath.Base(p.path), name)
	}
	if e.size > 1<<20 {
		return nil, fmt.Errorf("%s: %s is too big", filepath.Base(p.path), name)
	}
	b := make([]byte, e.size)
	_, err := p.f.ReadAt(b, e.offset)
	return b, err
}

// openCard opens an XCI: the files of its secure partition, read where they are.
func openCard(path string) (*pkgFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	files, err := switchfs.CardFiles(f)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	p := &pkgFile{path: path, f: f, entries: map[string]pfsEntry{}}
	for _, file := range files {
		p.entries[file.Name] = pfsEntry{offset: file.Offset, size: file.Size}
		p.order = append(p.order, file.Name)
	}
	return p, nil
}

// openGame opens a game file: an NSP or an XCI where it is, an NSZ or an XCZ through the NSP or
// the XCI it holds, written into work. That one (temp, "" for none) the caller removes, once the
// package is closed.
func openGame(ctx context.Context, path string, work string, progress func(done, total int64)) (p *pkgFile, temp string, err error) {
	open, plain := openNsp, ""
	switch strings.ToLower(filepath.Ext(path)) {
	case ".nsp":
	case ".xci":
		open = openCard
	case ".nsz":
		plain = ".nsp"
	case ".xcz":
		open, plain = openCard, ".xci"
	default:
		return nil, "", fmt.Errorf("%s is not an NSP, NSZ, XCI or XCZ", filepath.Base(path))
	}
	if plain != "" {
		name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		temp = filepath.Join(work, fmt.Sprintf(".nxpress-optimize-%d-%s%s", os.Getpid(), sanitize(name), plain))
		if err := switchfs.DecompressNsz(ctx, path, temp, progress); err != nil {
			os.Remove(temp)
			return nil, "", fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		path = temp
	}
	p, err = open(path)
	return p, temp, err
}

// nspSize is the size of the package as an NSP: a game card is padded, and holds more than its files.
func (p *pkgFile) nspSize() int64 {
	size := int64(len(pfsHead(p.order, nil)))
	for _, e := range p.entries {
		size += e.size
	}
	return size
}

func sanitize(s string) string {
	b := []rune{}
	for _, r := range s {
		if r < 0x20 || strings.ContainsRune(`<>:"/\|?*`, r) {
			r = '_'
		}
		b = append(b, r)
	}
	if len(b) > 60 {
		b = b[:60]
	}
	return string(b)
}

// ticket is a ticket of a package with its certificate.
type ticket struct {
	rights   string // lower case hex
	tik      []byte
	cert     []byte
	titleKey []byte // encrypted, of a common ticket
}

// readTickets reads the tickets of a package. Only common tickets give a title key: a
// personalized one (of an account) is kept out.
func readTickets(p *pkgFile) (map[string]*ticket, error) {
	out := map[string]*ticket{}
	for _, name := range p.order {
		if !strings.EqualFold(filepath.Ext(name), ".tik") {
			continue
		}
		tik, err := p.read(name)
		if err != nil {
			return nil, err
		}
		if len(tik) < 0x2C0 || binary.LittleEndian.Uint32(tik) != 0x10004 {
			continue // not a ticket signed with RSA-2048 and SHA-256, as the ones of games
		}
		if tik[0x281] != 0 {
			continue // personalized
		}
		t := &ticket{rights: hex.EncodeToString(tik[0x2A0:0x2B0]), tik: tik, titleKey: append([]byte(nil), tik[0x180:0x190]...)}
		certName := strings.TrimSuffix(name, filepath.Ext(name)) + ".cert"
		if cert, err := p.read(certName); err == nil {
			t.cert = cert
		}
		out[t.rights] = t
	}
	return out, nil
}

// game is what the merge takes of the packages given: the NCAs by content ID and the tickets.
type game struct {
	ncas    map[string]*nca // lower case content ID (the name without .nca / .cnmt.nca)
	tickets map[string]*ticket
	metas   []*meta
}

type meta struct {
	nca      *nca
	section  []byte
	titleID  uint64
	typ      uint8
	version  uint32
	contents []cnmtContent
}

// cnmtContent is a content a CNMT lists: its content ID (lower case), type and ID offset.
type cnmtContent struct {
	id       string
	typ      uint8
	idOffset uint8
}

// readCnmtFn reads the CNMT of a meta NCA (its header and section decrypted).
type readCnmtFn func(header, section []byte) (titleID uint64, typ uint8, version uint32, contents []cnmtContent, err error)

const (
	metaApplication = 0x80
	metaPatch       = 0x81
	metaAddOn       = 0x82
)

// readGame reads the NCAs, the tickets and the CNMTs of the packages.
func readGame(k *keyring, pkgs []*pkgFile, readCnmt readCnmtFn) (*game, error) {
	g := &game{ncas: map[string]*nca{}, tickets: map[string]*ticket{}}
	for _, p := range pkgs {
		t, err := readTickets(p)
		if err != nil {
			return nil, err
		}
		for r, x := range t {
			g.tickets[r] = x
		}
	}
	titleKeys := map[string][]byte{}
	for r, t := range g.tickets {
		titleKeys[r] = t.titleKey
	}
	for _, p := range pkgs {
		for _, name := range p.order {
			lower := strings.ToLower(name)
			if !strings.HasSuffix(lower, ".nca") {
				continue
			}
			e := p.entries[name]
			if e.size < 0xC00 {
				return nil, fmt.Errorf("%s: %s is not an NCA", filepath.Base(p.path), name)
			}
			n := &nca{name: name, file: p, offset: e.offset, size: e.size, header: make([]byte, 0xC00)}
			if _, err := p.f.ReadAt(n.header, e.offset); err != nil {
				return nil, err
			}
			if err := xts(k.header, n.header, false); err != nil {
				return nil, err
			}
			if string(n.header[0x200:0x204]) != "NCA3" {
				return nil, fmt.Errorf("%s: %s is not an NCA3 (wrong header_key, or damaged)", filepath.Base(p.path), name)
			}
			id := strings.TrimSuffix(strings.TrimSuffix(lower, ".nca"), ".cnmt")
			g.ncas[id] = n
			// a meta NCA: by its content type, or by its name as the tools that write NSP name it
			if n.contentType() != 1 && !strings.HasSuffix(lower, ".cnmt.nca") {
				continue
			}
			if err := n.unlock(k, titleKeys); err != nil {
				return nil, err
			}
			section, err := n.readSection(0)
			if err != nil {
				return nil, err
			}
			tid, typ, ver, contents, err := readCnmt(n.header, section)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			g.metas = append(g.metas, &meta{nca: n, section: section, titleID: tid, typ: typ, version: ver, contents: contents})
		}
	}
	return g, nil
}

// program is the NCA of the program a CNMT lists at an ID offset, and how many programs it lists.
func (g *game) program(m *meta, idOffset uint8) (*nca, int, error) {
	var found *nca
	programs := 0
	for _, c := range m.contents {
		if c.typ != 1 {
			continue
		}
		programs++
		if c.idOffset == idOffset {
			found = g.ncas[c.id]
			if found == nil {
				return nil, programs, fmt.Errorf("the program %s.nca of %016X v%d is not among the files given", c.id, m.titleID, m.version)
			}
		}
	}
	if found == nil {
		return nil, programs, fmt.Errorf("%016X v%d lists no program", m.titleID, m.version)
	}
	return found, programs, nil
}

// pair finds the game and its newest update among the CNMTs read. The update is nil for a game
// alone: one with no update newer than it (merged already, as an optimized game or one hacBrewPackLZ
// merged, which holds the update; or one never updated).
func (g *game) pair() (*meta, *meta, error) {
	var base, update *meta
	for _, m := range g.metas {
		switch m.typ {
		case metaApplication:
			if base != nil && base.titleID != m.titleID {
				return nil, nil, errors.New("the files given hold more than one game: give one game and its update")
			}
			if base == nil || m.version > base.version {
				base = m
			}
		}
	}
	if base == nil {
		return nil, nil, errors.New("no base game among the files given")
	}
	for _, m := range g.metas {
		if m.typ == metaPatch && m.titleID == base.titleID|0x800 && m.version > base.version && (update == nil || m.version > update.version) {
			update = m
		}
	}
	return base, update, nil
}

// dlcs are the DLC of the game base among the CNMTs read (in the files of the game: a file that
// holds the game with its DLC, as tools that merge games write it), the newest version of each,
// in the order of their title IDs, with the NCAs each lists: they go into the optimized NSP as they
// are. An NCA a DLC lists that is not among the files given is an error.
func (g *game) dlcs(base *meta) ([]*meta, error) {
	newest := map[uint64]*meta{}
	for _, m := range g.metas {
		if m.typ != metaAddOn || m.titleID&^0xFFF != base.titleID&^0xFFF+0x1000 {
			continue
		}
		if old := newest[m.titleID]; old == nil || m.version > old.version {
			newest[m.titleID] = m
		}
	}
	out := make([]*meta, 0, len(newest))
	for _, m := range newest {
		for _, c := range m.contents {
			if g.ncas[c.id] == nil {
				return nil, fmt.Errorf("%s.nca of the DLC %016X is not among the files given", c.id, m.titleID)
			}
		}
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b *meta) int { return cmp.Compare(a.titleID, b.titleID) })
	return out, nil
}

// dlcContents are the NCAs a DLC lists, in its order (all among the files given: see dlcs).
func dlcContents(g *game, d *meta) []*nca {
	out := make([]*nca, 0, len(d.contents))
	for _, c := range d.contents {
		out = append(out, g.ncas[c.id])
	}
	return out
}

// copyN copies n bytes of r from off to w.
func copyN(w io.Writer, r io.ReaderAt, off int64, n int64) error {
	_, err := io.Copy(w, io.NewSectionReader(r, off, n))
	return err
}
