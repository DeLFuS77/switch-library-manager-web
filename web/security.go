package web

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// sameOriginOnly rejects state changing requests sent by other web sites (CSRF): without it
// any page open in the browser could start a synchronization or reorganize the library.
// Requests without browser headers (curl, scripts) are allowed.
func sameOriginOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}

		if !isSameOrigin(r) {
			http.Error(w, "cross-site request rejected", http.StatusForbidden)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func isSameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return false
	}

	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host != r.Host {
			return false
		}
	}

	return true
}

// authFromEnv returns the credentials set with SLM_AUTH_USERNAME and SLM_AUTH_PASSWORD.
// Authentication is disabled when neither is set; setting only one is an error.
func authFromEnv() (username string, password string, enabled bool, err error) {
	username, password = os.Getenv("SLM_AUTH_USERNAME"), os.Getenv("SLM_AUTH_PASSWORD")
	if username == "" && password == "" {
		return "", "", false, nil
	}
	if username == "" || password == "" {
		return "", "", false, errors.New("both SLM_AUTH_USERNAME and SLM_AUTH_PASSWORD must be set to enable authentication")
	}
	return username, password, true, nil
}

// weakEnvPassword reports why the password of SLM_AUTH_PASSWORD is weak, or nil. A weak one
// still works, so nobody is locked out of the app after an update: the log and the pages of the
// administrators ask to change it.
func weakEnvPassword(username, password string) error {
	if username == "" || password == "" {
		return nil
	}
	return checkPassword(username, password)
}

// contentSecurityPolicy allows only the app's own scripts, styles and fonts. Images may
// also come from the Nintendo servers (covers and screenshots not cached yet).
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: https:; font-src 'self'; connect-src 'self'; worker-src 'self'; manifest-src 'self'; " +
	"frame-ancestors 'none'; base-uri 'self'; form-action 'self'; object-src 'none'"

// privatePages show the settings, the users or the activity: neither the browser nor a proxy
// keeps a copy of them, which another user of the computer could open later
var privatePages = map[string]bool{"/settings.html": true, "/users.html": true, "/account.html": true, "/activity.html": true, "/activity.csv": true, "/wizard": true}

// withSecurityHeaders adds headers that make the browser refuse foreign scripts, framing
// by other sites and content type guessing.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers := w.Header()
		if privatePages[r.URL.Path] {
			headers.Set("Cache-Control", "no-store")
		}
		headers.Set("Content-Security-Policy", contentSecurityPolicy)
		headers.Set("X-Content-Type-Options", "nosniff")
		headers.Set("X-Frame-Options", "DENY")
		headers.Set("Referrer-Policy", "same-origin")
		headers.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		headers.Set("Cross-Origin-Resource-Policy", "same-origin")
		// served over https (directly or through a proxy): browsers keep using https. Without
		// https the browser ignores the opener policy and says so in the console of every page
		if isHttps(r) {
			headers.Set("Strict-Transport-Security", "max-age=31536000")
			headers.Set("Cross-Origin-Opener-Policy", "same-origin")
		}
		next.ServeHTTP(w, r)
	})
}

const (
	// the largest request body: forms and lists of files; a backup has its own limit
	maxRequestBody = 8 << 20
	maxBackupBody  = 65 << 20
	// the login form only has a name and a password
	maxLoginBody = 64 << 10
)

// withBodyLimit refuses request bodies larger than the forms need, so nobody can fill the
// memory or the disk of the server by sending endless data, even without logging in.
func withBodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Body != nil {
			limit := int64(maxRequestBody)
			switch {
			case strings.HasPrefix(r.URL.Path, VAULT_PREFIX+"/"):
				// the save backups that JKSV uploads to the vault
				limit = maxSaveBody
			case netDumpUploadPath(r.URL.Path):
				// a game a console dumps to the library, whole or in pieces (NXDock sends 32 MiB):
				// only a console key gets to the upload, which stops at the free space of the disk
				next.ServeHTTP(w, r)
				return
			case netSaveUploadPath(r.URL.Path):
				// a save a console uploads as a ZIP
				limit = netSaveMaxSize
			case netModUploadPath(r.URL.Path):
				// a mod of a game, as a ZIP, with the form around it
				limit = netModMaxSize + 1<<20
			}
			switch r.URL.Path {
			case "/backup/restore":
				limit = maxBackupBody
			case "/uploads/chunk":
				// a piece of a game uploaded from the browser (see upload.go)
				limit = uploadChunkMax
			case "/login.html", "/recover/ask", "/recover/reset":
				limit = maxLoginBody
				if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
					http.Error(w, "unsupported form", http.StatusUnsupportedMediaType)
					return
				}
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// withHealthCheck answers /healthz without authentication, so container health checks
// work when a password is set. It reveals nothing but the fact that the app is running.
// The script of the starting screen is answered here too: a starting screen still open when
// the app is ready asks for it, and behind the login it would wait forever.
func withHealthCheck(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte("ok"))
	})
	mux.HandleFunc("/starting.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte(startingScript))
	})
	mux.HandleFunc("/closed.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Write([]byte(closedScript))
	})
	mux.Handle("/", next)
	return mux
}
