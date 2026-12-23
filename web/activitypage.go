package web

import (
	"encoding/csv"
	"github.com/dtrunk90/switch-library-manager-web/internal/activity"
	"github.com/dtrunk90/switch-library-manager-web/internal/i18n"
	"net/http"
	"sort"
	"strconv"
	"time"
)

// ActivityPageData is the activity page: the actions, and the users and kinds to filter by.
type ActivityPageData struct {
	GlobalPageData
	Activity []ActivityRow
	Users    []string
	Actions  []ActivityActionName
	// failed and blocked sign-ins in the log, for the quick filter
	FailedSignIns int
}

// ActivityRow is an action of the log as the page shows it: the icon of its kind, failed
// sign-ins marked, and the day it happened before the first action of each day.
type ActivityRow struct {
	activity.Entry
	Icon   string
	Failed bool
	Day    string
}

// activityIcons are the icons of the kinds of actions; the others have a dot
var activityIcons = map[string]string{
	activity.ACTION_SETTINGS: "bi-gear", activity.ACTION_PORTAL_SETTINGS: "bi-gear",
	activity.ACTION_ORGANIZE: "bi-folder-symlink", activity.ACTION_UNDO_ORGANIZE: "bi-arrow-counterclockwise",
	activity.ACTION_SPACE: "bi-trash3", activity.ACTION_LEFTOVERS: "bi-trash3",
	activity.ACTION_COMPRESS: "bi-file-zip", activity.ACTION_DECOMPRESS: "bi-box-arrow-up",
	activity.ACTION_RESTORE:  "bi-life-preserver",
	activity.ACTION_USER_NEW: "bi-person-plus", activity.ACTION_USER_ROLE: "bi-person-gear", activity.ACTION_USER_PASS: "bi-key",
	activity.ACTION_USER_DEL: "bi-person-dash", activity.ACTION_USER_EMAIL: "bi-envelope", activity.ACTION_OIDC_UNLINK: "bi-link-45deg",
	activity.ACTION_UPLOAD: "bi-cloud-upload", activity.ACTION_MOD_UPLOAD: "bi-cloud-upload", activity.ACTION_MOD_DELETE: "bi-trash3",
	activity.ACTION_SYNC: "bi-arrow-repeat", activity.ACTION_VERIFY: "bi-shield-check",
	activity.ACTION_LOGIN_OK: "bi-box-arrow-in-right", activity.ACTION_PORTAL_PROXY: "bi-door-open", activity.ACTION_PORTAL_CF: "bi-door-open",
	activity.ACTION_PORTAL_OIDC: "bi-door-open", activity.ACTION_KEY_USE: "bi-box-arrow-in-right",
	activity.ACTION_LOGIN_FAIL: "bi-shield-exclamation", activity.ACTION_LOGIN_LOCK: "bi-shield-lock",
	activity.ACTION_KEY_NEW: "bi-key", activity.ACTION_KEY_DEL: "bi-key",
	activity.ACTION_NET_INSTALL: "bi-router", activity.ACTION_NET_PUSH: "bi-send", activity.ACTION_NET_PUSH_YES: "bi-check2-circle",
	activity.ACTION_NET_PUSH_NO: "bi-x-circle", activity.ACTION_NET_REPORT: "bi-file-earmark-text",
	activity.ACTION_NET_REMOVE: "bi-trash3", activity.ACTION_NET_REMOVE_YES: "bi-check2-circle", activity.ACTION_NET_REMOVE_NO: "bi-x-circle",
	activity.ACTION_NET_REMOVE_FAIL: "bi-exclamation-triangle", activity.ACTION_SAVES_CONFLICT: "bi-exclamation-triangle",
	activity.ACTION_SAVES_CHOICE: "bi-save", activity.ACTION_NX2FLOW: "bi-send",
	activity.ACTION_NET_VERIFY: "bi-shield-check", activity.ACTION_NET_REPAIR: "bi-wrench", activity.ACTION_NET_PREPARE: "bi-arrow-left-right",
	activity.ACTION_NET_ASK: "bi-hand-index-thumb", activity.ACTION_NET_ASK_NO: "bi-x-circle",
}

