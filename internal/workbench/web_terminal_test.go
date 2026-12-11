package workbench

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWebBackendUsesControllerProjectGrantsAndPTY(t *testing.T) {
	s := agentTestController(t)
	t.Cleanup(s.terminals.close)
	s.instanceID = strings.Repeat("a", 64)
	project, err := validateWorkspace(t.TempDir(), s.profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.rememberSharedProject(project); err != nil {
		t.Fatal(err)
	}
	terminal, err := s.terminals.start(terminalChildCommand("echo"), project, "shell")
	if err != nil {
		t.Fatal(err)
	}
	excluded, err := s.terminals.start(terminalChildCommand("echo"), "/not-a-granted-project", "shell")
	if err != nil {
		t.Fatal(err)
	}
	hostTerminal, err := s.terminals.start(terminalChildCommand("echo"), project, "claude")
	if err != nil {
		t.Fatal(err)
	}
	hostTerminal.mu.Lock()
	hostTerminal.hostInput = true
	hostTerminal.mu.Unlock()
	backend := WebBackend{ConfigPath: s.configPath}
	ctx := t.Context()
	view, err := backend.Dashboard(ctx)
	if err != nil || len(view.Projects) != 1 || len(view.Terminals) != 1 ||
		view.Terminals[0].ID != terminal.id || view.Terminals[0].Project != view.Projects[0].ID {
		t.Fatalf("dashboard did not reflect the project grant: %+v %v", view, err)
	}
	data, err := json.Marshal(view)
	if err != nil || strings.Contains(string(data), project) || strings.Contains(string(data), s.session) || strings.Contains(string(data), s.origin) {
		t.Fatal("dashboard revealed internal connection data")
	}
	assertRefused := func(err error, status int) {
		t.Helper()
		var refused WebOperationError
		if !errors.As(err, &refused) || int(refused) != status {
			t.Fatalf("expected refusal %d, got %v", status, err)
		}
	}
	_, err = backend.CreateTerminal(ctx, "/not-a-granted-project", "claude")
	assertRefused(err, http.StatusForbidden)
	_, err = backend.CreateTerminal(ctx, view.Projects[0].ID, "claude-login")
	assertRefused(err, http.StatusBadRequest)
	_, err = backend.OpenTerminal(ctx, excluded.id, WebReplayCursor{})
	assertRefused(err, http.StatusNotFound)
	assertRefused(backend.CloseTerminal(ctx, excluded.id), http.StatusNotFound)
	_, err = backend.OpenTerminal(ctx, hostTerminal.id, WebReplayCursor{})
	assertRefused(err, http.StatusNotFound)
	assertRefused(backend.CloseTerminal(ctx, hostTerminal.id), http.StatusNotFound)
	if hostTerminal.ended() {
		t.Fatal("web operation closed a host-input terminal")
	}
	if excluded.ended() {
		t.Fatal("a terminal outside the set of grants was closed")
	}

	connect := func(cursor WebReplayCursor) (*websocket.Conn, terminalViewReplay) {
		t.Helper()
		ws, err := backend.OpenTerminal(ctx, terminal.id, cursor)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ws.Close() })
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		var state terminalViewReplay
		if err := ws.ReadJSON(&state); err != nil || state.Type != "replay" {
			t.Fatal("missing replay state", err)
		}
		return ws, state
	}

	first, initial := connect(WebReplayCursor{})
	if err := first.WriteJSON(map[string]string{"type": "input", "data": terminalInputLine("web-attachment")}); err != nil {
		t.Fatal(err)
	}
	readTerminalViewerUntil(t, first, "child:web-attachment")
	if err := first.WriteJSON(map[string]any{"type": "pause", "position": initial.Start}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := first.ReadMessage(); err == nil {
		t.Fatal("pause did not detach the stream")
	}
	_ = first.Close()
	if terminal.ended() {
		t.Fatal("detaching the stream stopped the PTY")
	}
	second, resumed := connect(WebReplayCursor{
		After: strconv.FormatUint(initial.Start, 10), Generation: initial.Generation, Lease: initial.Lease,
	})
	if resumed.Reset || resumed.Generation != initial.Generation || resumed.Lease != initial.Lease {
		t.Fatal("resume replaced the live terminal generation")
	}
	readTerminalViewerUntil(t, second, "child:web-attachment")
	if err := backend.CloseTerminal(ctx, terminal.id); err != nil {
		t.Fatal(err)
	}
	awaitTerminalSignal(t, terminal.done)
	if s.terminals.get(terminal.id) != nil {
		t.Fatal("explicit close retained the PTY")
	}
	s.account.lock()
	_, err = backend.OpenTerminal(ctx, excluded.id, WebReplayCursor{})
	assertRefused(err, http.StatusLocked)
}
