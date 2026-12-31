package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dtrunk90/switch-library-manager-web/settings"
)

const (
	SESSION_COOKIE   = "slm_session"
	SESSION_FILENAME = "session.key"
	sessionLifetime  = 30 * 24 * time.Hour

	// failed logins allowed per key (an address or an account) before it is blocked
	maxLoginFailures = 10
	loginWindow      = 15 * time.Minute
	// a block doubles with each further failure, up to this for an address and less for an
	// account, so flooding a user name cannot lock its owner out for a whole day
	maxLoginBlock   = 24 * time.Hour
	maxAccountBlock = 1 * time.Hour
	// from this many failures a small growing delay is added to each attempt
	tarpitAfter = 3
	tarpitStep  = 400 * time.Millisecond
	maxTarpit   = 4 * time.Second
	// failed logins from everywhere per minute before every attempt is delayed, and that delay
	globalFailureCap = 200
	globalFloodDelay = 2 * time.Second
	// addresses and accounts remembered at most, so an attack cannot fill memory
	maxLimiterEntries = 20000

	// successful basic authentication is remembered, so API clients do not pay for bcrypt
	// on every request
	basicAuthCacheTime = 5 * time.Minute
)

// Principal is who sends a request.
type Principal struct {
	Name string
	Role string
	// "env" for the user set with environment variables, "" when login is disabled
	Source string
	// signed in by a portal in front of the app: VIA_PROXY or VIA_CLOUDFLARE (see proxyauth.go),
	// or with OpenID Connect: VIA_OIDC (see oidc.go)
	Via string
	// how the session was opened, kept when the session is renewed (see markedSessionCookie)
	mark string
	// the name and the id of the API key it signed in with, if it did
	KeyName string
	KeyID   string
}

func (p *Principal) IsAdmin() bool {
	return p != nil && p.Role == ROLE_ADMIN
}

// AuthInfo is what the templates know about the user.
type AuthInfo struct {
	Enabled bool
	User    string
	IsAdmin bool
	// the role of the user, and whether it may look after the library or download from it
	Role        string
	CanEdit     bool
	CanDownload bool
	FromEnv     bool
	// the password of SLM_AUTH_PASSWORD is weak: shown to the administrators
	WeakEnvPassword bool
	// the colour of the avatar of the user, or "" for the colours of the app
	Color string
	// signed in by a portal in front of the app: VIA_PROXY, VIA_CLOUDFLARE or VIA_OIDC, and the
	// name of the button of OpenID Connect
	Via      string
	Provider string
	// the user has paired a console: the page Consoles is in the menu
	Consoles bool
	// the app can be closed from its menu (see closeapp.go)
	CanClose bool
}

type principalKey struct{}

// principalFrom returns who sent the request. Without the authentication middleware (in
// tests) the request is treated like one of an administrator with login disabled.
func principalFrom(r *http.Request) *Principal {
	if p, ok := r.Context().Value(principalKey{}).(*Principal); ok {
		return p
	}
	return &Principal{Role: ROLE_ADMIN}
}

// Auth authenticates and authorizes the requests.
type Auth struct {
	users *UserStore
	// the consoles on a USB cable while there are no users (see cableconsoles.go)
	cable       *UserStore
	envUser     string
	envPassword string
	secret      []byte
	limiter     *loginLimiter
	basicCache  sync.Map // sha256 of name and password -> expiry
	// sessions ended with Log out before they expire
	revoked *revokedSessions
	// when each session was last used, to end the ones nobody uses
	seen *seenSessions
	// login disabled: requests from outside the local network are refused, unless allowed
	remoteWithoutLogin bool
	// why the password of SLM_AUTH_PASSWORD is weak, or nil
	envPasswordWeak error
	// told of each sign-in attempt (user, ip, result, whether the password was long enough)
	onLogin func(user, ip, result string, longEnough bool)
	// told of each sign-in with an API key (its user and name, ip, result), see apikeys.go
	onKey func(user, keyName, ip, result string)
	// when an attempt that is told only now and then was told last, by user, address and result
	toldMutex sync.Mutex
	told      map[string]time.Time
	// the failed and blocked attempts told in the current minute, by address
	toldMinute time.Time
	toldByIp   map[string]int
	// the code that creates the first administrator, while login is off (see setupcode.go)
	setup setupCode
	// the code a user who forgot their password sets a new one with (see recoverycode.go)
	recovery recoveryCode
	// signing in through a portal in front of the app (see proxyauth.go): the options set in the
	// environment and which ones are, the ones of Settings, the keys of Cloudflare Access, what is
	// told of each sign-in and how it went last
	portalEnv      settings.PortalOptions
	portalEnvSet   map[string]bool
	portalSettings func() settings.PortalOptions
	cfKeys         cfAccessKeys
	onPortal       func(event portalEvent)
	portalSeen     portalStatus
	// signing in with OpenID Connect (see oidc.go): what the app read of the provider, and the
	// failed sign-ins by address, apart from the ones with a password
	oidc        oidcProviders
	oidcLimiter *loginLimiter
}

const (
	// an API client signs in with every request: told once a day
	apiLoginTellInterval = 24 * time.Hour
	// a failed or blocked API client, and a blocked login page, keep trying: told once an hour
	retryTellInterval = time.Hour
	// the attempts remembered; past that the oldest are forgotten, or all of them
	maxToldAttempts = 1000
	// failed and blocked attempts told per address and minute: a person who mistypes is told
	// every time, a bot only this often
	maxToldPerMinute = maxLoginFailures + 2
	// the longest name of an attempt kept as it was sent; the names of accounts are shorter
	maxAttemptName = 32
	// the longest name kept in the keys of the login limiter; a longer one is kept as a hash
	maxLimiterName = 64
)