// failedSignIn tells the sign-ins that failed or were blocked, shown in orange
func failedSignIn(action string) bool {
	return action == activity.ACTION_LOGIN_FAIL || action == activity.ACTION_LOGIN_LOCK
}

// activityRows are the actions of the log, newest first, each day under its heading: Today,
// Yesterday or the date, in the language of the page.
func activityRows(lang string, entries []activity.Entry, now time.Time) []ActivityRow {
	rows := make([]ActivityRow, 0, len(entries))
	today := now.Format("2006-01-02")
	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")
	last := ""
	for _, entry := range entries {
		row := ActivityRow{Entry: entry, Icon: activityIcons[entry.Action], Failed: failedSignIn(entry.Action)}
		if row.Icon == "" {
			row.Icon = "bi-dot"
		}
		local := entry.Time.In(now.Location())
		if day := local.Format("2006-01-02"); day != last {
			last = day
			switch day {
			case today:
				row.Day = i18n.Translate(lang, "Today")
			case yesterday:
				row.Day = i18n.Translate(lang, "Yesterday")
			default:
				row.Day = i18n.FormatDate(lang, local)
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// ActivityActionName is a kind of action with its name, for the filter.
type ActivityActionName struct {
	Value string
	Name  string
}

// activityActionNames are the kinds of actions with their names, to translate, for the filter.
func activityActionNames(lang string) []ActivityActionName {
	names := make([]ActivityActionName, 0, len(activity.Actions))
	for _, action := range activity.Actions {
		names = append(names, ActivityActionName{Value: action, Name: i18n.Translate(lang, action)})
	}
	sort.Slice(names, func(i, j int) bool { return names[i].Name < names[j].Name })
	return names
}

// activityUsers are the names seen in the log, for the filter.
func activityUsers(entries []activity.Entry) []string {
	seen := map[string]bool{}
	users := []string{}
	for _, entry := range entries {
		if entry.User != "" && !seen[entry.User] {
			seen[entry.User] = true
			users = append(users, entry.User)
		}
	}
	sort.Strings(users)
	return users
}

func (web *Web) HandleActivity() {
	templates := web.mustParseTemplates(web.embedFS, "resources/layout.html", "resources/pages/activity.html")

	web.router.HandleFunc("/activity.html", func(w http.ResponseWriter, r *http.Request) {
		lang := web.requestLanguage(r)
		entries := web.activities().List()
		failed := 0
		for _, entry := range entries {
			if failedSignIn(entry.Action) {
				failed++
			}
		}
		web.render(w, r, templates, ActivityPageData{
			GlobalPageData: web.globalPageData("activity"),
			Activity:       activityRows(lang, translateActivity(lang, entries), time.Now()),
			Users:          activityUsers(entries),
			Actions:        activityActionNames(lang),
			FailedSignIns:  failed,
		})
	}).Methods("GET")

	// the whole log as a spreadsheet; the detail stays in English, like the stored log. The names
	// tried at the login page and the values of the forms are never read as formulas
	web.router.HandleFunc("/activity.csv", func(w http.ResponseWriter, r *http.Request) {
		lang := web.requestLanguage(r)
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote("activity.csv"))
		writer := csv.NewWriter(w)
		writer.Write([]string{"time", "user", "action", "detail", "ip"})
		for _, entry := range translateActivity(lang, web.activities().List()) {
			writer.Write([]string{entry.Time.Format("2006-01-02 15:04:05"), csvSafe(entry.User), i18n.Translate(lang, entry.Action), csvSafe(entry.Detail), csvSafe(entry.IP)})
		}
		writer.Flush()
	}).Methods("GET")
}
