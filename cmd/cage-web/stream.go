package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
	"github.com/gorilla/websocket"
)

const (
	closeUnauthorized = 4401
	closeUnavailable  = 4404
	closeOccupied     = 4409
	closeCageLocked   = 4423
)

var (
	errTakenOver     = errors.New("terminal taken over")
	errTerminalFrame = errors.New("invalid terminal message")
)

type terminalControl struct {
	cancel context.CancelCauseFunc
	done   chan struct{}
}

type terminalControls struct {
	mu     sync.Mutex
	active map[string]*terminalControl
}

func (c *terminalControls) claim(ctx context.Context, id string, takeover bool) (context.Context, func(), bool) {
	c.mu.Lock()
	if ctx.Err() != nil {
		c.mu.Unlock()
		return nil, nil, false
	}
	previous := c.active[id]
	if previous != nil && takeover {
		previous.cancel(errTakenOver)
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, nil, false
		case <-previous.done:
			return c.claim(ctx, id, false)
		}
	}
	defer c.mu.Unlock()
	if previous != nil || ctx.Err() != nil {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancelCause(ctx)
	control := &terminalControl{cancel: cancel, done: make(chan struct{})}
	if c.active == nil {
		c.active = make(map[string]*terminalControl)
	}
	c.active[id] = control
	return ctx, func() {
		cancel(nil)
		c.mu.Lock()
		delete(c.active, id)
		close(control.done)
		c.mu.Unlock()
	}, true
}

func validHex(value string, length int) bool {
	return len(value) == length && strings.Trim(value, "0123456789abcdef") == ""
}

func (a *application) stream(w http.ResponseWriter, r *http.Request, _ string, session *webSession) {
	if r.Header.Get("Origin") != a.origin {
		http.Error(w, "Origin refused", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if !validHex(id, 16) {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()
	cursor := workbench.WebReplayCursor{After: query.Get("after"), Generation: query.Get("generation"), Lease: query.Get("lease")}
	if query.Has("after") {
		if _, err := strconv.ParseUint(cursor.After, 10, 64); err != nil ||
			!validHex(cursor.Generation, 64) || !validHex(cursor.Lease, 64) {
			http.Error(w, "Invalid replay cursor", http.StatusBadRequest)
			return
		}
	}
	a.serveRelay(w, r, session, id, websocket.TextMessage, func(ctx context.Context) (*websocket.Conn, error) {
		return a.backend.OpenTerminal(ctx, id, cursor)
	}, nil)
}

func (a *application) serveRelay(w http.ResponseWriter, r *http.Request, session *webSession, id string, kind int,
	open func(context.Context) (*websocket.Conn, error), attach func(context.Context) func()) {
	upgrader := websocket.Upgrader{
		HandshakeTimeout: 5 * time.Second,
		CheckOrigin:      func(r *http.Request) bool { return r.Header.Get("Origin") == a.origin },
	}
	browser, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	// Read before claiming or dialing so a vanished browser cancels pending
	// work, including a takeover waiting for the previous owner to drain.
	ctx, cancelBrowser := context.WithCancelCause(r.Context())
	var destination atomic.Pointer[terminalDestination]
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		cancelBrowser(readTerminalBrowser(browser, &destination, kind))
	}()
	var release, detach func()
	defer func() {
		cancelBrowser(nil)
		_ = browser.Close()
		<-readerDone
		if detach != nil {
			detach()
		}
		if release != nil {
			release()
		}
	}()
	control := ctx
	if id != "" {
		claimed, relinquish, acquired := a.controls.claim(ctx, id, r.URL.Query().Get("takeover") == "1")
		if !acquired {
			writeStreamClose(browser, ctx, session.ctx, closeOccupied)
			return
		}
		control, release = claimed, relinquish
	}
	dialCtx, cancel := context.WithTimeout(control, 15*time.Second)
	upstream, err := open(dialCtx)
	cancel()
	if err != nil {
		code := closeUnavailable
		if backendStatus(err) == http.StatusLocked {
			code = closeCageLocked
		}
		writeStreamClose(browser, control, session.ctx, code)
		return
	}
	destination.Store(&terminalDestination{control, session.ctx, upstream})
	if attach != nil && control.Err() == nil && session.ctx.Err() == nil {
		detach = attach(control)
	}
	relayTerminal(control, session.ctx, browser, upstream)
}

type terminalDestination struct {
	ctx     context.Context
	session context.Context
	ws      *websocket.Conn
}

func writeClose(ws *websocket.Conn, code int, message string) {
	_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, message), time.Now().Add(time.Second))
}

func writeStreamClose(browser *websocket.Conn, ctx, session context.Context, fallback int) {
	switch {
	case session.Err() != nil:
		writeClose(browser, closeUnauthorized, "Session ended")
	case errors.Is(context.Cause(ctx), errTakenOver):
		writeClose(browser, closeOccupied, "Terminal control moved")
	case errors.Is(context.Cause(ctx), errTerminalFrame):
		writeClose(browser, websocket.ClosePolicyViolation, "Invalid terminal message")
	default:
		writeClose(browser, fallback, "")
	}
}

func readTerminalBrowser(browser *websocket.Conn, destination *atomic.Pointer[terminalDestination], frameType int) error {
	browser.SetReadLimit(256 << 10)
	_ = browser.SetReadDeadline(time.Now().Add(50 * time.Second))
	browser.SetPongHandler(func(string) error {
		return browser.SetReadDeadline(time.Now().Add(50 * time.Second))
	})
	for {
		kind, data, err := browser.ReadMessage()
		if err != nil {
			return err
		}
		target := destination.Load()
		if target == nil || kind != frameType || (kind == websocket.TextMessage && !terminalInput(data)) {
			return errTerminalFrame
		}
		if err := target.session.Err(); err != nil {
			return err
		}
		if err := target.ctx.Err(); err != nil {
			return err
		}
		_ = target.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := target.ws.WriteMessage(kind, data); err != nil {
			return err
		}
	}
}

func relayTerminal(ctx, session context.Context, browser, upstream *websocket.Conn) {
	upstream.SetReadLimit(8 << 20)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			kind, data, err := upstream.ReadMessage()
			if err != nil || ctx.Err() != nil {
				return
			}
			_ = browser.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if browser.WriteMessage(kind, data) != nil {
				return
			}
		}
	}()
	defer func() {
		_ = upstream.Close()
		_ = browser.Close()
		<-done
	}()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			writeStreamClose(browser, ctx, session, websocket.CloseGoingAway)
			return
		case <-done:
			writeStreamClose(browser, ctx, session, websocket.CloseNormalClosure)
			return
		case <-ticker.C:
			if browser.WriteControl(websocket.PingMessage, nil, time.Now().Add(time.Second)) != nil {
				return
			}
		}
	}
}

func terminalInput(data []byte) bool {
	var frame struct {
		Type     string  `json:"type"`
		Data     *string `json:"data"`
		Cols     uint16  `json:"cols"`
		Rows     uint16  `json:"rows"`
		Position *uint64 `json:"position"`
	}
	if json.Unmarshal(data, &frame) != nil {
		return false
	}
	switch frame.Type {
	case "input":
		return frame.Data != nil && len(*frame.Data) <= 64<<10
	case "resize":
		return frame.Cols >= 2 && frame.Cols < 600 && frame.Rows >= 2 && frame.Rows < 400
	case "pause":
		return frame.Position != nil
	case "caught-up":
		return true
	}
	return false
}