func newAuth(dataFolder string) (*Auth, error) {
	envUser, envPassword, envEnabled, err := authFromEnv()
	if err != nil {
		return nil, err
	}
	if !envEnabled {
		envUser, envPassword = "", ""
	}
	users, err := loadUserStore(dataFolder, envUser)
	if err != nil {
		return nil, err
	}
	secret, err := loadSessionSecret(dataFolder)
	if err != nil {
		return nil, err
	}
	auth := &Auth{users: users, cable: loadCableKeys(dataFolder), envUser: envUser, envPassword: envPassword, secret: secret, limiter: newLoginLimiter(), oidcLimiter: newLoginLimiter(),
		revoked: loadRevokedSessions(dataFolder), seen: loadSeenSessions(dataFolder), remoteWithoutLogin: os.Getenv(REMOTE_WITHOUT_LOGIN_ENV) == "true",
		envPasswordWeak: weakEnvPassword(envUser, envPassword)}
	auth.portalEnv, auth.portalEnvSet = readPortalEnv()
	auth.oidc.client = newOidcClient(nil)
	if err := auth.startSetupCode(); err != nil {
		return nil, err
	}
	return auth, nil
}

// loadSessionSecret reads the key that signs the session cookies, creating it on first use.
func loadSessionSecret(dataFolder string) ([]byte, error) {
	path := filepath.Join(dataFolder, SESSION_FILENAME)
	if data, err := os.ReadFile(path); err == nil {
		if secret, err := hex.DecodeString(strings.TrimSpace(string(data))); err == nil && len(secret) >= 32 {
			return secret, nil
		}
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(secret)), 0600); err != nil {
		return nil, err
	}
	return secret, nil
}

// Enabled reports whether a login is required: a user exists or one is set in the environment.
func (a *Auth) Enabled() bool {
	return a.envUser != "" || a.users.Count() > 0
}

// cacheKeySecret keys the in-memory caches of the logins that passed: made at each start and
// never stored, so a key seen in the memory cannot be checked against guessed passwords.
var cacheKeySecret = func() []byte {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		panic(err)
	}
	return secret
}()

// cacheKey is the key of a login in the in-memory caches.
func cacheKey(value string) string {
	mac := hmac.New(sha256.New, cacheKeySecret)
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))
}

// verify checks a user name and password.
func (a *Auth) verify(name string, password string) (*Principal, bool) {
	if a.envUser != "" {
		expectedUser := sha256.Sum256([]byte(a.envUser))
		expectedPassword := sha256.Sum256([]byte(a.envPassword))
		givenUser := sha256.Sum256([]byte(name))
		givenPassword := sha256.Sum256([]byte(password))
		if subtle.ConstantTimeCompare(givenUser[:], expectedUser[:]) == 1 && subtle.ConstantTimeCompare(givenPassword[:], expectedPassword[:]) == 1 {
			return &Principal{Name: a.envUser, Role: ROLE_ADMIN, Source: "env"}, true
		}
	}
	if user, ok := a.users.Verify(name, password); ok {
		return &Principal{Name: user.Name, Role: user.Role}, true
	}
	return nil, false
}

// lookup returns the current role of a user and the tag its sessions opened as mark says are
// signed with. The tag changes with the password, so changing it ends the existing sessions.
func (a *Auth) lookup(name string, mark string) (*Principal, string, bool) {
	if a.envUser != "" && name == a.envUser {
		tag := sha256.Sum256([]byte("env\x00" + a.envPassword))
		return &Principal{Name: a.envUser, Role: ROLE_ADMIN, Source: "env"}, markTag(hex.EncodeToString(tag[:8]), mark, ""), true
	}
	user, ok := a.users.Get(name)
	if !ok {
		return nil, "", false
	}
	tag := sha256.Sum256([]byte(user.PasswordHash))
	return &Principal{Name: user.Name, Role: user.Role}, markTag(hex.EncodeToString(tag[:8]), mark, user.OidcSubject), true
}

func (a *Auth) sign(name string, expiry int64, tag string) string {
	mac := hmac.New(sha256.New, a.secret)
	mac.Write([]byte(name + "\x00" + strconv.FormatInt(expiry, 10) + "\x00" + tag))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// how a session was opened, kept in its cookie after the signature, which covers it: with
// OpenID Connect, or with OpenID Connect by a member of the administrators group, a mark that
// names the group (see oidcAdminMark). A session opened with a password has no mark.
const (
	sessionOidc      = "o"
	sessionOidcAdmin = "oa-"
)

// validMark tells a mark of a session this version knows.
func validMark(mark string) bool {
	if mark == sessionOidc {
		return true
	}
	hash, ok := strings.CutPrefix(mark, sessionOidcAdmin)
	_, err := hex.DecodeString(hash)
	return ok && len(hash) == oidcAdminMarkLength && err == nil
}

// markTag is the tag of a session with its mark, as it is signed. A session opened with OpenID
// Connect also signs the account of the provider the user is linked with, so unlinking it, or
// linking another one, ends those sessions.
func markTag(tag string, mark string, subject string) string {
	if mark == "" {
		return tag
	}
	return tag + "\x00" + mark + "\x00" + subject
}

// sessionCookie logs the principal in for sessionLifetime.
func (a *Auth) sessionCookie(r *http.Request, name string) *http.Cookie {
	return a.markedSessionCookie(r, name, "")
}

// renewedSessionCookie is a new session of the user of the request, after a change of its
// password ended the one it had, opened as that one was.
func (a *Auth) renewedSessionCookie(r *http.Request) *http.Cookie {
	principal := principalFrom(r)
	return a.markedSessionCookie(r, principal.Name, principal.mark)
}

// markedSessionCookie logs the principal in for sessionLifetime, with how the session was opened.
func (a *Auth) markedSessionCookie(r *http.Request, name string, mark string) *http.Cookie {
	_, tag, _ := a.lookup(name, mark)
	expiry := time.Now().Add(sessionLifetime)
	value := base64.RawURLEncoding.EncodeToString([]byte(name)) + "." + strconv.FormatInt(expiry.Unix(), 10) + "." + a.sign(name, expiry.Unix(), tag)
	if mark != "" {
		value += "." + mark
	}
	return &http.Cookie{Name: SESSION_COOKIE, Value: value, Path: "/", Expires: expiry, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isHttps(r)}
}

// endSession makes the session cookie of the request invalid, also if it was copied elsewhere.
func (a *Auth) endSession(r *http.Request) {
	cookie, err := r.Cookie(SESSION_COOKIE)
	if err != nil || a.fromSession(r) == nil {
		return
	}
	parts := strings.Split(cookie.Value, ".")
	if expiry, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
		a.revoked.add(parts[2], expiry)
	}
}

