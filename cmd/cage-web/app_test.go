package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
	"github.com/gorilla/websocket"
)

const testKey = "abababababababababababababababababababababababababababababababab"
const testProject = "1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef"
const testTerminal = "0123456789abcdef"

type terminalFixture struct {
	mu      sync.Mutex
	active  bool
	starts  int
	history []byte
	resized chan [2]uint16
	server  *httptest.Server
}

func newTerminalFixture(t *testing.T) *terminalFixture {
	t.Helper()
	f := &terminalFixture{resized: make(chan [2]uint16, 1)}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	return f
}

func (f *terminalFixture) Dashboard(context.Context) (workbench.WebDashboard, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	terminals := []workbench.WebTerminal{}
	if f.active {
		terminals = []workbench.WebTerminal{{ID: testTerminal, Project: testProject, Kind: "claude"}}
	}
	return workbench.WebDashboard{
		Status:   workbench.WebStatus{AccountExists: true, Running: true},
		Projects: []workbench.WebProject{{ID: testProject, Name: "demo"}}, Terminals: terminals,
	}, nil
}

func (f *terminalFixture) CreateTerminal(_ context.Context, project, kind string) (workbench.WebTerminal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if project != testProject {
		return workbench.WebTerminal{}, workbench.WebOperationError(http.StatusForbidden)
	}
	f.active = true
	f.starts++
	f.history = []byte("ready\r\n")
	return workbench.WebTerminal{ID: testTerminal, Project: project, Kind: kind}, nil
}

func (f *terminalFixture) CloseTerminal(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id != testTerminal {
		return workbench.WebOperationError(http.StatusNotFound)
	}
	f.active = false
	return nil
}

func (f *terminalFixture) OpenTerminal(ctx context.Context, id string, cursor workbench.WebReplayCursor) (*websocket.Conn, error) {
	f.mu.Lock()
	active := f.active && id == testTerminal
	f.mu.Unlock()
	if !active {
		return nil, workbench.WebOperationError(http.StatusNotFound)
	}
	dialer := websocket.Dialer{HandshakeTimeout: time.Second}
	ws, _, err := dialer.DialContext(ctx, "ws"+strings.TrimPrefix(f.server.URL, "http")+"?after="+cursor.After, nil)
	return ws, err
}

func (f *terminalFixture) serve(w http.ResponseWriter, r *http.Request) {
	up := websocket.Upgrader{}
	ws, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	f.mu.Lock()
	history := bytes.Clone(f.history)
	f.mu.Unlock()
	after := 0
	if r.URL.Query().Get("after") == "7" {
		after = 7
	}
	_ = ws.WriteJSON(map[string]any{"type": "replay", "start": after, "end": len(history),
		"generation": strings.Repeat("a", 64), "lease": strings.Repeat("b", 64)})
	if after < len(history) {
		_ = ws.WriteMessage(websocket.BinaryMessage, history[after:])
	}
	for {
		var frame struct {
			Type string
			Data string
			Cols uint16
			Rows uint16
		}
		if err := ws.ReadJSON(&frame); err != nil {
			return
		}
		switch frame.Type {
		case "input":
			f.mu.Lock()
			f.history = append(f.history, frame.Data...)
			f.mu.Unlock()
			if ws.WriteMessage(websocket.BinaryMessage, []byte(frame.Data)) != nil {
				return
			}
		case "resize":
			select {
			case f.resized <- [2]uint16{frame.Cols, frame.Rows}:
			default:
			}
		case "pause":
			return
		}
	}
}

type webFixture struct {
	*httptest.Server
	*terminalFixture
}

func startWebTest(t *testing.T, ttl time.Duration) webFixture {
	t.Helper()
	terminal := newTerminalFixture(t)
	return webFixture{startWebBackend(t, ttl, terminal), terminal}
}

func startWebBackend(t *testing.T, ttl time.Duration, backend backend) *httptest.Server {
	t.Helper()
	files := fstest.MapFS{
		"web-app.html":   {Data: []byte("app")},
		"web-login.html": {Data: []byte("login")},
	}
	server := httptest.NewUnstartedServer(nil)
	address := server.Listener.Addr().String()
	server.Config = newWebServer(address, webHandler(address, testKey, ttl, backend, files))
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func (f webFixture) client(t *testing.T) *http.Client {
	t.Helper()
	client := *f.Server.Client()
	client.Timeout = 5 * time.Second
	client.Jar, _ = cookiejar.New(nil)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

func (f webFixture) call(t *testing.T, client *http.Client, method, path, body, origin, csrf string, want int) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, f.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", origin)
	req.Header.Set("X-Cage-Web-CSRF", csrf)
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != want {
		t.Fatalf("%s %s: %d want %d, response %s, error %v", method, path, response.StatusCode, want, data, err)
	}
	return response, data
}

func (f webFixture) login(t *testing.T, client *http.Client) string {
	t.Helper()
	response, _ := f.call(t, client, "POST", "/api/login", `{"key":"`+testKey+`"}`, f.URL, "", 204)
	cookies := response.Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookie || !cookies[0].HttpOnly ||
		!cookies[0].Secure || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" || cookies[0].Domain != "" {
		t.Fatal("session cookie flags missing")
	}
	_, data := f.call(t, client, "GET", "/api/session", "", "", "", 200)
	var session struct{ CSRF string }
	if err := json.Unmarshal(data, &session); err != nil || !validHex(session.CSRF, 64) {
		t.Fatal("missing CSRF token", err)
	}
	return session.CSRF
}

