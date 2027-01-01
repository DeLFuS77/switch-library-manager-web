package web

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/dtrunk90/switch-library-manager-web/internal/tasklog"
)

func TestFromThisComputer(t *testing.T) {
	server := &net.TCPAddr{IP: net.ParseIP("192.168.1.20"), Port: 3000}
	for _, c := range []struct {
		remote, header string
		want           bool
	}{
		{"127.0.0.1:50000", "", true},
		{"[::1]:50000", "", true},
		{"192.168.1.20:50000", "", true},
		{"192.168.1.30:50000", "", false},
		{"169.254.85.84:7", "", false}, // a console on a USB cable
		{"8.8.8.8:50000", "", false},
		{"127.0.0.1:50000", "X-Forwarded-For", false},
		{"127.0.0.1:50000", "X-Forwarded-Host", false},
		{"", "", false},
	} {
		request := httptest.NewRequest(http.MethodPost, closePath, nil)
		request = request.WithContext(context.WithValue(request.Context(), http.LocalAddrContextKey, server))
		request.RemoteAddr = c.remote
		if c.header != "" {
			request.Header.Set(c.header, "127.0.0.1")
		}
		if got := fromThisComputer(request); got != c.want {
			t.Errorf("%s %s: %v", c.remote, c.header, got)
		}
	}
}

func TestCloseTheApp(t *testing.T) {
	web := newTestWeb(t)
	web.embedFS = os.DirFS("..")
	web.HandleClose()
	stopped := 0
	stop, answer, container := stopProgram, afterAnswer, inContainer
	stopProgram, afterAnswer, inContainer = func() { stopped++ }, func(then func()) { then() }, func() bool { return false }
	t.Cleanup(func() { stopProgram, afterAnswer, inContainer = stop, answer, container })
	ask := func(method string, remote string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, closePath, nil)
		request.RemoteAddr = remote
		recorder := httptest.NewRecorder()
		web.router.ServeHTTP(recorder, request)
		return recorder
	}
	const here, other = "127.0.0.1:50000", "192.168.1.30:50000"
	state := func() (state struct {
		Text string
		Cuts bool
	}) {
		response := ask(http.MethodGet, here)
		if err := json.Unmarshal(response.Body.Bytes(), &state); err != nil || response.Code != http.StatusOK {
			t.Fatalf("%d %v", response.Code, err)
		}
		return state
	}
	if idle := state(); idle.Cuts || strings.Contains(idle.Text, "running") {
		t.Fatalf("nothing runs: %+v", idle)
	}
	web.taskLog().Start(tasklog.TASK_COVERS, tasklog.TRIGGER_SCAN)
	if covers := state(); covers.Cuts || !strings.Contains(covers.Text, "1 task is running: it goes on") {
		t.Fatalf("the covers go on: %+v", covers)
	}
	web.taskLog().Start(tasklog.TASK_VERIFY, tasklog.TRIGGER_MANUAL)
	if check := state(); !check.Cuts || !strings.Contains(check.Text, "1 task is running and would be cut") {
		t.Fatalf("a check by hand is cut: %+v", check)
	}
	// without sign-in, only from the computer it runs on, and never while an update is installed
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if code := ask(method, other).Code; code != http.StatusForbidden {
			t.Errorf("%s from another computer: %d", method, code)
		}
	}
	installing.Store(true)
	code := ask(http.MethodPost, here).Code
	installing.Store(false)
	if code != http.StatusConflict || stopped != 0 {
		t.Fatalf("while an update is installed: %d", code)
	}
	inContainer = func() bool { return true }
	if code := ask(http.MethodPost, here).Code; code != http.StatusForbidden || stopped != 0 {
		t.Fatalf("a container: %d", code)
	}
	inContainer = func() bool { return false }
	page := ask(http.MethodPost, here)
	if page.Code != http.StatusOK || stopped != 1 || !web.stopping.Load() {
		t.Fatalf("closed: %d %d", page.Code, stopped)
	}
	body := page.Body.String()
	if !strings.Contains(body, "SLMW is closed") || !strings.Contains(body, "<svg") || strings.Contains(body, "/resources/") {
		t.Fatalf("a page whole in itself: %s", body)
	}
}