func clearSessionCookie(r *http.Request) *http.Cookie {
	return &http.Cookie{Name: SESSION_COOKIE, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isHttps(r)}
}

func isHttps(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// fromSession returns the principal of a valid session cookie.
func (a *Auth) fromSession(r *http.Request) *Principal {
	cookie, err := r.Cookie(SESSION_COOKIE)
	if err != nil {
		return nil
	}
	parts := strings.Split(cookie.Value, ".")
	mark := ""
	if len(parts) == 4 && validMark(parts[3]) {
		mark = parts[3]
	} else if len(parts) != 3 {
		return nil
	}
	nameBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().Unix() > expiry {
		return nil
	}
	principal, tag, ok := a.lookup(string(nameBytes), mark)
	if !ok {
		return nil
	}
	if !hmac.Equal([]byte(parts[2]), []byte(a.sign(string(nameBytes), expiry, tag))) {
		return nil
	}
	if a.revoked.has(parts[2]) {
		return nil
	}
	// a session nobody used for two weeks has ended, before the end of its 30 days
	if !a.seen.use(parts[2], expiry, time.Now()) {
		return nil
	}
	if mark != "" {
		principal.Via, principal.mark = VIA_OIDC, mark
		// the group made an administrator: while it is still the group of the administrators
		if strings.HasPrefix(mark, sessionOidcAdmin) && a.oidcAdminGroupOn(mark) {
			principal.Role = ROLE_ADMIN
		}
	}
	return principal
}

// fromBasicAuth checks the Authorization header, used by API clients.
func (a *Auth) fromBasicAuth(r *http.Request) (principal *Principal, attempted bool) {
	name, password, ok := r.BasicAuth()
	if !ok {
		return nil, false
	}
	key := cacheKey(name + "\x00" + password)
	if expiry, ok := a.basicCache.Load(key); ok && time.Now().Before(expiry.(time.Time)) {
		if principal, _, ok := a.lookup(name, ""); ok {
			return principal, true
		}
	}
	principal, ok = a.verify(name, password)
	if !ok {
		return nil, true
	}
	a.basicCache.Store(key, time.Now().Add(basicAuthCacheTime))
	return principal, true
}

// forget drops cached basic authentication, after a password or role change.
func (a *Auth) forget() {
	a.basicCache.Range(func(key, _ any) bool {
		a.basicCache.Delete(key)
		return true
	})
}

// public paths work without login: the login page and the files it needs
func isPublicPath(path string) bool {
	return path == "/login.html" || path == "/logout" || path == "/recover.html" || path == "/recover/ask" || path == "/recover/reset" || path == "/sw.js" || path == oidcLoginPath || path == oidcCallbackPath ||
		strings.HasPrefix(path, "/resources/static/") || strings.HasPrefix(path, "/resources/vendor/")
}

// isPublicRequest tells a request of a public path written plainly: a path with escapes or dots
// (%2e%2e%2f, /../) is not taken for one, whatever it becomes once decoded and cleaned.
func isPublicRequest(r *http.Request) bool {
	if isConsolePublicRequest(r) {
		// a console looking for the app or asking to be paired, before it has a key
		return path.Clean(r.URL.Path) == r.URL.Path
	}
	return isPublicPath(r.URL.Path) && r.URL.EscapedPath() == r.URL.Path && path.Clean(r.URL.Path) == r.URL.Path
}

// anonymous is who sends a request of a public path without being signed in: a guest, or an
// administrator where login is off and any other page would take the request as one.
func (a *Auth) anonymous(r *http.Request) *Principal {
	if !a.Enabled() && !overCable(r) && (a.remoteWithoutLogin || (isLocalRequest(r) && allowedHost(r.Host))) {
		return &Principal{Role: ROLE_ADMIN}
	}
	return &Principal{Role: ROLE_GUEST}
}

// pages and actions of administrators; read-only users can only look and download
var adminOnlyPages = map[string]struct{}{"/settings.html": {}, "/wizard": {}, "/wizard/check": {}, "/wizard/folders": {}, "/wizard/admin": {}, "/saves.html": {}, "/saves/download": {}, "/organize.html": {}, "/users.html": {}, "/activity.html": {}, "/activity.csv": {}, "/compress.html": {}, "/space.html": {}, "/update.html": {}, "/backup/download": {},
	"/compress/xci-list": {}, "/compress/nsz-list": {}, "/compress/recompress-list": {}, "/diagnostics.html": {}, "/maintenance.html": {}, netInstallSummaryPath: {}, offlineShotsPath: {}, closePath: {}}

// downloadPath matches what takes a file of the library out of it: games, updates, DLC, their
// archives, cheats and the lists of the library
var downloadPath = regexp.MustCompile(`^/api/titles/[^/]+(/updates/[^/]+|/dlc/[^/]+|/archive\.zip|/cheats\.(txt|zip))?$|^/api/cheats\.zip$|^/export/|^/sd/list\.txt$|^/install/|^/api/mods/[^/]+/[^/]+$`)

// editorPages are the pages of the tools an editor uses besides the ones of everybody
var editorPages = map[string]struct{}{"/compress.html": {}, "/compress/xci-list": {}, "/compress/nsz-list": {}, "/compress/recompress-list": {}}

// editorActions are what an editor may do besides looking and downloading: none deletes a file
// or changes a setting (a compression keeps the originals for them, see /compress/start)
var editorActions = map[string]struct{}{"/sync": {}, "/verify/start": {}, "/compress/start": {}, "/compress/pause": {}, "/compress/cancel": {},
	"/favorites": {}, "/wishlist": {}, "/owned": {}, "/collections": {}, "/smart-collections": {}, "/covers/retry": {}, "/api/tasks/clear": {}, "/api/queue/remove": {}, "/api/queue/move": {},
	"/uploads/start": {}, "/uploads/finish": {}, "/uploads/cancel": {}, "/uploads/chunk": {}}

// roleAllows reports whether a role may make a request.
func roleAllows(role string, r *http.Request) bool {
	switch role {
	case ROLE_ADMIN:
		return true
	case ROLE_EDITOR:
		return viewerAllowed(r) || editorAllowed(r)
	case ROLE_VIEWER:
		return viewerAllowed(r)
	case ROLE_CONSOLE:
		return consoleAllowed(r)
	case ROLE_PC:
		return pcAllowed(r)
	}
	// a guest, or a role this version does not know: looks, without downloading
	return viewerAllowed(r) && !downloadPath.MatchString(r.URL.Path)
}

func editorAllowed(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		_, ok := editorPages[r.URL.Path]
		return ok
	case http.MethodPost, http.MethodPut:
		if _, ok := editorActions[r.URL.Path]; ok {
			return true
		}
		// and add a mod of a game, as they upload games
		return (strings.HasPrefix(r.URL.Path, "/api/tasks/") && strings.HasSuffix(r.URL.Path, "/dismiss")) || netModChangePath(r)
	case http.MethodDelete:
		// and delete one
		return netModChangePath(r)
	}
	return false
}