func (f webFixture) socket(t *testing.T, client *http.Client, path, origin string, want int) *websocket.Conn {
	t.Helper()
	headers := http.Header{"Origin": {origin}}
	for _, cookie := range client.Jar.Cookies(mustRequest(t, f.URL).URL) {
		headers.Add("Cookie", cookie.String())
	}
	transport := f.Server.Client().Transport.(*http.Transport)
	dialer := websocket.Dialer{TLSClientConfig: transport.TLSClientConfig, HandshakeTimeout: 4 * time.Second}
	ws, response, err := dialer.Dial("wss"+strings.TrimPrefix(f.URL, "https")+path, headers)
	if response == nil || response.StatusCode != want {
		t.Fatalf("socket status: response=%v err=%v, want %d", response, err, want)
	}
	if ws != nil {
		t.Cleanup(func() { _ = ws.Close() })
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	} else {
		response.Body.Close()
	}
	return ws
}

func mustRequest(t *testing.T, address string) *http.Request {
	t.Helper()
	req, err := http.NewRequest("GET", address, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestWebLoginOriginCSRFAndRateLimit(t *testing.T) {
	f := startWebTest(t, time.Hour)
	client := f.client(t)
	f.call(t, client, "GET", "/", "", "", "", 303)
	f.call(t, client, "GET", "/login", "", "", "", 200)
	f.call(t, client, "GET", "/api/dashboard", "", "", "", 401)
	f.call(t, client, "POST", "/api/login", `{"key":"bad"}`, "https://other.invalid", "", 403)
	f.call(t, client, "POST", "/api/login", `{"key":"bad"}`, f.URL, "", 401)
	csrf := f.login(t, client)
	f.call(t, client, "POST", "/api/terminals", "{}", f.URL, "", 403)
	f.call(t, client, "POST", "/api/logout", "{}", "https://other.invalid", csrf, 403)
	f.call(t, client, "GET", "/api/config", "", "", "", 404)

	for range 4 {
		f.call(t, client, "POST", "/api/login", `{"key":"bad"}`, f.URL, "", 401)
	}
	f.call(t, client, "POST", "/api/login", `{"key":"bad"}`, f.URL, "", 429)

	for _, address := range []string{"http://cage.test/", "https://other.test/"} {
		response := httptest.NewRecorder()
		webHandler("cage.test", testKey, time.Hour, f.terminalFixture, fstest.MapFS{}).
			ServeHTTP(response, httptest.NewRequest("GET", address, nil))
		if response.Code != 403 {
			t.Fatalf("invalid TLS or host: %d", response.Code)
		}
	}
}

func readFrame(t *testing.T, ws *websocket.Conn, kind int, want string) {
	t.Helper()
	actual, data, err := ws.ReadMessage()
	if err != nil || actual != kind || !strings.Contains(string(data), want) {
		t.Fatalf("frame: %d %q %v, want %d %q", actual, data, err, kind, want)
	}
}

func readClose(t *testing.T, ws *websocket.Conn, code int) {
	t.Helper()
	_, _, err := ws.ReadMessage()
	var closed *websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != code {
		t.Fatalf("close: %v, want %d", err, code)
	}
}

func writeFrame(t *testing.T, ws *websocket.Conn, data any) {
	t.Helper()
	if err := ws.WriteJSON(data); err != nil {
		t.Fatal(err)
	}
}

func TestWebTerminalLifecycle(t *testing.T) {
	f := startWebTest(t, time.Hour)
	first, second := f.client(t), f.client(t)
	path := "/api/terminals/" + testTerminal + "/stream"
	f.socket(t, first, path, f.URL, 401)
	csrf := f.login(t, first)
	secondCSRF := f.login(t, second)
	f.socket(t, first, path, "https://other.invalid", 403)
	f.call(t, first, "POST", "/api/terminals", `{"project":"/etc","kind":"claude"}`, f.URL, csrf, 400)
	f.call(t, first, "POST", "/api/terminals", `{"project":"`+strings.Repeat("0", 64)+`","kind":"claude"}`, f.URL, csrf, 403)
	f.call(t, first, "POST", "/api/terminals", `{"project":"`+testProject+`","kind":"claude"}`, f.URL, csrf, 201)
	_, data := f.call(t, second, "GET", "/api/dashboard", "", "", "", 200)
	if !bytes.Contains(data, []byte(testTerminal)) {
		t.Fatal("terminal not visible to authenticated device")
	}

	one := f.socket(t, first, path, f.URL, 101)
	readFrame(t, one, websocket.TextMessage, `"type":"replay"`)
	readFrame(t, one, websocket.BinaryMessage, "ready")
	writeFrame(t, one, map[string]string{"type": "caught-up"})
	writeFrame(t, one, map[string]string{"type": "input", "data": "hello"})
	readFrame(t, one, websocket.BinaryMessage, "hello")
	writeFrame(t, one, map[string]any{"type": "resize", "cols": 90, "rows": 24})
	select {
	case size := <-f.resized:
		if size != [2]uint16{90, 24} {
			t.Fatal("incorrect resize", size)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("resize missing")
	}

	blocked := f.socket(t, second, path, f.URL, 101)
	readClose(t, blocked, closeOccupied)
	two := f.socket(t, second, path+"?takeover=1", f.URL, 101)
	readClose(t, one, closeOccupied)
	readFrame(t, two, websocket.TextMessage, `"type":"replay"`)
	readFrame(t, two, websocket.BinaryMessage, "hello")
	writeFrame(t, two, map[string]any{"type": "pause", "position": 7})
	readClose(t, two, websocket.CloseNormalClosure)

	replay := path + "?after=7&generation=" + strings.Repeat("a", 64) + "&lease=" + strings.Repeat("b", 64)
	three := f.socket(t, first, replay, f.URL, 101)
	readFrame(t, three, websocket.TextMessage, `"start":7`)
	readFrame(t, three, websocket.BinaryMessage, "hello")
	_ = three.Close()

	f.call(t, second, "GET", "/api/dashboard", "", "", "", 200)
	f.mu.Lock()
	active, starts := f.active, f.starts
	f.mu.Unlock()
	if !active || starts != 1 {
		t.Fatal("disconnect ended or duplicated the terminal")
	}
	f.call(t, second, "DELETE", "/api/terminals/"+testTerminal, "", f.URL, secondCSRF, 204)
	_, data = f.call(t, first, "GET", "/api/dashboard", "", "", "", 200)
	if bytes.Contains(data, []byte(testTerminal)) {
		t.Fatal("explicit close left terminal running")
	}
}

func TestWebRevocationAndExpiryCloseSockets(t *testing.T) {
	for _, expiry := range []bool{false, true} {
		name, ttl := "revoke", time.Hour
		if expiry {
			name, ttl = "expiry", 750*time.Millisecond
		}
		t.Run(name, func(t *testing.T) {
			f := startWebTest(t, ttl)
			first, second := f.client(t), f.client(t)
			f.login(t, second)
			csrf := f.login(t, first)
			f.call(t, first, "POST", "/api/terminals", `{"project":"`+testProject+`","kind":"shell"}`, f.URL, csrf, 201)
			ws := f.socket(t, first, "/api/terminals/"+testTerminal+"/stream", f.URL, 101)
			readFrame(t, ws, websocket.TextMessage, "replay")
			readFrame(t, ws, websocket.BinaryMessage, "ready")
			if !expiry {
				f.call(t, first, "POST", "/api/logout", `{"all":true}`, f.URL, csrf, 204)
			}
			readClose(t, ws, closeUnauthorized)
			f.call(t, first, "GET", "/api/session", "", "", "", 401)
			f.call(t, second, "GET", "/api/session", "", "", "", 401)
			f.mu.Lock()
			active := f.active
			f.mu.Unlock()
			if !active {
				t.Fatal("web session shutdown terminated PTY")
			}
		})
	}
}

func TestWebRevokedCookieAndOldCSRFStayInvalid(t *testing.T) {
	f := startWebTest(t, time.Hour)
	owner, other := f.client(t), f.client(t)
	oldCSRF := f.login(t, owner)
	f.login(t, other)
	address := mustRequest(t, f.URL).URL
	savedCookie := owner.Jar.Cookies(address)
	f.call(t, owner, "POST", "/api/logout", `{}`, f.URL, oldCSRF, 204)
	f.call(t, other, "GET", "/api/session", "", "", "", 200)
	owner.Jar.SetCookies(address, savedCookie)
	f.call(t, owner, "GET", "/api/session", "", "", "", 401)
	f.login(t, owner)
	f.call(t, owner, "POST", "/api/logout", `{"all":true}`, f.URL, oldCSRF, 403)
	f.call(t, other, "GET", "/api/session", "", "", "", 200)
}

func TestWebForwardedHTTPIsStillRejected(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "http://cage.test/", nil)
	r.Header.Set("X-Forwarded-Proto", "https")
	webHandler("cage.test", testKey, time.Hour, nil, fstest.MapFS{}).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("forwarded header changed TLS validation: %d", w.Code)
	}
}
