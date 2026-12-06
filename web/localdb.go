package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/db"
)

// The library database (slm.db) is held by one program at a time: the system locks it while it
// is open. Another copy of the app with the same data folder, or a container still stopping,
// keeps it locked. The app then waits with the page of the start, saying who holds it, instead
// of ending: in Docker, ending would only start it again, every minute, while the lock stays.

// LOCAL_DB_OWNER_FILENAME tells who opened the library database: only to say it while another
// copy waits for it. The lock of the system is what keeps two copies out, not this file.
const LOCAL_DB_OWNER_FILENAME = "slm.db.owner"

// how often the app tries again to open the library database another program holds, and how
// long each try waits for it
var (
	localDbRetry = 15 * time.Second
	localDbTry   = 2 * time.Second
)

// the texts of the page of the start while the library database is held, in English to translate
const (
	NOTICE_LOCAL_DB_HELD_BY = "The library database is in use by another copy of the app (%v, since %v). Two copies must not use the same data folder."
	NOTICE_LOCAL_DB_HELD    = "The library database is in use by another program. Two copies of the app must not use the same data folder."
)

// errStoppedWaiting ends the wait for the library database when the app stops.
var errStoppedWaiting = errors.New("the app stopped while the library database was in use by another program")

// localDbOwner is what LOCAL_DB_OWNER_FILENAME holds: the name of the computer (in Docker, the
// ID of the container), the process and when it opened the database.
type localDbOwner struct {
	Host    string    `json:"host"`
	PID     int       `json:"pid"`
	Started time.Time `json:"started"`
}

func thisLocalDbOwner() localDbOwner {
	host, _ := os.Hostname()
	return localDbOwner{Host: host, PID: os.Getpid(), Started: time.Now()}
}

func (web *Web) localDbOwnerPath() string {
	return filepath.Join(web.dataFolder, LOCAL_DB_OWNER_FILENAME)
}

func (web *Web) readLocalDbOwner() (localDbOwner, bool) {
	owner := localDbOwner{}
	data, err := os.ReadFile(web.localDbOwnerPath())
	if err != nil || json.Unmarshal(data, &owner) != nil || owner.Host == "" {
		return localDbOwner{}, false
	}
	return owner, true
}

// writeLocalDbOwner says, once the app has opened the library database, that it holds it.
func (web *Web) writeLocalDbOwner() {
	data, _ := json.Marshal(thisLocalDbOwner())
	if err := os.WriteFile(web.localDbOwnerPath(), data, 0o644); err != nil {
		web.sugarLogger.Debugf("The owner of the library database could not be written: %v", err)
	}
}

// removeLocalDbOwner removes the owner as the app stops, only when it is still this app: another
// copy may have opened the database in between.
func (web *Web) removeLocalDbOwner() {
	owner, ok := web.readLocalDbOwner()
	this := thisLocalDbOwner()
	if ok && owner.Host == this.Host && owner.PID == this.PID {
		os.Remove(web.localDbOwnerPath())
	}
}

// localDbHolder is the notice of the page of the start while the library database is held: who
// holds it, when known. An owner with the name and the process of this app is what an app
// stopped without closing it left (a container started again keeps its name, and often the
// number of its process), not who holds it now.
func (web *Web) localDbHolder() (string, []any) {
	owner, ok := web.readLocalDbOwner()
	this := thisLocalDbOwner()
	if !ok || (owner.Host == this.Host && owner.PID == this.PID) {
		return NOTICE_LOCAL_DB_HELD, nil
	}
	return NOTICE_LOCAL_DB_HELD_BY, []any{fmt.Sprintf("%s, PID %d", owner.Host, owner.PID), owner.Started.Local().Format("2006-01-02 15:04")}
}

// openLocalDB opens the library database. While another program holds it, the page of the start
// says so, the log says it once, and it is tried again every localDbRetry until it is free or the
// app stops. Any other failure is returned at once.
func (web *Web) openLocalDB() (*db.LocalSwitchDBManager, error) {
	logged := ""
	for {
		manager, err := db.OpenLocalSwitchDBManager(web.dataFolder, localDbTry)
		if err == nil {
			setStartingNotice("")
			if logged != "" {
				web.sugarLogger.Info("The library database is free again: the app goes on starting")
			}
			web.writeLocalDbOwner()
			return manager, nil
		}
		if !db.IsLocked(err) {
			return nil, err
		}
		format, args := web.localDbHolder()
		setStartingNotice(format, args...)
		if message := fmt.Sprintf(format, args...); message != logged {
			web.sugarLogger.Warnf("%s The app waits for it and tries again every %v (%s).", message, localDbRetry, filepath.Join(web.dataFolder, db.LOCAL_DB_FILENAME))
			logged = message
		}
		for waited := time.Duration(0); waited < localDbRetry; waited += 100 * time.Millisecond {
			if web.stopping.Load() {
				return nil, errStoppedWaiting
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

// closeDatabases closes the library database and the processed titles as the app stops, so a
// copy started next (an update, a container started again) can open them at once. A scan
// writing to it is waited for a few seconds at most; what it does later fails without harm.
func (web *Web) closeDatabases() {
	// the processed titles are not opened any more once the app stops
	web.storeOnce.Do(func() {})
	manager, store := web.localDbManager, web.store
	done := make(chan struct{})
	go func() {
		defer close(done)
		if manager != nil {
			web.removeLocalDbOwner()
			manager.Close()
		}
		if store != nil {
			store.Close()
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		web.sugarLogger.Warn("The library database is still in use: it is let go as the app ends")
	}
}