// isAdminRequest tells a request of an administrator, or of anyone when login is off (the
// middleware then makes everybody on the local network one).
func isAdminRequest(r *http.Request) bool {
	return principalFrom(r).IsAdmin()
}

func viewerAllowed(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		_, adminOnly := adminOnlyPages[r.URL.Path]
		// the backups hold the settings and the users
		return !adminOnly && !strings.HasPrefix(r.URL.Path, "/backup/")
	case http.MethodPost:
		// the list of files of the SD card planner is a download, as the pages are; every user
		// makes their own API keys
		return r.URL.Path == "/account/password" || r.URL.Path == "/account/language" || r.URL.Path == "/account/color" || r.URL.Path == "/logout" || r.URL.Path == "/sd/list.txt" || r.URL.Path == "/play" || r.URL.Path == jukeboxFavoritePath ||
			r.URL.Path == "/api/keys" || strings.HasPrefix(r.URL.Path, "/api/install/pairs/") || r.URL.Path == netInstallPushSend ||
			// and send a NUP to nx2-flow, or cancel it
			nx2flowAllowed(r.URL.Path) ||
			// and bring their consoles up to date, or ask them to remove a game
			netConsoleAskPath(r.URL.Path) ||
			// and answer what was asked for from their consoles
			netAskPath(r.URL.Path) ||
			strings.HasPrefix(r.URL.Path, netQueueRead+"/") ||
			// the saves they bring from an emulator, kept with the ones of their consoles
			strings.HasPrefix(r.URL.Path, netSavesApi+"/")
	case http.MethodPatch:
		// the note and the pin of the saves their consoles upload
		return strings.HasPrefix(r.URL.Path, netSavesApi+"/")
	case http.MethodDelete:
		// and revokes them, forgets what is installed on their consoles and deletes their saves
		return strings.HasPrefix(r.URL.Path, "/api/keys/") || strings.HasPrefix(r.URL.Path, netInventoryForgetPrefix) ||
			strings.HasPrefix(r.URL.Path, netSavesApi+"/")
	}
	return false
}

