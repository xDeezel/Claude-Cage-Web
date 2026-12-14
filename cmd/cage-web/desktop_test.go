package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
	"github.com/gorilla/websocket"
)

type desktopFixture struct {
	*browserFixture
	modes chan bool
}

func (f *desktopFixture) OpenDesktopDisplay(ctx context.Context, control bool) (*websocket.Conn, error) {
	f.modes <- control
	return f.OpenBrowserDisplay(ctx)
}
func (f *desktopFixture) LaunchDesktopApp(context.Context, workbench.WebDesktopLaunch) error {
	return nil
}
func (f *desktopFixture) DesktopFile(_ context.Context, method, project, name string, body io.Reader, _ int64) (*http.Response, error) {
	if project != strings.Repeat("a", 64) || name != "проект.txt" {
		return nil, workbench.WebOperationError(http.StatusForbidden)
	}
	if method == http.MethodPost {
		data, err := io.ReadAll(body)
		if err != nil || string(data) != "test data" {
			return nil, fmt.Errorf("unexpected upload")
		}
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	}
	return &http.Response{StatusCode: 200, ContentLength: 9, Body: io.NopCloser(strings.NewReader("test data"))}, nil
}

func TestWebDesktopOwnerObserverAndRevoke(t *testing.T) {
	b := &desktopFixture{newBrowserFixture(t), make(chan bool, 4)}
	f := webFixture{startWebBackend(t, time.Hour, b), b.terminalFixture}
	first, second := f.client(t), f.client(t)
	const route = "/api/desktop/display"
	const launch = "/api/desktop/launch"
	one, two := strings.Repeat("a", 32), strings.Repeat("b", 32)
	f.socket(t, first, route+"?mode=view", f.URL, 401)
	csrfOne, csrfTwo := f.login(t, first), f.login(t, second)
	f.socket(t, first, route+"?mode=view", "https://unrelated.example", 403)
	socket := f.socket(t, first, route+"?mode=control&view="+one, f.URL, 101)
	readFrame(t, socket, websocket.BinaryMessage, "RFB")
	if !<-b.modes {
		t.Fatal("controller had observer upstream")
	}
	observer := f.socket(t, second, route+"?mode=view&takeover=1", f.URL, 101)
	readFrame(t, observer, websocket.BinaryMessage, "RFB")
	if <-b.modes {
		t.Fatal("observer was granted control credentials")
	}
	browserRequest(t, f, second, "POST", launch, `{"app":"shell"}`, csrfTwo, one, 409)
	browserRequest(t, f, first, "POST", launch, `{"app":"shell"}`, "", one, 403)
	browserRequest(t, f, first, "POST", launch, `{"app":"shell"}`, csrfOne, one, 204)
	blocked := f.socket(t, second, "/api/browser/display?view="+two, f.URL, 101)
	readClose(t, blocked, closeOccupied)

	next := f.socket(t, second, route+"?mode=control&view="+two+"&takeover=1", f.URL, 101)
	readClose(t, socket, closeOccupied)
	readFrame(t, next, websocket.BinaryMessage, "RFB")
	if !<-b.modes {
		t.Fatal("takeover did not gain control")
	}
	browserRequest(t, f, first, "POST", launch, `{"app":"shell"}`, csrfOne, one, 409)
	browserRequest(t, f, second, "POST", launch, `{"app":"shell"}`, csrfTwo, two, 204)
	f.call(t, second, "POST", "/api/logout", `{}`, f.URL, csrfTwo, 204)
	readClose(t, observer, closeUnauthorized)
	readClose(t, next, closeUnauthorized)
}

func TestWebDesktopFileTransfer(t *testing.T) {
	b := &desktopFixture{newBrowserFixture(t), make(chan bool, 1)}
	f := webFixture{startWebBackend(t, time.Hour, b), b.terminalFixture}
	client := f.client(t)
	path := "/api/desktop/files/" + strings.Repeat("a", 64) + "?name=%D0%BF%D1%80%D0%BE%D0%B5%D0%BA%D1%82.txt"
	f.call(t, client, "GET", path, "", "", "", 401)
	csrf := f.login(t, client)
	check := func(method, url, token string, want int) {
		t.Helper()
		req, err := http.NewRequest(method, f.URL+url, strings.NewReader("test data"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", f.URL)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("X-Cage-Web-CSRF", token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("got %d want %d", resp.StatusCode, want)
		}
		if want == 200 {
			data, _ := io.ReadAll(resp.Body)
			if string(data) != "test data" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
				t.Fatal("download did not preserve bytes and disposition")
			}
		}
	}
	check("POST", path, "", 403)
	check("POST", path, csrf, 204)
	check("GET", path, "", 200)
	check("GET", strings.Replace(path, strings.Repeat("a", 64), strings.Repeat("b", 64), 1), "", 403)
}
