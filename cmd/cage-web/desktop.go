package main

import (
	"context"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
	"github.com/gorilla/websocket"
)

type desktopBackend interface {
	OpenDesktopDisplay(context.Context, bool) (*websocket.Conn, error)
	LaunchDesktopApp(context.Context, workbench.WebDesktopLaunch) error
	DesktopFile(context.Context, string, string, string, io.Reader, int64) (*http.Response, error)
}

func (a *application) registerDesktop(mux *http.ServeMux, files fs.FS) {
	mux.HandleFunc("GET /desktop", func(w http.ResponseWriter, r *http.Request) {
		if _, session := a.auth.get(r); session == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		http.ServeFileFS(w, r, files, "web-desktop.html")
	})
	b, ok := a.backend.(desktopBackend)
	if !ok {
		return
	}
	viewers := make(chan struct{}, 4)
	mux.HandleFunc("GET /api/desktop/display", a.authorized(false, func(w http.ResponseWriter, r *http.Request, _ string, session *webSession) {
		if r.Header.Get("Origin") != a.origin {
			http.Error(w, "Origin refused", http.StatusForbidden)
			return
		}
		var id string
		var attach func(context.Context) func()
		mode := r.URL.Query().Get("mode")
		switch mode {
		case "control":
			view := r.URL.Query().Get("view")
			if !validHex(view, 32) {
				http.Error(w, "Invalid viewer", http.StatusBadRequest)
				return
			}
			// Chromium and XFCE share the X11 seat. Switching between either
			// display uses the same exclusive web lease.
			id = "browser-display"
			attach = func(ctx context.Context) func() { return a.browser.attach(ctx, session, view) }
		case "view":
			select {
			case viewers <- struct{}{}:
				defer func() { <-viewers }()
			default:
				http.Error(w, "Too many desktop observers", http.StatusTooManyRequests)
				return
			}
		default:
			http.Error(w, "Invalid desktop mode", http.StatusBadRequest)
			return
		}
		a.serveRelay(w, r, session, id, websocket.BinaryMessage, func(ctx context.Context) (*websocket.Conn, error) {
			return b.OpenDesktopDisplay(ctx, mode == "control")
		}, attach)
	}))
	mux.HandleFunc("POST /api/desktop/launch", a.authorized(true, func(w http.ResponseWriter, r *http.Request, _ string, session *webSession) {
		var input workbench.WebDesktopLaunch
		if !decodeJSON(w, r, &input) {
			return
		}
		if !a.browser.run(r, session, func(ctx context.Context) {
			if err := b.LaunchDesktopApp(ctx, input); err != nil {
				backendError(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}) {
			http.Error(w, "Desktop control unavailable", http.StatusConflict)
		}
	}))
	transfers := make(chan struct{}, 4)
	transfer := func(w http.ResponseWriter, r *http.Request, _ string, _ *webSession) {
		select {
		case transfers <- struct{}{}:
			defer func() { <-transfers }()
		default:
			http.Error(w, "Too many desktop file transfers", http.StatusTooManyRequests)
			return
		}
		streamDesktopFile(w, r, b)
	}
	mux.HandleFunc("GET /api/desktop/files/{project}", a.authorized(false, transfer))
	mux.HandleFunc("POST /api/desktop/files/{project}", a.authorized(true, transfer))
}

func streamDesktopFile(w http.ResponseWriter, r *http.Request, backend desktopBackend) {
	project, name := r.PathValue("project"), r.URL.Query().Get("name")
	if !validHex(project, 64) || len(name) == 0 || len(name) > 255 {
		http.Error(w, "Invalid file selection", http.StatusBadRequest)
		return
	}
	var body io.Reader
	if r.Method == http.MethodPost {
		contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if contentType != "application/octet-stream" {
			http.Error(w, "Binary file required", http.StatusUnsupportedMediaType)
			return
		}
		if r.ContentLength > workbench.WebDesktopFileLimit {
			http.Error(w, "File too large", http.StatusRequestEntityTooLarge)
			return
		}
		body = http.MaxBytesReader(w, r.Body, workbench.WebDesktopFileLimit)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	deadline, _ := ctx.Deadline()
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline)
	response, err := backend.DesktopFile(ctx, r.Method, project, name, body, r.ContentLength)
	if err != nil {
		backendError(w, err)
		return
	}
	defer response.Body.Close()
	if r.Method == http.MethodPost {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if response.ContentLength < 0 || response.ContentLength > workbench.WebDesktopFileLimit {
		http.Error(w, "Invalid download size", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Content-Length", strconv.FormatInt(response.ContentLength, 10))
	_, _ = io.CopyN(w, response.Body, response.ContentLength)
}
