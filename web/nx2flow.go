package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/disintegration/gift"
	"github.com/dtrunk90/switch-library-manager-web/db"
	"github.com/dtrunk90/switch-library-manager-web/internal/activity"
	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
	"github.com/dtrunk90/switch-library-manager-web/internal/ttx"
	"github.com/dtrunk90/switch-library-manager-web/process"
	"github.com/dtrunk90/switch-library-manager-web/switchfs"
	"github.com/gorilla/mux"
	"golang.org/x/text/unicode/norm"
)

// Send to nx2-flow: a NUP file of the library, with the cover of its game, goes to a Switch 2
// running nx2-flow, whose Transfer screen receives files over the local network (the TTX1
// protocol, see internal/ttx). The user types the address of the console, which is remembered
// for them; the app connects to it, sends the file into the folder of the games of nx2-flow and
// the cover into the folder of its covers, named by the title ID, and reads the file back to
// check it. Each send is a task of Tasks, which can be cancelled.
//
// Only users who may send a game to a console (see netPairer), never in the demo, and only to an
// address of the local network: the app is not made to connect anywhere else.

const (
	// the paths of the web
	nx2flowGamePath   = "/api/nx2flow/game/"
	nx2flowSendPath   = "/api/nx2flow/send"
	nx2flowCancelPath = "/api/nx2flow/cancel/"

	// the folders of the card nx2-flow reads, and its settings: at the root of the card, where
	// nx2-flow has always kept them
	nx2flowGamesFolder  = "/nx2-flow/games"
	nx2flowCoversFolder = "/nx2-flow/covers"
	nx2flowSettingsFile = "/nx2-flow/menu.cfg"
	// the same where a newer nx2-flow keeps them on a card that has none of the above: its
	// settings and covers under /config, its games beside its programs
	nx2flowConfigFolder    = "/config/nx2-flow"
	nx2flowNewGamesFolder  = "/switch/nx2-flow/games"
	nx2flowNewCoversFolder = nx2flowConfigFolder + "/covers"
	nx2flowNewSettingsFile = nx2flowConfigFolder + "/menu.cfg"

	// the kind of the task
	TASK_NX2FLOW = tasklog.TASK_NX2FLOW
	// what the activity notes
	NX2FLOW_ACTION = "Send to nx2-flow"

	// the file of the data folder with the address each user sends to
	NX2FLOW_FILENAME = "nx2flow.json"

	// the file nx2-flow writes in the folder it unpacks a game into, which names its title ID
	nx2flowUnpackedInfo = "info.txt"
	// the folders of the folder of the games looked into for one at most, and the size of their
	// info.txt read at most
	nx2flowUnpackedLooked = 512
	nx2flowUnpackedRead   = 16 << 10

	// the front cover nx2-flow shows, in pixels
	nx2flowCoverWidth  = 500
	nx2flowCoverHeight = 813
	// the largest image read to make it from
	nx2flowCoverSource = 16 << 20

	// how long the console has to answer when the send starts
	nx2flowDialTimeout = 5 * time.Second
	// sends at the same time at most, of all users
	nx2flowMaxRunning = 4
	// room left on the card besides the file: the cover and what the card needs
	nx2flowSpareRoom = 4 << 20
)

// the messages a send is refused with
const (
	errNx2flowNotAllowed = errorString("Only a user who may download sends a game to a console.")
	errNx2flowNoFile     = errorString("This game has no NUP file in the library to send.")
	errNx2flowGone       = errorString("The NUP file is no longer in the library.")
	errNx2flowAddress    = errorString("Type the address of the console, as the Transfer screen of nx2-flow shows it (for example 192.168.1.50).")
	errNx2flowNotLocal   = errorString("Only an address of the local network: the one the Transfer screen of nx2-flow shows.")
	errNx2flowReach      = errorString("The console does not answer at that address. Open the Transfer screen of nx2-flow on it (ZL) and check the address.")
	errNx2flowBusy       = errorString("Something is already being sent to this console: wait for it to end, or cancel it in Tasks.")
	errNx2flowTooMany    = errorString("Too many sends at the same time: wait for one to end.")
	errNx2flowNoRoom     = errorString("The card of the console does not have room for this game.")
	errNx2flowNotFound   = errorString("That send is not going on.")
	// nx2-flow unpacked the game into a folder of its own for LayeredFS, and deleted the NUP: it
	// starts from there, so sending it again is asked for
	errNx2flowUnpacked = errorString("nx2-flow has this game unpacked in %v: it starts from there, so it does not need to be sent again.")
)

// the notes of the task
const (
	NOTE_NX2FLOW_FAILED   = "The game could not be sent to nx2-flow."
	NOTE_NX2FLOW_CHECK    = "The file on the card is not the one sent: send it again."
	NOTE_NX2FLOW_NO_COVER = "The game was sent without a cover: there is no cover of it to send."
	NOTE_NX2FLOW_COVER    = "The game was sent, its cover could not be."
)

// the progress messages of the task
const (
	nx2flowSending  = "Sending %v"
	nx2flowChecking = "Checking %v on the console"
	nx2flowCover    = "Sending the cover"
)

// nx2flowFile is a NUP file of a game that can be sent.
type nx2flowFile struct {
	Id   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	// an update or a DLC in a NUP of its own: nx2-flow only uses the ones inside the NUP of the game
	Loose bool `json:"loose,omitempty"`
	// path is the file, or the folder of a NUP split in parts ("00", "01"…), which is sent as a
	// folder of the same parts: nx2-flow and NX2 BreRun read one
	path  string
	split bool
	// the title ID the cover is named by, lower case
	titleId string
}

