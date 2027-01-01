package web

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/internal/cable"
)

// The consoles on a USB cable while the app has no users. Over the network a console needs a user
// with a password, as anybody there could ask. The cable is plugged into this computer, so the
// console is accepted as always, with the code it shows, by whoever opens the app: its key is of
// cableOwner, which is no account, is taken only over the cable, and does only what a console may.
// With users, a console on the cable is one more of them.

const (
	// apart from the users: one of them would turn the login on
	CABLE_FILENAME = "cable.json"
	// never the name of a user, which has no spaces (see validUserName)
	cableOwner = "USB cable"
)

type overCableKey struct{}

// cableContext marks the requests of a connection over a cable, for the web server.
func cableContext(ctx context.Context, conn net.Conn) context.Context {
	if cable.Carries(conn) {
		return context.WithValue(ctx, overCableKey{}, true)
	}
	return ctx
}

// overCable tells a request of a console on a USB cable.
func overCable(r *http.Request) bool {
	over, _ := r.Context().Value(overCableKey{}).(bool)
	return over
}

// loadCableKeys reads the consoles accepted without users. A file that cannot be read does not stop
// the app: they are accepted again.
func loadCableKeys(dataFolder string) *UserStore {
	path := filepath.Join(dataFolder, CABLE_FILENAME)
	store, err := loadUserFile(path, "")
	if err != nil {
		store = &UserStore{path: path, users: map[string]*User{}}
	}
	if _, ok := store.Get(cableOwner); !ok {
		store.users[strings.ToLower(cableOwner)] = &User{Name: cableOwner, Role: ROLE_VIEWER, Created: time.Now()}
	}
	return store
}

// keysOf is where the keys of an owner are kept.
func (a *Auth) keysOf(owner string) *UserStore {
	if owner == cableOwner {
		return a.cable
	}
	return a.users
}

// fromCable is the console of a request over the cable without users, by its key.
func (a *Auth) fromCable(r *http.Request) *Principal {
	secret, ok := requestKey(r)
	if !ok {
		return nil
	}
	principal, key, ok := principalOfKey(a.cable, secret)
	if !ok {
		return nil
	}
	a.keyAttempt(principal.Name, key, clientIp(r), "ok")
	return principal
}

// consoleOwner is who the consoles of a request are of: a user who may accept them (see netPairer)
// or, without users, whoever opens the app, for the ones on the cable.
func consoleOwner(r *http.Request) (*Principal, bool) {
	principal, ok := netPairer(r)
	if !ok && principal.Name == "" && principal.Source == "" && principal.IsAdmin() {
		return &Principal{Name: cableOwner, Role: principal.Role}, true
	}
	return principal, ok
}

// handOverCable gives the consoles accepted without users, with their saves, to the first
// administrator once there is one: they go on with the key they have.
func (web *Web) handOverCable() {
	if web.auth == nil || isDemoMode() {
		return
	}
	admins := slices.DeleteFunc(web.auth.users.List(), func(user User) bool { return !user.IsAdmin() })
	if len(admins) == 0 {
		return
	}
	first := slices.MinFunc(admins, func(a, b User) int { return a.Created.Compare(b.Created) }).Name
	owner, _ := web.auth.cable.Get(cableOwner)
	if len(owner.APIKeys) > 0 {
		// theirs before they are taken away: stopped in between, they are of both and it goes on
		// at the next start
		err := web.auth.users.takeKeys(first, owner.APIKeys)
		if err == nil {
			err = web.auth.cable.dropKeys(cableOwner)
		}
		if err != nil {
			web.sugarLogger.Warnf("The consoles on the USB cable are not of %s yet: %v", first, err)
			return
		}
		web.sugarLogger.Infof("The %d consoles on the USB cable are of %s now", len(owner.APIKeys), first)
	}
	if err := web.moveNetSaves(cableOwner, first); err != nil {
		web.sugarLogger.Warnf("The saves of the consoles on the USB cable are not of %s yet: %v", first, err)
	}
	if setting := web.readEdenLocal(); setting.User == cableOwner {
		setting.User = first
		web.writeEdenLocal(setting)
	}
}

// takeKeys gives a user keys made for another, those they do not have.
func (s *UserStore) takeKeys(name string, keys []APIKey) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	user, ok := s.users[strings.ToLower(name)]
	if !ok {
		return ErrUserNotFound
	}
	before := user.APIKeys
	for _, key := range keys {
		if !slices.ContainsFunc(before, func(has APIKey) bool { return has.ID == key.ID }) {
			user.APIKeys = append(slices.Clip(user.APIKeys), key)
		}
	}
	if err := s.save(); err != nil {
		user.APIKeys = before
		return err
	}
	return nil
}

func (s *UserStore) dropKeys(name string) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	user, ok := s.users[strings.ToLower(name)]
	if !ok {
		return ErrUserNotFound
	}
	before := user.APIKeys
	user.APIKeys = nil
	if err := s.save(); err != nil {
		user.APIKeys = before
		return err
	}
	return nil
}

// moveNetSaves gives the saves of an owner to another, next to the ones they have.
func (web *Web) moveNetSaves(from string, to string) error {
	web.netSaves.Lock()
	defer web.netSaves.Unlock()
	saves, err := web.readNetSaves(from)
	if err != nil || len(saves) == 0 {
		return err
	}
	kept, err := web.readNetSaves(to)
	if err != nil {
		return err
	}
	moved := 0
	back := func() {
		for _, save := range saves[:moved] {
			os.Rename(web.netSavePath(to, save.TitleId, save.Id), web.netSavePath(from, save.TitleId, save.Id))
		}
	}
	for _, save := range saves {
		target := web.netSavePath(to, save.TitleId, save.Id)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			back()
			return err
		}
		// one whose file is gone already is listed as before, without it
		if err := os.Rename(web.netSavePath(from, save.TitleId, save.Id), target); err != nil && !os.IsNotExist(err) {
			back()
			return err
		}
		moved++
	}
	for _, save := range saves {
		if !slices.ContainsFunc(kept, func(has netSave) bool { return has.Id == save.Id }) {
			kept = append(kept, save)
		}
	}
	if err := web.writeNetSaves(to, kept); err != nil {
		back()
		return err
	}
	return web.writeNetSaves(from, []netSave{})
}
