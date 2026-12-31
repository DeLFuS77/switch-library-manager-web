// Package activity is the activity log: who changed what, deleted, organized or compressed
// files, restored backups, saved settings and managed users, and who signed in. Administrators
// see it on the Users page. Only actions that succeeded are recorded.
package activity

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
)

const (
	ACTIVITY_FILENAME = "activity.json"
	maxActivities     = 500
	// the failed and blocked sign-ins kept at most: a flood of them from many addresses cannot
	// push the other actions out of the log
	MaxFailedSignIns = 100
)

// actions, translated by the interface
const (
	ACTION_SETTINGS   = "Saved the settings"
	ACTION_ORGANIZE   = "Organized the files"
	ACTION_SPACE      = "Deleted files on the Space page"
	ACTION_GAME       = "Deleted files of a game"
	ACTION_INBOX      = "Deleted files of the inbox"
	ACTION_COMPRESS   = "Started a compression"
	ACTION_DECOMPRESS = "Started a decompression"
	ACTION_RESTORE    = "Restored a backup"
	ACTION_USER_NEW   = "Created a user"
	ACTION_USER_ROLE  = "Changed the role of a user"
	ACTION_USER_PASS  = "Changed the password of a user"
	ACTION_USER_DEL   = "Deleted a user"
	ACTION_UPLOAD     = "Uploaded a game"
	ACTION_SYNC       = "Updated the titles database"
	ACTION_VERIFY     = "Started a file check"
	ACTION_LOGIN_OK   = "Signed in"
	ACTION_LOGIN_FAIL = "Failed sign-in"
	ACTION_LOGIN_LOCK = "Sign-in blocked (too many tries)"
	ACTION_KEY_NEW    = "Created an API key"
	ACTION_KEY_USE    = "Signed in with an API key"
	ACTION_KEY_DEL    = "Revoked an API key"
	// signed in by a portal in front of the app (see proxyauth.go)
	ACTION_PORTAL_PROXY = "Signed in through the proxy"
	ACTION_PORTAL_CF    = "Signed in with Cloudflare Access"
	// signed in with OpenID Connect (see oidc.go), and a user unlinked from the account of the
	// provider
	ACTION_PORTAL_OIDC = "Signed in with OpenID Connect"
	ACTION_OIDC_UNLINK = "Unlinked a user from OpenID Connect"
	// the email a portal names a user with, and the options of the portal
	ACTION_USER_EMAIL      = "Changed the email of a user"
	ACTION_PORTAL_SETTINGS = "Changed the sign-in portal"
	// the temporary files of a task cut halfway, removed (see leftovers.go)
	ACTION_LEFTOVERS = "Removed temporary files left halfway"
	// a file of the library sent to the installer of a console (see web/netinstall.go)
	ACTION_NET_INSTALL = "Sent a file to a console"
	// a game sent to a console from the web, and the answer of the console (see web/netpush.go)
	ACTION_NET_PUSH     = "Sent a game to a console to install"
	ACTION_NET_PUSH_YES = "A console accepted an install"
	ACTION_NET_PUSH_NO  = "A console declined an install"
	// the files of a run of Organize put back where they were
	ACTION_UNDO_ORGANIZE = "Undid an organize"
	// a report of what went wrong sent by a console (see web/netreports.go)
	ACTION_NET_REPORT = "A console sent a report"
	// a game a console is asked to remove from the web, and what the console did (see
	// web/netremove.go)
	ACTION_NET_REMOVE      = "Asked a console to remove a game"
	ACTION_NET_REMOVE_YES  = "A console removed a game"
	ACTION_NET_REMOVE_NO   = "A console declined to remove a game"
	ACTION_NET_REMOVE_FAIL = "A console could not remove a game"
	// the save of a game changed both in an emulator and in the library, and which one the
	// emulator keeps (see web/netsaves_eden.go)
	ACTION_SAVES_CONFLICT = "Both saves of a game changed"
	ACTION_SAVES_CHOICE   = "Chose the save an emulator keeps"
	// a NUP file sent to nx2-flow on a Switch 2 (see web/nx2flow.go)
	ACTION_NX2FLOW = "Sent a game to nx2-flow"
	// a console asked to check all its games, to repair the damaged ones, or to get ready as
	// another console (see web/netverify.go and web/netprepare.go)
	ACTION_NET_VERIFY  = "Asked a console to check all its games"
	ACTION_NET_REPAIR  = "Asked a console to repair its damaged games"
	ACTION_NET_PREPARE = "Asked a console to get ready as another one"
	// a game asked for from a console with its parental controls on, and declined (see web/netasks.go)
	ACTION_NET_ASK    = "A game was asked for from a console"
	ACTION_NET_ASK_NO = "Declined a game asked for from a console"
	// the mods of a game kept in the library (see web/netmods.go)
	ACTION_MOD_UPLOAD = "Uploaded a mod"
	ACTION_MOD_DELETE = "Deleted a mod"
)