// nx2flowRun is a send going on.
type nx2flowRun struct {
	task    int64
	user    string
	address string
	game    string
	file    string
	started time.Time
	cancel  context.CancelFunc
}

// nx2flowSends are the sends going on, and the addresses the users send to.
type nx2flowSends struct {
	mutex   sync.Mutex
	running map[int64]*nx2flowRun
	// by user, loaded the first time
	addresses map[string]string
	loaded    bool
}

// nx2flowRequest is a send asked for: the game (its title ID), which of its NUP files (its id,
// or the first one), the address typed and whether its cover goes too.
type nx2flowRequest struct {
	User    string
	Ip      string
	TitleId string
	FileId  string
	Address string
	Cover   bool
	// sent even when nx2-flow has the game unpacked already
	Again bool
}

// nx2flowRefusal is a send that did not start: the status of the answer and why.
type nx2flowRefusal struct {
	status int
	err    error
	// the folder of the card nx2-flow has the game unpacked in, when that is why
	unpacked string
}

func (r *nx2flowRefusal) Error() string { return r.err.Error() }
func (r *nx2flowRefusal) Unwrap() error { return r.err }

func refuseNx2flow(status int, err error) error {
	return &nx2flowRefusal{status: status, err: err}
}

// nx2flowAddress reads the address a user typed: an IP address or a name of the local network,
// with or without a port (28302 when none). It gives the address to connect to, with the IP it
// stands for, and the address to remember, as typed but cleaned.
func nx2flowAddress(ctx context.Context, typed string) (string, string, error) {
	typed = strings.TrimSpace(typed)
	typed = strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(typed, "http://"), "tcp://"), "/")
	if typed == "" || len(typed) > 255 || strings.ContainsAny(typed, " /\\@?#") {
		return "", "", errNx2flowAddress
	}
	host, port := typed, ttx.DefaultPort
	if h, p, err := net.SplitHostPort(typed); err == nil {
		number, err := strconv.Atoi(p)
		if err != nil || number < 1 || number > 65535 {
			return "", "", errNx2flowAddress
		}
		host, port = h, number
	} else if strings.Count(typed, ":") == 1 {
		// a port that is not a number
		return "", "", errNx2flowAddress
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if host == "" {
		return "", "", errNx2flowAddress
	}
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		lookup, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		found, err := net.DefaultResolver.LookupIPAddr(lookup, host)
		if err != nil || len(found) == 0 {
			return "", "", errNx2flowReach
		}
		for _, address := range found {
			ips = append(ips, address.IP)
		}
	}
	for _, ip := range ips {
		if ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			remembered := host
			if strings.Contains(host, ":") {
				remembered = "[" + host + "]"
			}
			if port != ttx.DefaultPort {
				remembered += ":" + strconv.Itoa(port)
			}
			return net.JoinHostPort(ip.String(), strconv.Itoa(port)), remembered, nil
		}
	}
	return "", "", errNx2flowNotLocal
}

// nx2flowCardName is the name of a file on the card: what the cards and nx2-flow take. It is
// plain ASCII, as kaiHEN leaves a name with any other letter out of the listings of a folder, so
// nx2-flow would not see the game: letters lose their accents, signs such as ™ go, and a name with
// nothing left to read before its tags is named by the title ID of its game (titleId, or "game").
func nx2flowCardName(name string, titleId string) string {
	extension := strings.ToLower(filepath.Ext(name))
	base := netSafeName(asciiName(strings.TrimSuffix(name, filepath.Ext(name))))
	id := strings.ToUpper(titleId)
	if id == "" {
		id = "game"
	}
	if before, _, _ := strings.Cut(base, "["); !strings.ContainsFunc(before, func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
	}) {
		base = strings.TrimSpace(id + " " + base)
	}
	return base + strings.Map(func(r rune) rune {
		if r > unicode.MaxASCII {
			return -1
		}
		return r
	}, extension)
}

// asciiSpelled are the signs written in ASCII, "" drops one; the letters are in process.SpelledLetters,
// the dashes in process.LongDashes and the apostrophes in process.Apostrophes.
var asciiSpelled = map[rune]string{
	'“': "\"", '”': "\"", '„': "\"", '«': "\"", '»': "\"",
	'…': "...", '·': "-", '•': "-", '×': "x", '™': "", '®': "", '©': "", '℗': "", '℠': "",
}

