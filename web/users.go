package web

import (
	"encoding/json"
	"errors"
	"github.com/dtrunk90/switch-library-manager-web/internal/durable"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// the roles, from the one that may do the least: a guest looks, a player (the read-only
// users of before) also downloads, an editor also looks after the library without deleting
// anything, and an administrator does everything
const (
	ROLE_GUEST  = "guest"
	ROLE_VIEWER = "viewer"
	ROLE_EDITOR = "editor"
	ROLE_ADMIN  = "admin"
	// a role of API keys only, for a console: it lists the library at /install/ and downloads
	// from it, and opens no page (see netinstall.go)
	ROLE_CONSOLE = "console"
	// a role of API keys only, for a computer paired as a console is: it keeps the saves of an
	// emulator of the computer in step with the library, at /install/saves, and nothing else
	// (see netsaves_eden.go)
	ROLE_PC = "pc"

	USERS_FILENAME = "users.json"
)

// errors shown to the user, translated by the interface
var (
	ErrUserName        = errors.New("The user name may only contain letters, numbers, dots, dashes and underscores (up to 32).")
	ErrUserExists      = errors.New("A user with this name already exists.")
	ErrUserNotFound    = errors.New("The user does not exist.")
	ErrRole            = errors.New("Unknown role.")
	ErrLastAdmin       = errors.New("At least one administrator is needed.")
	ErrDeleteSelf      = errors.New("You cannot delete your own account.")
	ErrWrongPassword   = errors.New("The current password is wrong.")
	ErrEnvironmentUser = errors.New("This user is set with environment variables and cannot be changed here.")
)

var userErrors = []error{ErrUserName, ErrUserExists, ErrUserNotFound, ErrPasswordLength, ErrPasswordCommon, ErrPasswordName, ErrRole, ErrLastAdmin, ErrDeleteSelf, ErrWrongPassword, ErrEnvironmentUser,
	ErrSetupCodeMissing, ErrSetupCode, ErrSetupCodeBlocked, ErrEmail, ErrEmailTaken, ErrOidcNotLinked}

var validUserName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)

// User is an account of the web interface.
type User struct {
	Name         string `json:"name"`
	Role         string `json:"role"`
	PasswordHash string `json:"password_hash"`
	// interface language of the user; empty for the language of the app
	Language string `json:"language,omitempty"`
	// colour of the avatar, one of avatarColors; empty for the colours of the app
	Color   string    `json:"color,omitempty"`
	Created time.Time `json:"created"`
	// the last sign-in, in the login page or by an API client; zero if never
	LastLogin time.Time `json:"last_login,omitzero"`
	// the keys API clients sign in with, see apikeys.go
	APIKeys []APIKey `json:"api_keys,omitempty"`
	// the email a sign-in portal names the user with, set by an administrator (see proxyauth.go)
	Email string `json:"email,omitempty"`
	// the account of the provider of OpenID Connect the user signs in with, linked at the first
	// sign-in: a hash of its issuer and subject (see oidc.go)
	OidcSubject string `json:"oidc_subject,omitempty"`
}

// HasPassword tells a user who can sign in with a password: one made by a sign-in portal has
// none until an administrator sets one.
func (u User) HasPassword() bool {
	return u.PasswordHash != ""
}

// clone is a copy of the user that shares nothing with the stored one.
func (u *User) clone() User {
	copied := *u
	copied.APIKeys = slices.Clone(u.APIKeys)
	return copied
}

// loginNoteInterval is how often the last sign-in of a user is written: an API client signs in
// with every request, and users.json is not written for each one.
const loginNoteInterval = 10 * time.Minute

func (u User) IsAdmin() bool {
	return u.Role == ROLE_ADMIN
}

// UserStore keeps the accounts in users.json in the data folder.
type UserStore struct {
	mutex sync.RWMutex
	path  string
	users map[string]*User // by lower case name
	// a user configured with environment variables, which is always an administrator
	reservedName string
	// the API keys that passed lately, by cacheKey: see FindAPIKey
	keysSeen sync.Map
}

// a hash compared when the user does not exist, so the response time does not tell
// whether a name exists
// the cost of the password hashes: a guess takes a quarter of a second
const passwordCost = 12

