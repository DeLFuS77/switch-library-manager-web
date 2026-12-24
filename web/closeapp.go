package web

import (
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"strings"

	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
)

// Closing the app from its menu (#266): where it runs as a program without a window of its own,
// ending it meant looking for it in the list of processes. What the tasks did and have left is
// saved first, as when the system shuts down (see Stop). A container is stopped by Docker, which
// would start it again.

const closePath = "/close"

// fromThisComputer tells a request sent by a browser of the computer the app runs on, and not
// through a proxy, which would make every request look like one.
func fromThisComputer(r *http.Request) bool {
	if len(forwardedAddresses(r)) > 0 || r.Header.Get("X-Forwarded-Host") != "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	client := net.ParseIP(host)
	if client == nil {
		return false
	}
	// by the address of its own network card, the client has the one of the server
	if local, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr); ok && local.IP.Equal(client) {
		return true
	}
	return client.IsLoopback()
}

// inContainer is runningInContainer; a variable for the tests.
var inContainer = runningInContainer

// canClose tells whether who sent the request may close the app: an administrator, and without
// sign-in only from the computer it runs on, as everybody on the network is one then.
func (web *Web) canClose(r *http.Request) bool {
	if inContainer() || isDemoMode() || !isAdminRequest(r) {
		return false
	}
	return (web.auth != nil && web.auth.Enabled()) || fromThisComputer(r)
}

// closingText tells what closing the app does, and whether some work would be cut.
func (web *Web) closingText(lang string) (text string, cuts bool) {
	goOn, cut := 0, web.netSends.count()
	for _, task := range web.taskLog().Snapshot() {
		switch {
		case task.Status != tasklog.TASK_RUNNING:
		case task.GoesOnByItself():
			goOn++
		default:
			cut++
		}
	}
	if web.uploads.writing() {
		cut++
	}
	lines := []string{}
	count := func(n int, one string, more string) {
		if n == 1 {
			lines = append(lines, i18n.Translate(lang, one))
		} else if n > 1 {
			lines = append(lines, i18n.Translatef(lang, more, n))
		}
	}
	count(cut, "1 task is running and would be cut: it has to be started again.", "%v tasks are running and would be cut: they have to be started again.")
	count(goOn, "1 task is running: it goes on once SLMW is opened again.", "%v tasks are running: they go on once SLMW is opened again.")
	lines = append(lines, i18n.Translate(lang, "To use it again, open it on the computer it runs on."))
	return strings.Join(lines, " "), cut > 0
}

func (web *Web) HandleClose() {
	refuse := func(w http.ResponseWriter, r *http.Request) bool {
		lang := web.requestLanguage(r)
		switch {
		case !web.canClose(r):
			writeGlobalError(w, http.StatusForbidden, lang, "SLMW is closed by an administrator, or from the computer it runs on.")
		case installing.Load():
			writeGlobalError(w, http.StatusConflict, lang, errUpdateInstalling.Error())
		default:
			return false
		}
		return true
	}
	// what closing it now would do, for the dialog
	web.router.HandleFunc(closePath, func(w http.ResponseWriter, r *http.Request) {
		if refuse(w, r) {
			return
		}
		text, cuts := web.closingText(web.requestLanguage(r))
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"text": text, "cuts": cuts})
	}).Methods(http.MethodGet)
	// the answer is the page that stays in the browser, whole in itself: nothing answers after it
	web.router.HandleFunc(closePath, func(w http.ResponseWriter, r *http.Request) {
		if refuse(w, r) {
			return
		}
		lang := web.requestLanguage(r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := closedPage.Execute(w, map[string]any{
			"Lang":  lang,
			"Title": i18n.Translate(lang, "SLMW is closed"),
			"Text":  i18n.Translate(lang, "Open it again on the computer it runs on: this page goes back to it by itself."),
			"Icon":  web.closedIcon(),
		}); err != nil {
			web.sugarLogger.Errorf("executing template failed: %v", err)
		}
		web.sugarLogger.Info("[SLM closed from its menu]")
		afterAnswer(func() {
			web.closeServer()
			web.Stop()
			stopProgram()
		})
	}).Methods(http.MethodPost)
}

// closedIcon is the mark of the app inside the page, which cannot ask for it any more.
func (web *Web) closedIcon() template.HTML {
	if web.embedFS == nil {
		return ""
	}
	icon, err := fs.ReadFile(web.embedFS, "resources/static/icon.svg")
	if err != nil {
		return ""
	}
	// a file of the app itself
	return template.HTML(icon)
}

var closedPage = template.Must(template.New("closed").Parse(`<!doctype html>
<html lang="{{.Lang}}" data-theme="dark">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="dark light">
<title>{{.Title}} - Switch Library Manager</title>
<script src="/closed.js"></script>
` + standaloneStyle + `
<style>
.brand-mark svg { width: 1.35rem; height: 1.35rem; }
.power { display: grid; place-items: center; width: 4.6rem; height: 4.6rem; margin: 0 auto 1.3rem; border-radius: 50%; border: .32rem solid var(--track); color: var(--muted); }
.power svg { width: 1.9rem; height: 1.9rem; }
.lead { margin-bottom: .4rem; }
@media (prefers-reduced-motion: no-preference) {
	.card { animation: settle .5s cubic-bezier(.2, .7, .2, 1) both; }
	.power { animation: dim 1.1s ease-out both; }
	@keyframes settle { from { opacity: 0; transform: translateY(.6rem); } }
	@keyframes dim { from { color: var(--fg); border-color: var(--cyan); } }
}
</style>
</head>
<body>
<main class="card" role="status">
	<div class="brand"><span class="brand-mark" aria-hidden="true">{{.Icon}}</span>Switch Library Manager</div>
	<div class="power" aria-hidden="true"><svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"><path d="M8 1.5v6M4.4 3.6a5.5 5.5 0 1 0 7.2 0"/></svg></div>
	<h1>{{.Title}}</h1>
	<p class="lead">{{.Text}}</p>
</main>
</body>
</html>
`))

// closedScript shows the theme of the app and, once the app stopped answering, waits for it to
// answer again to go back to it.
const closedScript = `(function () {
	` + standaloneTheme + `
	var gone = false;
	function check() {
		fetch('/healthz', { cache: 'no-store' }).then(function (response) {
			if (gone && response.ok) {
				window.location.replace('/');
				return;
			}
			setTimeout(check, 1000);
		}).catch(function () {
			gone = true;
			setTimeout(check, 3000);
		});
	}
	setTimeout(check, 1000);
})();
`
