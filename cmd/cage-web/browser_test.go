package main

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
	"github.com/gorilla/websocket"
)

type browserFixture struct {
	*terminalFixture
	rfb     *httptest.Server
	input   chan string
	actions chan workbench.WebBrowserAction
}

func newBrowserFixture(t *testing.T) *browserFixture {
	t.Helper()
	fixture := &browserFixture{
		terminalFixture: newTerminalFixture(t), input: make(chan string, 3),
		actions: make(chan workbench.WebBrowserAction, 3),
	}
	fixture.rfb = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up := websocket.Upgrader{}
		socket, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer socket.Close()
		_ = socket.WriteMessage(websocket.BinaryMessage, []byte("RFB 003.008\n"))
		for {
			kind, data, err := socket.ReadMessage()
			if err != nil {
				return
			}
			if kind == websocket.BinaryMessage {
				fixture.input <- string(data)
			}
		}
	}))
	t.Cleanup(fixture.rfb.Close)
	return fixture
}

func (f *browserFixture) OpenBrowserDisplay(ctx context.Context) (*websocket.Conn, error) {
	ws, _, err := websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(f.rfb.URL, "http"), nil)
	return ws, err
}
func (f *browserFixture) BrowserTabs(context.Context) (workbench.WebBrowserState, error) {
	return workbench.WebBrowserState{Active: "tab", Tabs: []workbench.WebBrowserTab{{ID: "tab", Title: "Existing tab"}}}, nil
}
func (f *browserFixture) BrowserEvents(ctx context.Context, emit func(*workbench.WebBrowserState) error) error {
	state, _ := f.BrowserTabs(ctx)
	if err := emit(&state); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}
func (f *browserFixture) BrowserAction(_ context.Context, action workbench.WebBrowserAction) (workbench.WebBrowserReply, error) {
	f.actions <- action
	return workbench.WebBrowserReply{}, nil
}
func (f *browserFixture) BrowserCredentials(context.Context) (workbench.WebBrowserCredentials, error) {
	return workbench.WebBrowserCredentials{Password: "fixture-only"}, nil
}

func browserRequest(t *testing.T, f webFixture, client *http.Client, method, path, body, csrf, view string, want int) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, f.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", f.URL)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Cage-Web-CSRF", csrf)
	req.Header.Set("X-Cage-Browser-View", view)
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { response.Body.Close() })
	if response.StatusCode != want {
		t.Fatalf("%s %s: got %d want %d", method, path, response.StatusCode, want)
	}
	return response
}

func TestWebBrowserDisplayOwnerAndEvents(t *testing.T) {
	backend := newBrowserFixture(t)
	f := webFixture{startWebBackend(t, time.Hour, backend), backend.terminalFixture}
	first, second := f.client(t), f.client(t)
	const display = "/api/browser/display"
	const credentials = "/api/browser/display-credentials"
	const action = "/api/browser/action"
	one, two := strings.Repeat("a", 32), strings.Repeat("b", 32)
	f.call(t, first, "GET", "/api/browser/tabs", "", "", "", 401)
	f.socket(t, first, display+"?view="+one, f.URL, 401)
	csrfOne, csrfTwo := f.login(t, first), f.login(t, second)
	f.socket(t, first, display+"?view="+one, "https://unrelated.example", 403)
	browserRequest(t, f, first, "GET", credentials, "", "", one, 409)

	eventResponse := browserRequest(t, f, second, "GET", "/api/browser/events", "", "", "", 200)
	if eventResponse.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatal("SSE buffering enabled")
	}
	line, err := bufio.NewReader(eventResponse.Body).ReadString('\n')
	if err != nil || !strings.Contains(line, "Existing tab") {
		t.Fatal("missing initial tabs event", err)
	}
	eventResponse.Body.Close()

	socket := f.socket(t, first, display+"?view="+one, f.URL, 101)
	readFrame(t, socket, websocket.BinaryMessage, "RFB")
	response := browserRequest(t, f, first, "GET", credentials, "", "", one, 200)
	if response.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("credentials may be cached")
	}
	browserRequest(t, f, second, "GET", credentials, "", "", one, 409)
	browserRequest(t, f, first, "POST", action, `{"action":"new"}`, "", one, 403)
	browserRequest(t, f, first, "POST", action, `{"action":"new"}`, csrfOne, two, 409)
	browserRequest(t, f, second, "POST", action, `{"action":"new"}`, csrfTwo, one, 409)
	browserRequest(t, f, first, "POST", action, `{"action":"new"}`, csrfOne, one, 200)
	if err := socket.WriteMessage(websocket.BinaryMessage, []byte("pointer")); err != nil {
		t.Fatal(err)
	}
	select {
	case value := <-backend.input:
		if value != "pointer" {
			t.Fatal("incorrect RFB input", value)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("RFB input never reached current display")
	}

	blocked := f.socket(t, second, display+"?view="+two, f.URL, 101)
	readClose(t, blocked, closeOccupied)
	next := f.socket(t, second, fmt.Sprintf("%s?view=%s&takeover=1", display, two), f.URL, 101)
	readClose(t, socket, closeOccupied)
	readFrame(t, next, websocket.BinaryMessage, "RFB")
	browserRequest(t, f, first, "POST", action, `{"action":"new"}`, csrfOne, one, 409)
	browserRequest(t, f, second, "POST", action, `{"action":"activate","id":"tab"}`, csrfTwo, two, 200)
	f.call(t, second, "POST", "/api/logout", `{}`, f.URL, csrfTwo, 204)
	readClose(t, next, closeUnauthorized)
	browserRequest(t, f, second, "GET", credentials, "", "", two, 401)
}