// middleware requires a login when users exist and limits read-only users.
func (a *Auth) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		shortShopAddress(r)
		ownfoilShopAddress(r)
		var principal *Principal
		switch {
		case isPublicRequest(r):
			principal = a.fromPortal(r)
			if principal == nil {
				principal = a.fromSession(r)
			}
			if principal == nil {
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, a.anonymous(r))))
				return
			}
		case !a.Enabled() && overCable(r):
			// a console and not a person: without its key it only asks to be accepted
			if principal = a.fromCable(r); principal == nil {
				w.Header().Set("WWW-Authenticate", `Bearer realm="Switch Library Manager", error="invalid_token"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		case !a.Enabled():
			// without login everybody is an administrator: only on the local network, so an app
			// published on the internet before an administrator is created is not open to anyone
			if !a.remoteWithoutLogin && !isLocalRequest(r) {
				http.Error(w, remoteWithoutLoginMessage, http.StatusForbidden)
				return
			}
			if !a.remoteWithoutLogin && !allowedHost(r.Host) {
				http.Error(w, hostNotAllowedMessage, http.StatusForbidden)
				return
			}
			principal = &Principal{Role: ROLE_ADMIN}
		default:
			// the portal in front says who the person is now, over a session of before
			principal = a.fromPortal(r)
			if principal == nil {
				principal = a.fromSession(r)
			}
			if principal == nil {
				ip := clientIp(r)
				// an API key names no account: it counts against the address only
				secret, bearer := requestKey(r)
				name := ""
				if !bearer {
					name, _, _ = r.BasicAuth()
				}
				keys := loginKeys(ip, name)
				retryAfter, delay := a.limiter.check(keys...)
				if retryAfter > 0 {
					if bearer {
						a.keyAttempt("", APIKey{}, ip, "blocked")
					} else if _, password, had := r.BasicAuth(); had {
						a.loginAttempt(name, ip, "blocked", password, retryTellInterval)
					}
					w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
					http.Error(w, "too many failed logins, try again later", http.StatusTooManyRequests)
					return
				}
				if delay > 0 {
					sleepFor(delay)
				}
				if bearer {
					var key APIKey
					var ok bool
					principal, key, ok = a.fromAPIKey(secret)
					if !ok {
						a.limiter.fail(keys...)
						a.keyAttempt("", APIKey{}, ip, "fail")
						w.Header().Set("WWW-Authenticate", `Bearer realm="Switch Library Manager", error="invalid_token"`)
						http.Error(w, "unauthorized", http.StatusUnauthorized)
						return
					}
					a.limiter.succeed(keys...)
					a.keyAttempt(principal.Name, key, ip, "ok")
				} else {
					var attempted bool
					principal, attempted = a.fromBasicAuth(r)
					if principal == nil {
						if attempted {
							a.limiter.fail(keys...)
							_, password, _ := r.BasicAuth()
							a.loginAttempt(name, ip, "fail", password, retryTellInterval)
						}
						a.unauthorized(w, r)
						return
					}
					a.limiter.succeed(keys...)
					a.loginAttempt(principal.Name, ip, "ok", "", apiLoginTellInterval)
					a.signedIn(principal.Name)
				}
			}
		}

		if !roleAllows(principal.Role, r) {
			http.Error(w, "this action needs an administrator", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, principal)))
	})
}

// shortShopAddress takes a shop of the kind of Tinfoil (Tinfoil, CyberFoil) given only the
// address of the server, with the key of a console as its password, to the index it asks for: its
// root is the index then, as /install/tinfoil is (#180). The key is checked as at that path; a
// browser, which sends no key, still gets the pages.
func shortShopAddress(r *http.Request) {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || (r.URL.Path != "/" && r.URL.Path != "") {
		return
	}
	if _, ok := basicKey(r); !ok {
		return
	}
	r.URL.Path, r.URL.RawPath = netInstallTinfoil, ""
}

// attemptName is the name of a sign-in attempt as it is told and logged: one that cannot be
// the name of an account is cut and loses its control characters, so the names a bot sends
// cannot fill the activity log, the log of the app or the memory.
func (a *Auth) attemptName(name string) string {
	if validUserName.MatchString(name) || (a.envUser != "" && name == a.envUser) {
		return name
	}
	var cleaned strings.Builder
	kept := 0
	for _, r := range name {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			continue
		}
		if kept == maxAttemptName {
			cleaned.WriteString("…")
			break
		}
		cleaned.WriteRune(r)
		kept++
	}
	return cleaned.String()
}

// loginAttempt tells the hook of a sign-in attempt, never passing the password itself. With
// every, an attempt of the same user from the same address with the same result is told only
// once in that time: an API client signs in with every request, and a blocked one keeps trying.
// A blocked address is told once in that time whatever names it tries, and the failures of an
// address are told at most maxToldPerMinute times a minute.
func (a *Auth) loginAttempt(user, ip, result, password string, every time.Duration) {
	if a.onLogin == nil {
		return
	}
	user = a.attemptName(user)
	if !a.shouldTell(user, ip, result, every, time.Now()) {
		return
	}
	a.onLogin(user, ip, result, len(password) >= minPasswordLength)
}

// shouldTell decides whether an attempt is told, and notes it when it is.
func (a *Auth) shouldTell(user, ip, result string, every time.Duration, now time.Time) bool {
	a.toldMutex.Lock()
	defer a.toldMutex.Unlock()
	if result != "ok" {
		if minute := now.Truncate(time.Minute); !a.toldMinute.Equal(minute) || a.toldByIp == nil {
			a.toldMinute = minute
			a.toldByIp = map[string]int{}
		}
		count, seen := a.toldByIp[ip]
		// many addresses in one minute: the new ones wait for the next
		if count >= maxToldPerMinute || (!seen && len(a.toldByIp) >= maxToldAttempts) {
			return false
		}
	}
	if every > 0 {
		key := user + "\x00" + ip + "\x00" + result
		if result == "blocked" {
			key = ip + "\x00" + result
		}
		if last, ok := a.told[key]; ok && now.Sub(last) < every {
			return false
		}
		if len(a.told) >= maxToldAttempts {
			for other, last := range a.told {
				if now.Sub(last) >= apiLoginTellInterval {
					delete(a.told, other)
				}
			}
			// many names or addresses tried within a day: they are told again
			if len(a.told) >= maxToldAttempts {
				clear(a.told)
			}
		}
		if a.told == nil {
			a.told = map[string]time.Time{}
		}
		a.told[key] = now
	}
	if result != "ok" {
		a.toldByIp[ip]++
	}
	return true
}

// signedIn notes the sign-in of a user, shown in Users. A failed write only loses the date.
func (a *Auth) signedIn(name string) {
	if a.users != nil {
		a.users.NoteLogin(name, time.Now())
	}
}

// unauthorized sends browsers to the login page and asks other clients for credentials.
func (a *Auth) unauthorized(w http.ResponseWriter, r *http.Request) {
	if pageNavigation(r) {
		target := "/login.html"
		// a form sent after the session ended goes to the login page alone
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path != "/" && r.URL.Path != "/index.html" {
			target += "?next=" + url.QueryEscape(r.URL.RequestURI())
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	// requests of the pages' scripts must not open the browser's login dialog: signed in there,
	// the browser would send the password with every request and Log out would not log out
	if !fromPage(r) {
		w.Header().Set("WWW-Authenticate", `Basic realm="Switch Library Manager", charset="UTF-8"`)
	}
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// pageNavigation tells a request of the browser that opens a page, by a link or by sending a
// form: browsers say so with Sec-Fetch-Mode only to secure origins, but a page asks for HTML,
// which the scripts of the pages do not.
func pageNavigation(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Mode") == "navigate" || strings.Contains(r.Header.Get("Accept"), "text/html")
}

// fromPage tells a request sent by a page of a browser: by Sec-Fetch-Site, or, where browsers do
// not send it (plain HTTP on the local network), by the Origin or the Referer they add. API
// clients send neither.
func fromPage(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Site") != "" || r.Header.Get("Origin") != "" || r.Header.Get("Referer") != ""
}

// safeNext keeps redirects after login on this site: a path of it, without control characters
// or backslashes that browsers would turn into a link to another site.
func safeNext(next string) string {
	const home = "/index.html"
	for _, c := range next {
		if c < 0x20 || c == 0x7f || c == '\\' {
			return home
		}
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") || strings.HasPrefix(u.Path, "/login.html") {
		return home
	}
	// what goes to the browser is checked too, as it is
	if target := u.RequestURI(); isLocalUrl(target) {
		return target
	}
	return home
}

// isLocalUrl tells a path of this site: a slash, then neither a slash nor a backslash, which a
// browser would take for another site ("//evil.example", "/\evil.example"). Code scanners know
// a check by this name: a redirect made where it holds goes to this site only.
func isLocalUrl(path string) bool {
	return len(path) > 0 && path[0] == '/' && (len(path) == 1 || (path[1] != '/' && path[1] != '\\'))
}

// redirectLocal sends the browser to a page of this site, checked where it is sent: anything
// else goes to the home page. next comes from the person (a form, a link), through safeNext.
func redirectLocal(w http.ResponseWriter, r *http.Request, next string) {
	if isLocalUrl(next) {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/index.html", http.StatusSeeOther)
}

const (
	// set to "true" when another service (a proxy with its own login, a VPN) protects the app:
	// without users it then also answers outside the local network
	REMOTE_WITHOUT_LOGIN_ENV  = "SLM_ALLOW_REMOTE_WITHOUT_LOGIN"
	remoteWithoutLoginMessage = "Login is disabled, so this app only answers on the local network. Create an administrator in Users from your local network, or set SLM_AUTH_USERNAME and SLM_AUTH_PASSWORD. If another service already protects the app, set " + REMOTE_WITHOUT_LOGIN_ENV + "=true."
)

// remoteHost is the address the request comes from.
func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ALLOWED_HOSTS_ENV lists more names the app answers to without login, besides addresses and
// names of the local network: names, ".domain" for all the names under a domain, or "*" for any.
const ALLOWED_HOSTS_ENV = "SLM_ALLOWED_HOSTS"

const hostNotAllowedMessage = "Login is disabled, so this app only answers to addresses and names of the local network. To open it by this name, add it to " + ALLOWED_HOSTS_ENV + " (names separated by commas), or create an administrator in Users."

// localSuffixes are the endings of names of the local network and of VPNs, never given by
// a public site
var localSuffixes = []string{".localhost", ".local", ".lan", ".home", ".home.arpa", ".internal", ".localdomain", ".ts.net"}

// allowedHosts are the names set in SLM_ALLOWED_HOSTS.
var allowedHosts = strings.FieldsFunc(strings.ToLower(os.Getenv(ALLOWED_HOSTS_ENV)), func(r rune) bool { return r == ',' || r == ' ' || r == ';' })

// allowedHost reports whether the app answers to a name without login: an address, a name
// without a domain (as a NAS is called), a name of the local network or one set in
// SLM_ALLOWED_HOSTS. A public name pointed at the address of the app by another site is not.
func allowedHost(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.TrimSuffix(strings.ToLower(strings.Trim(host, "[]")), ".")
	if host == "" || net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return true
	}
	for _, suffix := range localSuffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	for _, allowed := range allowedHosts {
		if allowed == "*" || allowed == host || (strings.HasPrefix(allowed, ".") && strings.HasSuffix(host, allowed)) {
			return true
		}
	}
	return false
}

// isLocalAddress reports whether an address is of this computer or of a private network.
func isLocalAddress(address string) bool {
	ip := net.ParseIP(strings.Trim(strings.TrimSpace(address), "[]"))
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || sharedAddressSpace.Contains(ip))
}

// 100.64.0.0/10: carrier-grade NAT and VPNs such as Tailscale, never seen as a client address
// coming from the internet
var _, sharedAddressSpace, _ = net.ParseCIDR("100.64.0.0/10")

// forwardedAddresses are the client addresses that reverse proxies report.
func forwardedAddresses(r *http.Request) []string {
	addresses := []string{}
	for _, value := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(value, ",") {
			addresses = append(addresses, strings.TrimSpace(part))
		}
	}
	// X-Real-Ip from proxies such as nginx, the other two from Cloudflare and its tunnels
	for _, header := range []string{"X-Real-Ip", "Cf-Connecting-Ip", "True-Client-Ip"} {
		if value := strings.TrimSpace(r.Header.Get(header)); value != "" {
			addresses = append(addresses, value)
		}
	}
	for _, value := range r.Header.Values("Forwarded") {
		for _, element := range strings.Split(value, ",") {
			for _, pair := range strings.Split(element, ";") {
				if key, value, ok := strings.Cut(strings.TrimSpace(pair), "="); ok && strings.EqualFold(key, "for") {
					value = strings.Trim(value, `"`)
					if host, _, err := net.SplitHostPort(value); err == nil {
						value = host
					}
					addresses = append(addresses, value)
				}
			}
		}
	}
	return addresses
}

