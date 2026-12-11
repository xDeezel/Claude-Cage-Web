package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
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

var errTakenOver = errors.New("terminal taken over")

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
	upgrader := websocket.Upgrader{
		HandshakeTimeout: 5 * time.Second,
		CheckOrigin:      func(r *http.Request) bool { return r.Header.Get("Origin") == a.origin },
	}
	browser, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer browser.Close()
	ctx, release, acquired := a.controls.claim(r.Context(), id, query.Get("takeover") == "1")
	if !acquired {
		writeClose(browser, closeOccupied, "Terminal already controlled")
		return
	}
	defer release()
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	upstream, err := a.backend.OpenTerminal(dialCtx, id, cursor)
	cancel()
	if err != nil {
		code := closeUnavailable
		switch {
		case session.ctx.Err() != nil:
			code = closeUnauthorized
		case errors.Is(context.Cause(ctx), errTakenOver):
			code = closeOccupied
		case backendStatus(err) == http.StatusLocked:
			code = closeCageLocked
		}
		writeClose(browser, code, "Terminal connection unavailable")
		return
	}
	relayTerminal(ctx, session.ctx, browser, upstream)
}

func writeClose(ws *websocket.Conn, code int, message string) {
	_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, message), time.Now().Add(time.Second))
}

func relayTerminal(ctx, session context.Context, browser, upstream *websocket.Conn) {
	browser.SetReadLimit(256 << 10)
	upstream.SetReadLimit(8 << 20)
	_ = browser.SetReadDeadline(time.Now().Add(50 * time.Second))
	browser.SetPongHandler(func(string) error {
		return browser.SetReadDeadline(time.Now().Add(50 * time.Second))
	})
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			kind, data, err := browser.ReadMessage()
			if err != nil || ctx.Err() != nil {
				return
			}
			if kind != websocket.TextMessage || !terminalInput(data) {
				writeClose(browser, websocket.ClosePolicyViolation, "Invalid terminal message")
				return
			}
			_ = upstream.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if upstream.WriteMessage(websocket.TextMessage, data) != nil {
				return
			}
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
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
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	finished := 0
	defer func() {
		_ = upstream.Close()
		_ = browser.Close()
		for ; finished < 2; finished++ {
			<-done
		}
	}()
	for {
		select {
		case <-ctx.Done():
			switch {
			case session.Err() != nil:
				writeClose(browser, closeUnauthorized, "Session ended")
			case errors.Is(context.Cause(ctx), errTakenOver):
				writeClose(browser, closeOccupied, "Terminal control moved")
			default:
				writeClose(browser, websocket.CloseGoingAway, "Connection ended")
			}
			return
		case <-done:
			finished++
			writeClose(browser, websocket.CloseNormalClosure, "")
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