var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("not a real password"), passwordCost)

func loadUserStore(dataFolder string, reservedName string) (*UserStore, error) {
	return loadUserFile(filepath.Join(dataFolder, USERS_FILENAME), reservedName)
}

func loadUserFile(path string, reservedName string) (*UserStore, error) {
	store := &UserStore{path: path, users: map[string]*User{}, reservedName: reservedName}
	data, err := os.ReadFile(store.path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	users := []*User{}
	if err := json.Unmarshal(data, &users); err != nil {
		return nil, err
	}
	for _, user := range users {
		store.users[strings.ToLower(user.Name)] = user
	}
	return store, nil
}

// reload reads the users file again, after it was replaced.
func (s *UserStore) reload() error {
	loaded, err := loadUserFile(s.path, s.reservedName)
	if err != nil {
		return err
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.users = loaded.users
	return nil
}

// List returns the users sorted by name.
func (s *UserStore) List() []User {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	users := make([]User, 0, len(s.users))
	for _, user := range s.users {
		users = append(users, user.clone())
	}
	sort.Slice(users, func(i, j int) bool { return strings.ToLower(users[i].Name) < strings.ToLower(users[j].Name) })
	return users
}

func (s *UserStore) Count() int {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	return len(s.users)
}

func (s *UserStore) Get(name string) (User, bool) {
	s.mutex.RLock()
	defer s.mutex.RUnlock()
	user, ok := s.users[strings.ToLower(name)]
	if !ok {
		return User{}, false
	}
	return user.clone(), true
}

// Verify checks a password; it takes the same time whether the user exists or not.
func (s *UserStore) Verify(name string, password string) (User, bool) {
	user, ok := s.Get(name)
	hash := dummyHash
	// a user without a password takes as long as one that does not exist
	if ok && user.HasPassword() {
		hash = []byte(user.PasswordHash)
	}
	if compareHash(hash, password) != nil || !ok || !user.HasPassword() {
		return User{}, false
	}
	return user, true
}

// hashSlots limits the bcrypt and Argon2id checks going on at the same time: each takes a
// processor for a while, and a flood of passwords would leave none for the app.
var hashSlots = make(chan struct{}, max(2, runtime.NumCPU()/2))

// compareHash checks a password against its bcrypt hash, a few at a time.
func compareHash(hash []byte, password string) error {
	hashSlots <- struct{}{}
	defer func() { <-hashSlots }()
	return bcrypt.CompareHashAndPassword(hash, []byte(password))
}

func (s *UserStore) Add(name string, password string, role string) error {
	return s.add(name, password, role, false)
}

// add creates a user; onlyFirst refuses it when a user exists already.
func (s *UserStore) add(name string, password string, role string, onlyFirst bool) error {
	if !validUserName.MatchString(name) {
		return ErrUserName
	}
	if !validRole(role) {
		return ErrRole
	}
	if err := checkPassword(name, password); err != nil {
		return err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}

	s.mutex.Lock()
	defer s.mutex.Unlock()
	key := strings.ToLower(name)
	if _, exists := s.users[key]; exists || (s.reservedName != "" && strings.EqualFold(name, s.reservedName)) {
		return ErrUserExists
	}
	if onlyFirst && len(s.users) > 0 {
		return ErrUserExists
	}
	s.users[key] = &User{Name: name, Role: role, PasswordHash: hash, Created: time.Now()}
	return s.save()
}

// SetLanguage changes the interface language of a user ("" for the language of the app).
func (s *UserStore) SetLanguage(name string, lang string) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	user, ok := s.users[strings.ToLower(name)]
	if !ok {
		return ErrUserNotFound
	}
	user.Language = lang
	return s.save()
}

// avatarColors are the colours an avatar can take.
var avatarColors = []string{"red", "orange", "yellow", "green", "teal", "cyan", "blue", "purple", "pink", "gray"}

// SetColor changes the colour of the avatar of a user; an unknown colour gives the colours
// of the app.
func (s *UserStore) SetColor(name string, color string) error {
	if !slices.Contains(avatarColors, color) {
		color = ""
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	user, ok := s.users[strings.ToLower(name)]
	if !ok {
		return ErrUserNotFound
	}
	user.Color = color
	return s.save()
}

// NoteLogin records a sign-in of a user, at most once every loginNoteInterval. The user of the
// environment variables is not in the store and has none.
func (s *UserStore) NoteLogin(name string, when time.Time) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	user, ok := s.users[strings.ToLower(name)]
	if !ok || when.Sub(user.LastLogin) < loginNoteInterval {
		return nil
	}
	user.LastLogin = when
	return s.save()
}

func (s *UserStore) SetRole(name string, role string) error {
	if !validRole(role) {
		return ErrRole
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	user, ok := s.users[strings.ToLower(name)]
	if !ok {
		return ErrUserNotFound
	}
	if user.Role == ROLE_ADMIN && role != ROLE_ADMIN && s.adminCountLocked() == 1 && s.reservedName == "" {
		return ErrLastAdmin
	}
	user.Role = role
	return s.save()
}

func (s *UserStore) SetPassword(name string, password string) error {
	if err := checkPassword(name, password); err != nil {
		return err
	}
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	user, ok := s.users[strings.ToLower(name)]
	if !ok {
		return ErrUserNotFound
	}
	// a new hash also ends the sessions of the user, see sessionTag
	user.PasswordHash = hash
	return s.save()
}

func (s *UserStore) Delete(name string) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	key := strings.ToLower(name)
	user, ok := s.users[key]
	if !ok {
		return ErrUserNotFound
	}
	if user.Role == ROLE_ADMIN && s.adminCountLocked() == 1 && s.reservedName == "" && len(s.users) > 1 {
		// the remaining users could not manage the accounts any more
		return ErrLastAdmin
	}
	delete(s.users, key)
	return s.save()
}

func (s *UserStore) adminCountLocked() int {
	count := 0
	for _, user := range s.users {
		if user.Role == ROLE_ADMIN {
			count++
		}
	}
	return count
}

// save writes the users with permissions for the owner only. The mutex must be held.
func (s *UserStore) save() error {
	users := make([]*User, 0, len(s.users))
	for _, user := range s.users {
		users = append(users, user)
	}
	sort.Slice(users, func(i, j int) bool { return strings.ToLower(users[i].Name) < strings.ToLower(users[j].Name) })
	data, err := json.MarshalIndent(users, "", " ")
	if err != nil {
		return err
	}
	return durable.WriteFile(s.path, data)
}

func hashPassword(password string) (string, error) {
	// the length is also checked by checkPassword before this, this is the last guard
	if len(password) < minPasswordLength || len(password) > maxPasswordLength {
		return "", ErrPasswordLength
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), passwordCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// roles are the roles in the order they are offered.
var roles = []string{ROLE_GUEST, ROLE_VIEWER, ROLE_EDITOR, ROLE_ADMIN}

func validRole(role string) bool {
	for _, known := range roles {
		if role == known {
			return true
		}
	}
	return false
}

// roleNames are the names of the roles, translated by the interface.
var roleNames = map[string]string{ROLE_GUEST: "Guest", ROLE_VIEWER: "Player", ROLE_EDITOR: "Editor", ROLE_ADMIN: "Administrator"}

// RoleChoice is a role with its name and what it may do, for the pages.
type RoleChoice struct {
	Value string
	Name  string
	Text  string
}

var roleTexts = map[string]string{
	ROLE_GUEST:  "Looks at the library, without downloading anything.",
	ROLE_VIEWER: "Looks at the library and downloads games, updates, DLC and cheats.",
	ROLE_EDITOR: "Also uploads, synchronizes, checks and compresses games, and keeps favorites, the wishlist and collections; deletes nothing and changes no settings.",
	ROLE_ADMIN:  "Everything, also deleting files, organizing them, the settings, the users and the backups.",
	// only for API keys (see apiKeyRoles)
	ROLE_CONSOLE: "Only lists the library for a console to install from it over the network, and downloads from it. Opens no page.",
	ROLE_PC:      "Only keeps the saves of an emulator of a computer in step with the saves of its user. Opens no page.",
}

func RoleChoices() []RoleChoice {
	choices := make([]RoleChoice, len(roles))
	for i, role := range roles {
		choices[i] = RoleChoice{Value: role, Name: roleNames[role], Text: roleTexts[role]}
	}
	return choices
}