// isLocalRequest reports whether a request comes from the local network: from a local address
// and, through a reverse proxy, without any address outside it among the forwarded ones (a
// client can add addresses, but not remove the one its proxy adds). The address of the
// connection decides: a forwarded address can make a request not local, never local, so it can
// never make anybody an administrator while login is off.
func isLocalRequest(r *http.Request) bool {
	if !isLocalAddress(remoteHost(r)) {
		return false
	}
	for _, address := range forwardedAddresses(r) {
		if address != "" && !isLocalAddress(address) {
			return false
		}
	}
	return true
}

// TRUSTED_PROXIES_ENV lists the proxies whose forwarded client addresses are believed: addresses
// or ranges, and "cloudflare" for its published ranges (when Cloudflare connects to the app
// directly instead of through a tunnel on this computer). Not set, every address of the local
// network is believed, as a reverse proxy there needs nothing set; set, only the ones listed,
// so the other computers of the network cannot make up the address they send from.
const TRUSTED_PROXIES_ENV = "SLM_TRUSTED_PROXIES"

// cloudflareRanges are the addresses Cloudflare connects from (https://www.cloudflare.com/ips/).
var cloudflareRanges = []string{
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18",
	"108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17",
	"162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32",
	"2a06:98c0::/29", "2c0f:f248::/32",
}