var Actions = []string{ACTION_SETTINGS, ACTION_ORGANIZE, ACTION_SPACE, ACTION_GAME, ACTION_INBOX, ACTION_COMPRESS, ACTION_DECOMPRESS, ACTION_RESTORE, ACTION_USER_NEW, ACTION_USER_ROLE, ACTION_USER_PASS, ACTION_USER_DEL, ACTION_LEFTOVERS, ACTION_UPLOAD, ACTION_SYNC, ACTION_VERIFY, ACTION_LOGIN_OK, ACTION_LOGIN_FAIL, ACTION_LOGIN_LOCK,
	ACTION_KEY_NEW, ACTION_KEY_USE, ACTION_KEY_DEL, ACTION_PORTAL_PROXY, ACTION_PORTAL_CF, ACTION_USER_EMAIL, ACTION_PORTAL_SETTINGS,
	ACTION_PORTAL_OIDC, ACTION_OIDC_UNLINK, ACTION_NET_INSTALL, ACTION_NET_PUSH, ACTION_NET_PUSH_YES, ACTION_NET_PUSH_NO, ACTION_UNDO_ORGANIZE,
	ACTION_NET_REPORT, ACTION_NET_REMOVE, ACTION_NET_REMOVE_YES, ACTION_NET_REMOVE_NO, ACTION_NET_REMOVE_FAIL,
	ACTION_SAVES_CONFLICT, ACTION_SAVES_CHOICE, ACTION_NX2FLOW, ACTION_NET_VERIFY, ACTION_NET_REPAIR, ACTION_NET_PREPARE,
	ACTION_NET_ASK, ACTION_NET_ASK_NO, ACTION_MOD_UPLOAD, ACTION_MOD_DELETE}

// Entry is an action of a user.
type Entry struct {
	Time   time.Time `json:"time"`
	User   string    `json:"user,omitempty"`
	Action string    `json:"action"`
	Detail string    `json:"detail,omitempty"`
	// the address the action came from, when it is known
	IP string `json:"ip,omitempty"`
}

type Log struct {
	// NoUser is an owner that is no user: what is of it is recorded as done without login
	NoUser  string
	mutex   sync.Mutex
	path    string
	entries []Entry
}

// Load reads the log saved at path.
func Load(path string) *Log {
	log := &Log{path: path}
	log.Reload()
	return log
}

// Reload reads the log again, also after a backup was restored.
func (l *Log) Reload() {
	entries := []Entry{}
	if data, ok := durable.ReadStore(l.path); ok {
		durable.ParseStore(l.path, data, &entries)
	}
	l.mutex.Lock()
	l.entries = entries
	l.mutex.Unlock()
}

// Add records an action, newest first.
func (l *Log) Add(entry Entry) {
	if entry.User == l.NoUser {
		entry.User = ""
	}
	l.mutex.Lock()
	defer l.mutex.Unlock()
	l.entries = append([]Entry{entry}, l.entries...)
	if failedSignIn(entry) {
		// only the newest failed sign-ins stay
		kept, failures := l.entries[:0], 0
		for _, each := range l.entries {
			if failedSignIn(each) {
				if failures++; failures > MaxFailedSignIns {
					continue
				}
			}
			kept = append(kept, each)
		}
		l.entries = kept
	}
	if len(l.entries) > maxActivities {
		l.entries = l.entries[:maxActivities]
	}
	if data, err := json.MarshalIndent(l.entries, "", " "); err == nil {
		durable.WriteFile(l.path, data)
	}
}

func failedSignIn(entry Entry) bool {
	return entry.Action == ACTION_LOGIN_FAIL || entry.Action == ACTION_LOGIN_LOCK
}

// Preview is the newest entries, at most n.
func Preview(entries []Entry, n int) []Entry {
	if len(entries) > n {
		return entries[:n]
	}
	return entries
}

func (l *Log) List() []Entry {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	return append([]Entry(nil), l.entries...)
}