// asciiName writes a name in ASCII: letters without their accents, roman numerals and full-width
// letters as their ASCII ones, a few letters and signs spelled (see asciiSpelled), and whatever
// has no ASCII form (Japanese, symbols) left out, with the spaces around it joined.
func asciiName(name string) string {
	var spelled strings.Builder
	for _, r := range name {
		if s, ok := process.SpelledLetters[r]; ok {
			spelled.WriteString(s)
		} else if strings.ContainsRune(process.LongDashes, r) {
			spelled.WriteByte('-')
		} else if strings.ContainsRune(process.Apostrophes, r) {
			spelled.WriteByte('\'')
		} else if s, ok := asciiSpelled[r]; ok {
			spelled.WriteString(s)
		} else {
			spelled.WriteRune(r)
		}
	}
	var out strings.Builder
	for _, r := range norm.NFKD.String(spelled.String()) {
		switch {
		case r <= unicode.MaxASCII:
			out.WriteRune(r)
		case unicode.Is(unicode.Mn, r):
			// the accent of the letter before it
		default:
			out.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(out.String()), " ")
}

// nx2flowFiles are the NUP files of the game of a title ID: the game itself, its updates and DLC
// when they are NUP files, and the copies in NUP of a game kept in another format.
func (web *Web) nx2flowFiles(titleId string) []nx2flowFile {
	_, localDB := web.state.get()
	prefix, err := db.TitleIDPrefix(strings.ToUpper(titleId))
	if localDB == nil || err != nil {
		return nil
	}
	game, ok := localDB.TitlesMap[prefix]
	if !ok {
		return nil
	}
	files := []nx2flowFile{}
	seen := map[string]bool{}
	application := prefix + "000"
	if game.File.Metadata != nil && game.File.Metadata.TitleId != "" {
		application = strings.ToLower(game.File.Metadata.TitleId)
	}
	add := func(info db.ExtendedFileInfo, loose bool) {
		info = compressedSinceScan(info)
		full := web.moves.resolve(filepath.Join(info.BaseFolder, info.FileName))
		// a NUP split in parts is kept by its first part: it is sent as its folder, with every part
		whole := switchfs.WholeFile(full)
		if !switchfs.IsNupFile(whole) || seen[whole] || web.linksIntoData(full) || web.linksIntoData(whole) {
			return
		}
		stat, err := os.Stat(whole)
		if err != nil {
			return
		}
		size, split := stat.Size(), stat.IsDir()
		if split {
			if size, err = switchfs.WholeSize(whole); err != nil {
				return
			}
		}
		seen[whole] = true
		files = append(files, nx2flowFile{Id: netFileId(whole), Name: filepath.Base(whole), Size: size, Loose: loose, path: whole, split: split,
			titleId: application})
	}
	kept := map[string]bool{}
	if game.BaseExist {
		add(game.File.ExtendedInfo, false)
		kept[filepath.Join(game.File.ExtendedInfo.BaseFolder, game.File.ExtendedInfo.FileName)] = true
	}
	updates := make([]int, 0, len(game.Updates))
	for version := range game.Updates {
		updates = append(updates, version)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(updates)))
	for _, version := range updates {
		add(game.Updates[version].ExtendedInfo, true)
	}
	dlcs := make([]string, 0, len(game.Dlc))
	for id := range game.Dlc {
		dlcs = append(dlcs, id)
	}
	sort.Strings(dlcs)
	for _, id := range dlcs {
		add(game.Dlc[id].ExtendedInfo, true)
	}
	// the NUP of a game the library keeps as an NSP or XCI
	others := []db.ExtendedFileInfo{}
	for file, reason := range localDB.Skipped {
		if switchfs.IsNupFile(file.FileName) && db.KeptInOtherFormat(file, reason) && kept[db.KeptBy(reason.ReasonText)] {
			others = append(others, file)
		}
	}
	sort.Slice(others, func(i, j int) bool { return others[i].FileName < others[j].FileName })
	for _, file := range others {
		add(file, false)
	}
	return files
}

// nx2flowGameName is the name of the game of a title ID, as the pages show it.
func (web *Web) nx2flowGameName(titleId string, lang string) string {
	switchDB, localDB := web.state.get()
	prefix, err := db.TitleIDPrefix(strings.ToUpper(titleId))
	if err != nil || localDB == nil {
		return titleId
	}
	local := localDB.TitlesMap[prefix]
	var known *db.SwitchTitle
	if switchDB != nil {
		known = switchDB.TitlesMap[prefix]
	}
	name := titleName(switchDB, lang, strings.ToUpper(prefix)+"000", getLocalTitleName(known, local))
	if name == "" {
		return titleId
	}
	return name
}

// nx2flowCoverImage is the image the cover is made from: the one chosen in Edit, the cover IGDB
// has of a game of the Switch 2, else the icon of the game; nil when there is none.
func (web *Web) nx2flowCoverImage(titleId string) []byte {
	prefix, err := db.TitleIDPrefix(strings.ToUpper(titleId))
	if err != nil {
		return nil
	}
	switchDB, _ := web.state.get()
	if edited, ok := switchDB.EditedTitle(strings.ToUpper(prefix) + "000"); ok && edited.Cover != "" {
		if path, ok := web.imagePath(edited.Cover); ok {
			if data, err := os.ReadFile(path); err == nil {
				return data
			}
		}
	}
	if enriched := web.withSwitch2Details(switchDB); enriched != nil {
		if title := enriched.TitlesMap[prefix]; title != nil && title.FromSwitch2List && title.Attributes.IconUrl != "" {
			if data, err := db.DownloadImage(title.Attributes.IconUrl, nx2flowCoverSource); err == nil {
				return data
			}
		}
	}
	return web.databaseCover(prefix, nx2flowCoverSource)
}

