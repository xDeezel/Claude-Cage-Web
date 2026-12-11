package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
	"github.com/gorilla/websocket"
)

type browserBackend interface {
	BrowserTabs(context.Context) (workbench.WebBrowserState, error)
	BrowserEvents(context.Context, func(*workbench.WebBrowserState) error) error
	BrowserAction(context.Context, workbench.WebBrowserAction) (workbench.WebBrowserReply, error)
	BrowserCredentials(context.Context) (workbench.WebBrowserCredentials, error)
	OpenBrowserDisplay(context.Context) (*websocket.Conn, error)
}

type browserOwner struct {
	ctx       context.Context
	session   *webSession
	view      string
	operation sync.Mutex
}

type browserControl struct {
	mu    sync.Mutex
	owner *browserOwner
}

func (c *browserControl) attach(ctx context.Context, session *webSession, view string) func() {
	owner := &browserOwner{ctx: ctx, session: session, view: view}
	c.mu.Lock()
	c.owner = owner
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.owner = nil
		c.mu.Unlock()
		// Defer releasing the display lease until in-flight HTTP input drains.
		owner.operation.Lock()
		owner.operation.Unlock()
	}
}

func (c *browserControl) run(r *http.Request, session *webSession, operation func(context.Context)) bool {
	c.mu.Lock()
	owner := c.owner
	c.mu.Unlock()
	if owner == nil || owner.session != session || owner.view != r.Header.Get("X-Cage-Browser-View") ||
		!owner.operation.TryLock() {
		return false
	}
	defer owner.operation.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	stop := context.AfterFunc(owner.ctx, cancel)
	defer stop()
	if owner.ctx.Err() != nil || session.ctx.Err() != nil || ctx.Err() != nil {
		return false
	}
	operation(ctx)
	return true
}

func (a *application) registerBrowser(mux *http.ServeMux, files fs.FS) {
	mux.HandleFunc("GET /browser", func(w http.ResponseWriter, r *http.Request) {
		if _, session := a.auth.get(r); session == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		http.ServeFileFS(w, r, files, "web-browser.html")
	})
	b, ok := a.backend.(browserBackend)
	if !ok {
		return
	}
	mux.HandleFunc("GET /api/browser/tabs", a.authorized(false, func(w http.ResponseWriter, r *http.Request, _ string, _ *webSession) {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		state, err := b.BrowserTabs(ctx)
		if err != nil {
			backendError(w, err)
			return
		}
		writeJSON(w, state)
	}))
	subscribers := make(chan struct{}, 8)
	mux.HandleFunc("GET /api/browser/events", a.authorized(false, func(w http.ResponseWriter, r *http.Request, _ string, _ *webSession) {
		select {
		case subscribers <- struct{}{}:
			defer func() { <-subscribers }()
		default:
			http.Error(w, "Too many browser subscriptions", http.StatusTooManyRequests)
			return
		}
		streamBrowserEvents(w, r, b)
	}))
	mux.HandleFunc("GET /api/browser/display", a.authorized(false, func(w http.ResponseWriter, r *http.Request, _ string, session *webSession) {
		if r.Header.Get("Origin") != a.origin {
			http.Error(w, "Origin refused", http.StatusForbidden)
			return
		}
		view := r.URL.Query().Get("view")
		if !validHex(view, 32) {
			http.Error(w, "Invalid viewer", http.StatusBadRequest)
			return
		}
		a.serveRelay(w, r, session, "browser-display", websocket.BinaryMessage, b.OpenBrowserDisplay, func(ctx context.Context) func() {
			return a.browser.attach(ctx, session, view)
		})
	}))
	mux.HandleFunc("GET /api/browser/display-credentials", a.authorized(false, func(w http.ResponseWriter, r *http.Request, _ string, session *webSession) {
		if !a.browser.run(r, session, func(ctx context.Context) {
			credentials, err := b.BrowserCredentials(ctx)
			if err != nil {
				backendError(w, err)
				return
			}
			writeJSON(w, credentials)
		}) {
			http.Error(w, "Browser control unavailable", http.StatusConflict)
		}
	}))
	mux.HandleFunc("POST /api/browser/action", a.authorized(true, func(w http.ResponseWriter, r *http.Request, _ string, session *webSession) {
		var action workbench.WebBrowserAction
		if !decodeJSONLimit(w, r, &action, 64<<10) {
			return
		}
		if !a.browser.run(r, session, func(ctx context.Context) {
			reply, err := b.BrowserAction(ctx, action)
			if err != nil {
				backendError(w, err)
				return
			}
			writeJSON(w, reply)
		}) {
			http.Error(w, "Browser control unavailable", http.StatusConflict)
		}
	}))
}

func streamBrowserEvents(w http.ResponseWriter, r *http.Request, backend browserBackend) {
	controller := http.NewResponseController(w)
	started := false
	err := backend.BrowserEvents(r.Context(), func(snapshot *workbench.WebBrowserState) error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		if err := controller.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		if !started {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.Header().Set("X-Accel-Buffering", "no")
			started = true
		}
		if snapshot == nil {
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
				return err
			}
		} else {
			data, err := json.Marshal(snapshot)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return err
			}
		}
		return controller.Flush()
	})
	if !started && err != nil {
		backendError(w, err)
	}
}