// trustedProxyNets are the proxies set in SLM_TRUSTED_PROXIES.
var trustedProxyNets = parseTrustedProxies(os.Getenv(TRUSTED_PROXIES_ENV))

// parseTrustedProxies reads a list of addresses, ranges and "cloudflare", separated by commas
// or spaces; what cannot be read is left out.
func parseTrustedProxies(value string) []*net.IPNet {
	nets := []*net.IPNet{}
	add := func(cidr string) {
		if !strings.Contains(cidr, "/") {
			if ip := net.ParseIP(cidr); ip != nil {
				if ip.To4() != nil {
					cidr += "/32"
				} else {
					cidr += "/128"
				}
			}
		}
		if _, network, err := net.ParseCIDR(cidr); err == nil {
			nets = append(nets, network)
		}
	}
	for _, item := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		if strings.EqualFold(item, "cloudflare") {
			for _, cidr := range cloudflareRanges {
				add(cidr)
			}
			continue
		}
		add(item)
	}
	return nets
}

// trustedProxy reports whether forwarded client addresses are believed from an address: one set
// in SLM_TRUSTED_PROXIES, or without it one of the local network (a reverse proxy or a tunnel on
// it). Whether a request is local never depends on this (see isLocalRequest).
func trustedProxy(address string) bool {
	if len(trustedProxyNets) > 0 {
		return configuredProxy(address)
	}
	return net.ParseIP(strings.Trim(strings.TrimSpace(address), "[]")) != nil && isLocalAddress(address)
}

// clientIp is the address of the client, for the login limiter. Through a trusted proxy it is
// the address the proxy reports: Cloudflare's CF-Connecting-IP when there is one, else the last
// forwarded address that is not a proxy, so the clients do not all share the proxy's address.
// From any other address forwarded headers are ignored, so they cannot be forged from outside.
func clientIp(r *http.Request) string {
	host := remoteHost(r)
	if !trustedProxy(host) {
		return host
	}
	// the last forwarded address that is not a proxy, from the headers proxies add to
	forwarded := ""
	seen := false
	for _, value := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(value, ",") {
			if address := strings.Trim(strings.TrimSpace(part), "[]"); net.ParseIP(address) != nil {
				seen = true
				if !trustedProxy(address) {
					forwarded = address
				}
			}
		}
	}
	if !seen {
		for _, address := range forwardedAddresses(r) {
			if address = strings.Trim(address, "[]"); net.ParseIP(address) != nil && !trustedProxy(address) {
				forwarded = address
			}
		}
	}
	// Cloudflare's headers, set by Cloudflare itself: believed from a proxy set in
	// SLM_TRUSTED_PROXIES, from a tunnel that adds no address of its own, or when the proxy in
	// front was reached from a Cloudflare address. Else any client could add them through a
	// proxy that keeps them, with another address on every attempt.
	if configuredProxy(host) || !seen || fromCloudflare(forwarded) {
		for _, header := range []string{"Cf-Connecting-Ip", "True-Client-Ip"} {
			if value := strings.Trim(strings.TrimSpace(r.Header.Get(header)), "[]"); net.ParseIP(value) != nil {
				return value
			}
		}
	}
	if forwarded != "" {
		return forwarded
	}
	return host
}