// nx2flowCoverJpeg makes the front cover nx2-flow shows, 500 by 813, from an image: a portrait
// cover fills it, cut in the middle; a square icon or a wide picture goes whole across it, on a
// blurred and darkened copy of itself.
func nx2flowCoverJpeg(data []byte) ([]byte, error) {
	source, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	bounds := source.Bounds()
	if bounds.Dx() < 1 || bounds.Dy() < 1 {
		return nil, errors.New("an empty image")
	}
	frame := image.Rect(0, 0, nx2flowCoverWidth, nx2flowCoverHeight)
	result := image.NewNRGBA(frame)
	fill := gift.New(gift.ResizeToFill(nx2flowCoverWidth, nx2flowCoverHeight, gift.LanczosResampling, gift.CenterAnchor))
	if float64(bounds.Dx())/float64(bounds.Dy()) <= 0.8 {
		fill.Draw(result, source)
	} else {
		background := gift.New(gift.ResizeToFill(nx2flowCoverWidth/5, nx2flowCoverHeight/5, gift.LinearResampling, gift.CenterAnchor),
			gift.GaussianBlur(4), gift.ResizeToFill(nx2flowCoverWidth, nx2flowCoverHeight, gift.LinearResampling, gift.CenterAnchor), gift.Brightness(-35))
		background.Draw(result, source)
		front := gift.New(gift.ResizeToFit(nx2flowCoverWidth, nx2flowCoverHeight, gift.LanczosResampling))
		size := front.Bounds(bounds)
		at := image.Pt((nx2flowCoverWidth-size.Dx())/2, (nx2flowCoverHeight-size.Dy())/2)
		front.DrawAt(result, source, at, gift.OverOperator)
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, result, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// nx2flowAddresses loads the addresses the users send to. With the mutex held.
func (web *Web) nx2flowLoadAddresses() {
	s := &web.nx2flow
	if s.loaded {
		return
	}
	s.loaded = true
	s.addresses = map[string]string{}
	file := filepath.Join(web.dataFolder, NX2FLOW_FILENAME)
	if data, ok := durable.ReadStore(file); ok {
		var stored struct {
			Addresses map[string]string `json:"addresses"`
		}
		if durable.ParseStore(file, data, &stored) == nil && stored.Addresses != nil {
			s.addresses = stored.Addresses
		}
	}
}

// nx2flowRemembered is the address a user sent to last; "" when none.
func (web *Web) nx2flowRemembered(user string) string {
	s := &web.nx2flow
	s.mutex.Lock()
	defer s.mutex.Unlock()
	web.nx2flowLoadAddresses()
	return s.addresses[user]
}

// nx2flowRemember keeps the address a user sent to.
func (web *Web) nx2flowRemember(user string, address string) {
	s := &web.nx2flow
	s.mutex.Lock()
	defer s.mutex.Unlock()
	web.nx2flowLoadAddresses()
	if s.addresses[user] == address {
		return
	}
	s.addresses[user] = address
	data, err := json.Marshal(map[string]any{"addresses": s.addresses})
	if err == nil {
		err = durable.WriteFile(filepath.Join(web.dataFolder, NX2FLOW_FILENAME), data)
	}
	if err != nil {
		web.sugarLogger.Warnf("Failed to save the address of nx2-flow: %v", err)
	}
}

// nx2flowLayout is where nx2-flow keeps its settings, its games and their covers on a card.
type nx2flowLayout struct {
	settings, games, covers string
}

var (
	// the folder /nx2-flow at the root of the card
	nx2flowRootLayout = nx2flowLayout{nx2flowSettingsFile, nx2flowGamesFolder, nx2flowCoversFolder}
	// /config/nx2-flow and /switch/nx2-flow, of a newer nx2-flow on a card without the other
	nx2flowConfigLayout = nx2flowLayout{nx2flowNewSettingsFile, nx2flowNewGamesFolder, nx2flowNewCoversFolder}
)

// nx2flowRootMarks are the files and folders of /nx2-flow that tell nx2-flow keeps its files
// there; a folder named by a title ID (a game's own) tells it too.
var nx2flowRootMarks = map[string]bool{"menu.cfg": true, "games": true, "covers": true, "cache": true,
	"layered-restore.txt": true, "transfer.log": true, "next.txt": true}

// nx2flowCardLayout tells where nx2-flow keeps its files on the card, as nx2-flow decides it: the
// folder /nx2-flow when it holds any of its files, as it always did; otherwise /config/nx2-flow
// when a newer nx2-flow made it; otherwise /nx2-flow still, for an nx2-flow that does not know of
// /config. Only a failure of the connection is an error: a folder that is not there is not one.
func nx2flowCardLayout(ctx context.Context, client *ttx.Client) (nx2flowLayout, error) {
	missing := func(err error) bool {
		var remote *ttx.RemoteError
		return errors.As(err, &remote) && ctx.Err() == nil
	}
	entries, err := client.List(ctx, "/nx2-flow")
	if err != nil && !missing(err) {
		return nx2flowRootLayout, err
	}
	for _, entry := range entries {
		if nx2flowRootMarks[entry.Name] || (entry.Dir && nx2flowIsTitleId(entry.Name)) {
			return nx2flowRootLayout, nil
		}
	}
	if _, err := client.List(ctx, nx2flowConfigFolder); err == nil {
		return nx2flowConfigLayout, nil
	} else if !missing(err) {
		return nx2flowRootLayout, err
	}
	return nx2flowRootLayout, nil
}

// nx2flowIsTitleId tells a name of 16 hexadecimal digits.
func nx2flowIsTitleId(name string) bool {
	if len(name) != 16 {
		return false
	}
	for _, c := range name {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// nx2flowGamesFolderOf is the folder of the games a menu.cfg names, the default one of the layout
// when it names none the receiver takes.
func nx2flowGamesFolderOf(settings []byte, layout nx2flowLayout) string {
	for _, line := range strings.Split(string(settings), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok || strings.TrimSpace(key) != "games" {
			continue
		}
		value = strings.TrimSpace(value)
		value = strings.TrimPrefix(value, "sdmc:")
		value = strings.TrimRight(value, "/")
		if value != "" && ttx.CheckPath(value) == nil {
			return value
		}
	}
	return layout.games
}

// nx2flowGamesTarget is where nx2-flow keeps its files on the card of client and the folder of its
// games, the one its settings name when they name one.
func nx2flowGamesTarget(ctx context.Context, client *ttx.Client) (nx2flowLayout, string, error) {
	layout, err := nx2flowCardLayout(ctx, client)
	if err != nil {
		return layout, "", err
	}
	var settings bytes.Buffer
	_, err = client.Get(ctx, layout.settings, &settings, 64<<10)
	if err == nil {
		return layout, nx2flowGamesFolderOf(settings.Bytes(), layout), nil
	}
	var remote *ttx.RemoteError
	if ctx.Err() != nil || !errors.As(err, &remote) {
		return layout, "", err
	}
	// no settings on the card
	return layout, layout.games, nil
}

// nx2flowUnpackedTitle reads the title ID an info.txt of nx2-flow names ("title_id=0400…"), ""
// when it names none.
func nx2flowUnpackedTitle(info []byte) string {
	for _, line := range strings.Split(string(info), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(key) == "title_id" {
			if value = strings.TrimSpace(value); nx2flowIsTitleId(value) {
				return strings.ToLower(value)
			}
		}
	}
	return ""
}

// nx2flowUnpacked finds the folder of the games folder nx2-flow unpacked the game of titleId into
// for LayeredFS (deleting its NUP): a folder whose info.txt names a title of the same game. It
// gives "" when there is none; only a failure of the connection is an error.
func nx2flowUnpacked(ctx context.Context, client *ttx.Client, folder string, titleId string) (string, error) {
	want, err := db.TitleIDPrefix(strings.ToUpper(titleId))
	if err != nil {
		return "", nil
	}
	answered := func(err error) bool {
		var remote *ttx.RemoteError
		return errors.As(err, &remote) && ctx.Err() == nil
	}
	entries, err := client.List(ctx, folder)
	if err != nil {
		if answered(err) {
			return "", nil
		}
		return "", err
	}
	looked := 0
	for _, entry := range entries {
		// a NUP split in parts is a folder too, named as the file
		if !entry.Dir || entry.Name == "" || strings.HasPrefix(entry.Name, ".") || switchfs.IsNupFile(entry.Name) {
			continue
		}
		if looked++; looked > nx2flowUnpackedLooked {
			break
		}
		at := path.Join(folder, entry.Name)
		var info bytes.Buffer
		if _, err := client.Get(ctx, path.Join(at, nx2flowUnpackedInfo), &info, nx2flowUnpackedRead); err != nil {
			// no info.txt (not a folder of nx2-flow), or a name no path can hold
			if answered(err) || errors.Is(err, ttx.ErrBadPath) {
				continue
			}
			return "", err
		}
		if found, err := db.TitleIDPrefix(strings.ToUpper(nx2flowUnpackedTitle(info.Bytes()))); err == nil && strings.EqualFold(found, want) {
			return at, nil
		}
	}
	return "", nil
}

// sendToNx2flow starts sending a NUP file of the library to nx2-flow: the internal function
// behind the button and the dialog. It connects to the console first, so an address that does
// not answer is told at once; the send then goes on as a task. It gives the task.
func (web *Web) sendToNx2flow(request nx2flowRequest) (int64, error) {
	if isDemoMode() {
		return 0, refuseNx2flow(http.StatusForbidden, errorString(DEMO_DISABLED))
	}
	files := web.nx2flowFiles(request.TitleId)
	if len(files) == 0 {
		return 0, refuseNx2flow(http.StatusNotFound, errNx2flowNoFile)
	}
	file := files[0]
	if request.FileId != "" {
		found := false
		for _, candidate := range files {
			if candidate.Id == request.FileId {
				file, found = candidate, true
			}
		}
		if !found {
			return 0, refuseNx2flow(http.StatusNotFound, errNx2flowGone)
		}
	}
	dial, remembered, err := nx2flowAddress(context.Background(), request.Address)
	if err != nil {
		return 0, refuseNx2flow(http.StatusBadRequest, err)
	}

	s := &web.nx2flow
	s.mutex.Lock()
	if s.running == nil {
		s.running = map[int64]*nx2flowRun{}
	}
	if len(s.running) >= nx2flowMaxRunning {
		s.mutex.Unlock()
		return 0, refuseNx2flow(http.StatusTooManyRequests, errNx2flowTooMany)
	}
	for _, run := range s.running {
		if run.address == dial {
			s.mutex.Unlock()
			return 0, refuseNx2flow(http.StatusConflict, errNx2flowBusy)
		}
	}
	// held for the address while it connects
	placeholder := &nx2flowRun{address: dial, user: request.User}
	s.running[-time.Now().UnixNano()] = placeholder
	s.mutex.Unlock()
	release := func() {
		s.mutex.Lock()
		for id, run := range s.running {
			if run == placeholder {
				delete(s.running, id)
			}
		}
		s.mutex.Unlock()
	}

	ctx, cancel := context.WithCancel(context.Background())
	connect, stop := context.WithTimeout(ctx, nx2flowDialTimeout)
	client, err := ttx.Dial(connect, dial, nx2flowDialTimeout)
	var info ttx.Info
	if err == nil {
		info, err = client.Ping(connect)
	}
	stop()
	if err != nil {
		if client != nil {
			client.Close()
		}
		cancel()
		release()
		web.sugarLogger.Infof("Send to nx2-flow: %s does not answer: %v", dial, err)
		return 0, refuseNx2flow(http.StatusBadGateway, errNx2flowReach)
	}
	if info.Total > 0 && info.Free < uint64(file.Size)+nx2flowSpareRoom {
		client.Close()
		cancel()
		release()
		return 0, refuseNx2flow(http.StatusInsufficientStorage, errNx2flowNoRoom)
	}
	// a game nx2-flow has unpacked already is sent again only when asked
	if !request.Again && !file.Loose {
		look, stop := context.WithTimeout(ctx, nx2flowDialTimeout)
		_, folder, err := nx2flowGamesTarget(look, client)
		unpacked := ""
		if err == nil {
			unpacked, err = nx2flowUnpacked(look, client, folder, file.titleId)
		}
		stop()
		if err != nil {
			web.sugarLogger.Infof("Send to nx2-flow: the games on %s could not be looked into: %v", dial, err)
		}
		if unpacked != "" {
			client.Close()
			cancel()
			release()
			web.sugarLogger.Infof("Send to nx2-flow: %s has %s unpacked in %s", dial, file.Name, unpacked)
			return 0, &nx2flowRefusal{status: http.StatusConflict, err: errNx2flowUnpacked, unpacked: unpacked}
		}
	}
	web.nx2flowRemember(request.User, remembered)

	game := web.nx2flowGameName(request.TitleId, "en")
	taskId := web.taskLog().Start(TASK_NX2FLOW, tasklog.TRIGGER_MANUAL)
	web.taskLog().SetSubject(taskId, game)
	web.taskLog().ProgressArg(taskId, 0, int(max(file.Size>>20, 1)), nx2flowSending, file.Name)
	run := &nx2flowRun{task: taskId, user: request.User, address: dial, game: game, file: file.Name, started: time.Now(), cancel: cancel}
	s.mutex.Lock()
	for id, held := range s.running {
		if held == placeholder {
			delete(s.running, id)
		}
	}
	s.running[taskId] = run
	s.mutex.Unlock()
	web.sugarLogger.Infof("Send to nx2-flow: %s sends %s to %s (%s)", request.User, file.Name, dial, info.Version)
	if !isDemoMode() {
		web.activities().Add(activity.Entry{Time: run.started, User: request.User, Action: activity.ACTION_NX2FLOW,
			Detail: remembered + ": " + game, IP: request.Ip})
	}

	go func() {
		defer func() {
			client.Close()
			cancel()
			s.mutex.Lock()
			delete(s.running, taskId)
			s.mutex.Unlock()
		}()
		failure := web.runNx2flowSend(ctx, client, taskId, file, request.Cover)
		web.taskLog().Finish(taskId, failure)
	}()
	return taskId, nil
}

// runNx2flowSend sends the file and its cover on a connection to the receiver, as the task taskId,
// and gives the failure of the task, nil when it went well.
func (web *Web) runNx2flowSend(ctx context.Context, client *ttx.Client, taskId int64, file nx2flowFile, withCover bool) *tasklog.Note {
	failed := func(err error) *tasklog.Note {
		if ctx.Err() != nil {
			return &tasklog.Note{Text: tasklog.NOTE_COMPRESS_CANCELED}
		}
		var remote *ttx.RemoteError
		detail := err.Error()
		if errors.As(err, &remote) {
			detail = "nx2-flow: " + remote.Error()
		}
		web.sugarLogger.Warnf("Send to nx2-flow: %s failed: %v", file.Name, err)
		return &tasklog.Note{Text: NOTE_NX2FLOW_FAILED, Detail: file.Name + ": " + detail}
	}

	// nx2-flow refuses a NUP of more titles than it opens as a whole: said before anything is sent
	if err := nx2flowOpens(file.path); err != nil {
		return failed(err)
	}

	// where nx2-flow keeps its files on this card, and the folder of the games it was set to, when
	// its settings name one
	layout, folder, err := nx2flowGamesTarget(ctx, client)
	if err != nil {
		return failed(err)
	}
	target := path.Join(folder, nx2flowCardName(file.Name, file.titleId))

	// what goes where: the file, or each part of a NUP split in parts into a folder of its name
	sources, targets := []string{file.path}, []string{target}
	if file.split {
		parts, err := switchfs.SplitParts(file.path)
		if err != nil {
			return failed(err)
		}
		sources, targets = parts, make([]string, len(parts))
		for i, part := range parts {
			targets[i] = path.Join(target, filepath.Base(part))
		}
		if err := nx2flowPartsFolder(ctx, client, target, targets); err != nil {
			return failed(err)
		}
	}
	sizes := make([]int64, len(sources))
	whole := int64(0)
	for i, source := range sources {
		stat, err := os.Stat(source)
		if err != nil {
			return failed(err)
		}
		sizes[i] = stat.Size()
		whole += sizes[i]
	}
	total := int(max(whole>>20, 1))
	shown := time.Time{}
	done := int64(0)
	for i, source := range sources {
		err := web.nx2flowPut(ctx, client, targets[i], source, sizes[i], func(sent int64) {
			if now := time.Now(); now.Sub(shown) >= 500*time.Millisecond || done+sent == whole {
				shown = now
				web.taskLog().ProgressArg(taskId, int((done+sent)>>20), total, nx2flowSending, file.Name)
			}
		}, func() {
			// read back from the card, which may take a while for a large file
			web.taskLog().ProgressArg(taskId, int((done+sizes[i])>>20), total, nx2flowChecking, file.Name)
		})
		if err != nil {
			if errors.Is(err, ttx.ErrMismatch) {
				web.sugarLogger.Warnf("Send to nx2-flow: %s: %v", file.Name, err)
				return &tasklog.Note{Text: NOTE_NX2FLOW_CHECK, Detail: file.Name}
			}
			return failed(err)
		}
		done += sizes[i]
	}
	if file.split {
		web.sugarLogger.Infof("Send to nx2-flow: %s was sent as a folder of %d parts", file.Name, len(sources))
	}
	web.taskLog().SetResult(taskId, 0, 1)

	if withCover {
		web.taskLog().Progress(taskId, total, total, nx2flowCover)
		picture := web.nx2flowCoverImage(file.titleId)
		if picture == nil {
			web.taskLog().Warn(taskId, NOTE_NX2FLOW_NO_COVER, "")
			return nil
		}
		cover, err := nx2flowCoverJpeg(picture)
		if err != nil {
			// an image the app cannot read (WebP, or a file cut short)
			web.sugarLogger.Warnf("Send to nx2-flow: the cover of %s cannot be read: %v", file.Name, err)
			web.taskLog().Warn(taskId, NOTE_NX2FLOW_COVER, "")
			return nil
		}
		_, err = client.Put(ctx, path.Join(layout.covers, file.titleId+".jpg"), bytes.NewReader(cover), int64(len(cover)), nil)
		if err != nil {
			if ctx.Err() != nil {
				// the game is on the card: only the cover was cut
				web.taskLog().Warn(taskId, NOTE_NX2FLOW_COVER, "")
				return nil
			}
			web.sugarLogger.Warnf("Send to nx2-flow: the cover of %s failed: %v", file.Name, err)
			web.taskLog().Warn(taskId, NOTE_NX2FLOW_COVER, err.Error())
		}
	}
	return nil
}

// cancelNx2flowSend cancels the send of task id, of the user or, for an administrator, of anyone.
// nx2flowMaxPackages is the most packages (the game, its updates, its DLC) the menu and the game
// loader of nx2-flow open a NUP with: one with more is refused there as a whole.
const nx2flowMaxPackages = 64

// nx2flowOpens tells whether nx2-flow opens a NUP by the number of its packages: nil when it does,
// or when the NUP cannot be read here (nx2-flow then says what it makes of it).
func nx2flowOpens(path string) error {
	container, err := switchfs.ReadNup(path)
	if err != nil || len(container.Packages) <= nx2flowMaxPackages {
		return nil
	}
	return fmt.Errorf("nx2-flow does not open it: it opens NUP files of up to %d titles, and this one has %d; a NUP of the game and its update, with fewer DLC, opens there", nx2flowMaxPackages, len(container.Packages))
}

func (web *Web) cancelNx2flowSend(id int64, user string, admin bool) bool {
	s := &web.nx2flow
	s.mutex.Lock()
	defer s.mutex.Unlock()
	run, ok := s.running[id]
	if !ok || run.cancel == nil || (!admin && run.user != user) {
		return false
	}
	run.cancel()
	return true
}

// nx2flowRunning are the tasks of the sends of a user going on.
func (web *Web) nx2flowRunning(user string) []int64 {
	s := &web.nx2flow
	s.mutex.Lock()
	defer s.mutex.Unlock()
	tasks := []int64{}
	for id, run := range s.running {
		if run.user == user && run.task != 0 {
			tasks = append(tasks, id)
		}
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i] < tasks[j] })
	return tasks
}

// handleNx2flowGame gives what the dialog needs for a game: its NUP files, the address the user
// sent to last, and the sends of the user going on.
func (web *Web) handleNx2flowGame(w http.ResponseWriter, r *http.Request) {
	lang := web.requestLanguage(r)
	principal, ok := netPairer(r)
	if !ok {
		writeGlobalError(w, http.StatusForbidden, lang, errNx2flowNotAllowed.Error())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	files := web.nx2flowFiles(mux.Vars(r)["titleId"])
	if files == nil {
		files = []nx2flowFile{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files, "address": web.nx2flowRemembered(principal.Name),
		"port": ttx.DefaultPort, "running": web.nx2flowRunning(principal.Name), "demo": isDemoMode()})
}

// handleNx2flowSend starts a send: {titleId, fileId, address, cover}.
func (web *Web) handleNx2flowSend(w http.ResponseWriter, r *http.Request) {
	lang := web.requestLanguage(r)
	principal, ok := netPairer(r)
	if !ok {
		writeGlobalError(w, http.StatusForbidden, lang, errNx2flowNotAllowed.Error())
		return
	}
	if isDemoMode() {
		writeGlobalError(w, http.StatusForbidden, lang, DEMO_DISABLED)
		return
	}
	body := struct {
		TitleId string `json:"titleId"`
		FileId  string `json:"fileId"`
		Address string `json:"address"`
		Cover   *bool  `json:"cover"`
		Again   bool   `json:"again"`
	}{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil || !titleIdPattern.MatchString(strings.ToUpper(body.TitleId)) {
		writeGlobalError(w, http.StatusBadRequest, lang, errNx2flowNoFile.Error())
		return
	}
	taskId, err := web.sendToNx2flow(nx2flowRequest{User: principal.Name, Ip: clientIp(r), TitleId: body.TitleId, FileId: body.FileId,
		Address: body.Address, Cover: body.Cover == nil || *body.Cover, Again: body.Again})
	if err != nil {
		status := http.StatusInternalServerError
		var refusal *nx2flowRefusal
		if errors.As(err, &refusal) {
			status = refusal.status
			if refusal.unpacked != "" {
				// the dialog shows the folder, and offers to send it anyway
				writeJSON(w, status, map[string]any{"unpacked": refusal.unpacked, "fieldErrors": []FieldError{},
					"globalError": GlobalError{StrongMessage: i18n.Translate(lang, "Error!"),
						Message: fmt.Sprintf(i18n.Translate(lang, string(errNx2flowUnpacked)), refusal.unpacked)}})
				return
			}
		}
		writeGlobalError(w, status, lang, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"task": taskId})
}

// handleNx2flowCancel cancels a send going on.
func (web *Web) handleNx2flowCancel(w http.ResponseWriter, r *http.Request) {
	lang := web.requestLanguage(r)
	principal, ok := netPairer(r)
	if !ok {
		writeGlobalError(w, http.StatusForbidden, lang, errNx2flowNotAllowed.Error())
		return
	}
	id, err := strconv.ParseInt(mux.Vars(r)["id"], 10, 64)
	if err != nil || !web.cancelNx2flowSend(id, principal.Name, principal.IsAdmin()) {
		writeGlobalError(w, http.StatusNotFound, lang, errNx2flowNotFound.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": id})
}

// HandleNx2flow adds the paths of Send to nx2-flow.
func (web *Web) HandleNx2flow() {
	web.router.HandleFunc(nx2flowGamePath+"{titleId:[0-9A-Fa-f]{16}}", web.handleNx2flowGame).Methods(http.MethodGet)
	web.router.HandleFunc(nx2flowSendPath, web.handleNx2flowSend).Methods(http.MethodPost)
	web.router.HandleFunc(nx2flowCancelPath+"{id:[0-9]+}", web.handleNx2flowCancel).Methods(http.MethodPost)
}

// nx2flowAllowed tells the paths of Send to nx2-flow a user who may look sends to: the handlers
// check that they may download.
func nx2flowAllowed(urlPath string) bool {
	return urlPath == nx2flowSendPath || strings.HasPrefix(urlPath, nx2flowCancelPath)
}

// nx2flowPut sends the file at local, of size bytes, to target on the card, telling progress the
// bytes sent, then reads it back from the card (checking is called first) and checks its size
// and sum against the ones sent. A file that did not arrive as it was sent gives an error that is
// ttx.ErrMismatch.
func (web *Web) nx2flowPut(ctx context.Context, client *ttx.Client, target string, local string, size int64, progress func(sent int64),
	checking func()) error {
	source, err := os.Open(local)
	if err != nil {
		return err
	}
	defer source.Close()
	sum, err := client.Put(ctx, target, source, size, progress)
	if err != nil {
		return err
	}
	checking()
	got, hash, err := client.Hash(ctx, target)
	var remote *ttx.RemoteError
	if err != nil && errors.As(err, &remote) && ctx.Err() == nil {
		// nx2-flow keeps a file the card cannot hold whole (4 GB or more in FAT32, or bigger than
		// split= of its menu.cfg) in parts "<name>.001", "<name>.002"…: each one is checked
		if parts, found, perr := nx2flowCheckParts(ctx, client, target, source, size); found {
			if perr != nil {
				return fmt.Errorf("%s on the card in parts: %w", target, perr)
			}
			web.sugarLogger.Infof("Send to nx2-flow: %s is on the card in %d parts", target, parts)
			got, hash, err = uint64(size), sum, nil
		}
	}
	if err != nil {
		return err
	}
	if got != uint64(size) || hash != sum {
		return fmt.Errorf("%w: %s on the card is %d bytes %08x, sent %d bytes %08x", ttx.ErrMismatch, target, got, hash, size, sum)
	}
	return nil
}

// nx2flowPartsFolder makes on the card the folder a NUP split in parts goes to, and deletes from
// it the parts of an earlier send that are not among targets (a game sent before in more parts),
// which nx2-flow would read as the end of the game.
func nx2flowPartsFolder(ctx context.Context, client *ttx.Client, folder string, targets []string) error {
	if err := client.Mkdir(ctx, folder); err != nil {
		return err
	}
	entries, err := client.List(ctx, folder)
	if err != nil {
		return err
	}
	wanted := map[string]bool{}
	for _, target := range targets {
		wanted[path.Base(target)] = true
	}
	for _, entry := range entries {
		if entry.Dir || entry.Name == "" || wanted[entry.Name] || strings.Trim(entry.Name, "0123456789") != "" {
			continue
		}
		if err := client.Delete(ctx, path.Join(folder, entry.Name)); err != nil {
			return err
		}
	}
	return nil
}

// nx2flowCheckParts checks a file nx2-flow keeps in parts "<name>.001", "<name>.002"… beside
// target: their sizes add up to the size of the file sent, and each one has the sum of its piece
// of source. found tells whether parts are there at all; it gives how many.
func nx2flowCheckParts(ctx context.Context, client *ttx.Client, target string, source *os.File, size int64) (parts int, found bool, err error) {
	entries, err := client.List(ctx, path.Dir(target))
	if err != nil {
		return 0, false, err
	}
	sizes := map[string]uint64{}
	for _, entry := range entries {
		if !entry.Dir {
			sizes[entry.Name] = entry.Size
		}
	}
	base := path.Base(target)
	var offset int64
	for number := 1; ; number++ {
		name := fmt.Sprintf("%s.%03d", base, number)
		partSize, ok := sizes[name]
		if !ok {
			break
		}
		found = true
		got, hash, err := client.Hash(ctx, path.Join(path.Dir(target), name))
		if err != nil {
			return number - 1, true, err
		}
		if got != partSize || offset+int64(got) > size {
			return number - 1, true, fmt.Errorf("%w: %s is %d bytes", ttx.ErrMismatch, name, got)
		}
		local := crc32.NewIEEE()
		if _, err := io.Copy(local, io.NewSectionReader(source, offset, int64(got))); err != nil {
			return number - 1, true, err
		}
		if local.Sum32() != hash {
			return number - 1, true, fmt.Errorf("%w: %s", ttx.ErrMismatch, name)
		}
		offset += int64(got)
		parts = number
	}
	if found && offset != size {
		return parts, true, fmt.Errorf("%w: the parts hold %d of %d bytes", ttx.ErrMismatch, offset, size)
	}
	return parts, found, nil
}