// configuredProxy reports whether an address is one set in SLM_TRUSTED_PROXIES.
func configuredProxy(address string) bool {
	ip := net.ParseIP(strings.Trim(strings.TrimSpace(address), "[]"))
	if ip == nil {
		return false
	}
	for _, network := range trustedProxyNets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

var cloudflareNets = parseTrustedProxies("cloudflare")

// fromCloudflare reports whether an address is one Cloudflare connects from.
func fromCloudflare(address string) bool {
	ip := net.ParseIP(address)
	if ip == nil {
		return false
	}
	for _, network := range cloudflareNets {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

func (web *Web) authInfo(r *http.Request) AuthInfo {
	principal := principalFrom(r)
	enabled := web.auth != nil && web.auth.Enabled()
	weak := web.auth != nil && web.auth.envPasswordWeak != nil
	info := AuthInfo{Enabled: enabled, User: principal.Name, IsAdmin: principal.IsAdmin(), FromEnv: principal.Source == "env", WeakEnvPassword: weak && principal.IsAdmin()}
	info.Role = principal.Role
	if !validRole(info.Role) {
		info.Role = ROLE_GUEST
	}
	info.CanEdit = info.Role == ROLE_ADMIN || info.Role == ROLE_EDITOR
	info.CanDownload = info.Role != ROLE_GUEST
	info.Via = principal.Via
	if info.Via == VIA_OIDC && web.auth != nil {
		info.Provider = oidcButton(web.auth.portal())
	}
	if web.auth != nil && web.auth.users != nil && principal.Name != "" {
		if user, ok := web.auth.users.Get(principal.Name); ok {
			info.Color = user.Color
		}
		if _, pairs := netPairer(r); pairs {
			info.Consoles = len(web.netUserConsoles(principal.Name)) > 0
		}
	}
	if !enabled && web.auth != nil && !isDemoMode() {
		if owner, pairs := consoleOwner(r); pairs {
			info.Consoles = len(web.netUserConsoles(owner.Name)) > 0
		}
	}
	info.CanClose = web.canClose(r)
	if isDemoMode() {
		if pairer, pairs := netPairer(r); pairs {
			info.Consoles = len(web.netUserConsoles(pairer.Name)) > 0
		}
	}
	return info
}

// loginLimiter slows and blocks failed logins. It keys on both the client address and the
// account name, so one address trying many accounts and many addresses trying one account
// (a botnet with a list of users and passwords) are both stopped. After a few failures a small
// delay is added, barely felt by a person but costly for a bot; after maxLoginFailures the key
// is blocked, and each further failure doubles the block. A global cap slows every attempt
// while a flood from many addresses is going on.
type loginLimiter struct {
	mutex    sync.Mutex
	failures map[string]*loginFailures
	pruned   time.Time
	// failures from everywhere in the current minute
	globalCount  int
	globalMinute time.Time
}

type loginFailures struct {
	count      int
	last       time.Time
	blockUntil time.Time
}

// sleepFor applies the login delay; the tests replace it so they do not wait.
var sleepFor = time.Sleep

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{failures: map[string]*loginFailures{}}
}

// loginKeys are the limiter keys of an attempt: the client address, and the account when a
// name is given. A failed login counts against both, so a single address trying many accounts
// and many addresses trying one account are both stopped.
func loginKeys(ip, name string) []string {
	keys := []string{"ip:" + ip}
	if name = strings.ToLower(strings.TrimSpace(name)); name != "" {
		// a name longer than any account takes little room, whatever its length
		if len(name) > maxLimiterName {
			name = "#" + cacheKey(name)
		}
		keys = append(keys, "user:"+name)
	}
	return keys
}

// block is how long a key stays blocked after n failures: the window, doubled for each failure
// beyond maxLoginFailures, up to cap. An account is capped lower than an address, so flooding
// someone's user name cannot lock them out for as long as it blocks an attacking address.
func block(n int, cap time.Duration) time.Duration {
	wait := loginWindow
	for i := maxLoginFailures; i < n && wait < cap; i++ {
		wait *= 2
	}
	if wait > cap {
		wait = cap
	}
	return wait
}

// check returns how long the keys stay blocked (0 if none is) and the delay to add to this
// attempt. The longest of the keys wins, plus an extra delay while a global flood is going on.
func (l *loginLimiter) check(keys ...string) (retryAfter time.Duration, delay time.Duration) {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	now := time.Now()
	for _, key := range keys {
		entry, ok := l.failures[key]
		if !ok {
			continue
		}
		if wait := entry.blockUntil.Sub(now); wait > retryAfter {
			retryAfter = wait
		}
		if entry.count >= tarpitAfter {
			if d := time.Duration(entry.count-tarpitAfter+1) * tarpitStep; d > delay {
				delay = d
			}
		}
	}
	if delay > maxTarpit {
		delay = maxTarpit
	}
	if l.globalMinute.Equal(now.Truncate(time.Minute)) && l.globalCount >= globalFailureCap {
		delay += globalFloodDelay
	}
	return retryAfter, delay
}

func (l *loginLimiter) fail(keys ...string) {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	now := time.Now()
	minute := now.Truncate(time.Minute)
	if !l.globalMinute.Equal(minute) {
		l.globalMinute = minute
		l.globalCount = 0
	}
	l.globalCount++

	// forget old entries now and then, so the map does not grow forever
	if now.Sub(l.pruned) > time.Minute || len(l.failures) >= maxLimiterEntries {
		l.pruned = now
		for key, entry := range l.failures {
			if now.After(entry.blockUntil) && now.Sub(entry.last) > loginWindow {
				delete(l.failures, key)
			}
		}
	}
	for _, key := range keys {
		if key == "" {
			continue
		}
		if _, ok := l.failures[key]; !ok && len(l.failures) >= maxLimiterEntries {
			l.evictOldest()
		}
		entry, ok := l.failures[key]
		if !ok {
			entry = &loginFailures{}
			l.failures[key] = entry
		}
		// a fresh window after a long quiet time
		if now.After(entry.blockUntil) && now.Sub(entry.last) > loginWindow {
			entry.count = 0
		}
		entry.count++
		entry.last = now
		if entry.count >= maxLoginFailures {
			cap := maxLoginBlock
			// the setup code, shared by every address, is capped as an account is, so that
			// wrong codes cannot keep its owner out for a whole day
			if strings.HasPrefix(key, "user:") || key == setupCodeKey {
				cap = maxAccountBlock
			}
			entry.blockUntil = now.Add(block(entry.count, cap))
		}
	}
}

// evictOldest drops the entry that has been quiet the longest, to make room: one that blocks
// nothing first, so an attack from many addresses does not free the ones it got blocked.
func (l *loginLimiter) evictOldest() {
	now := time.Now()
	oldest := ""
	oldestBlocked := false
	for key, entry := range l.failures {
		blocked := entry.blockUntil.After(now)
		if oldest == "" || (oldestBlocked && !blocked) || (blocked == oldestBlocked && entry.last.Before(l.failures[oldest].last)) {
			oldest, oldestBlocked = key, blocked
		}
	}
	delete(l.failures, oldest)
}

func (l *loginLimiter) succeed(keys ...string) {
	l.mutex.Lock()
	defer l.mutex.Unlock()
	for _, key := range keys {
		delete(l.failures, key)
	}
}

var errTooManyLogins = errors.New("Too many failed logins. Try again in %v minutes.")
