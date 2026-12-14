package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
	"github.com/gorilla/websocket"
)

type backend interface {
	Dashboard(context.Context) (workbench.WebDashboard, error)
	CreateTerminal(context.Context, string, string) (workbench.WebTerminal, error)
	CloseTerminal(context.Context, string) error
	OpenTerminal(context.Context, string, workbench.WebReplayCursor) (*websocket.Conn, error)
}

type application struct {
	origin   string
	auth     *sessions
	backend  backend
	controls terminalControls
	browser  browserControl
}

func webHandler(authority, key string, ttl time.Duration, backend backend, files fs.FS) http.Handler {
	app := &application{origin: "https://" + authority, auth: newSessions(key, ttl), backend: backend}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /assets/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if strings.ContainsAny(name, "/\\") || name == "." || name == ".." {
			http.NotFound(w, r)
			return
		}
		http.ServeFileFS(w, r, files, "assets/"+name)
	})
	if sources, err := fs.Sub(files, "licenses/novnc-source"); err == nil {
		mux.Handle("GET /licenses/novnc-source/", http.StripPrefix("/licenses/novnc-source/", http.FileServerFS(sources)))
	}
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, files, "web-login.html")
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if _, session := app.auth.get(r); session == nil {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		http.ServeFileFS(w, r, files, "web-app.html")
	})
	mux.HandleFunc("POST /api/login", app.login)
	mux.HandleFunc("GET /api/session", app.authorized(false, func(w http.ResponseWriter, _ *http.Request, _ string, s *webSession) {
		writeJSON(w, map[string]string{"csrf": s.csrf})
	}))
	mux.HandleFunc("POST /api/logout", app.authorized(true, app.logout))
	mux.HandleFunc("GET /api/dashboard", app.authorized(false, app.dashboard))
	mux.HandleFunc("POST /api/terminals", app.authorized(true, app.createTerminal))
	mux.HandleFunc("DELETE /api/terminals/{id}", app.authorized(true, app.closeTerminal))
	mux.HandleFunc("GET /api/terminals/{id}/stream", app.authorized(false, app.stream))
	app.registerBrowser(mux, files)
	app.registerDesktop(mux, files)
	app.registerAccount(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; img-src 'self' data: blob:; style-src 'self' 'unsafe-inline'; connect-src 'self' wss://"+authority+"; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.TLS == nil || !strings.EqualFold(r.Host, authority) {
			http.Error(w, "HTTPS host refused", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *application) authorized(write bool, handler func(http.ResponseWriter, *http.Request, string, *webSession)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, session := a.auth.get(r)
		if session == nil {
			http.Error(w, "Authentication required", http.StatusUnauthorized)
			return
		}
		if write && (r.Header.Get("Origin") != a.origin ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Cage-Web-CSRF")), []byte(session.csrf)) != 1) {
			http.Error(w, "Request origin or CSRF token refused", http.StatusForbidden)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(session.ctx, cancel)
		defer stop()
		defer cancel()
		if session.ctx.Err() != nil {
			http.Error(w, "Authentication required", http.StatusUnauthorized)
			return
		}
		handler(w, r.WithContext(ctx), id, session)
	}
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	return decodeJSONLimit(w, r, target, 4096)
}

func decodeJSONLimit(w http.ResponseWriter, r *http.Request, target any, limit int64) bool {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		http.Error(w, "JSON required", http.StatusUnsupportedMediaType)
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(value)
}

func (a *application) login(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.origin {
		http.Error(w, "Origin refused", http.StatusForbidden)
		return
	}
	if !a.auth.attempt(r.RemoteAddr) {
		w.Header().Set("Retry-After", "10")
		http.Error(w, "Too many login attempts", http.StatusTooManyRequests)
		return
	}
	var input struct {
		Key string `json:"key"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	id, status := a.auth.grant(input.Key)
	if status != http.StatusOK {
		http.Error(w, http.StatusText(status), status)
		return
	}
	if old, _ := a.auth.get(r); old != "" {
		a.auth.revoke(old, false)
	}
	setSessionCookie(w, id, a.auth.ttl)
	w.WriteHeader(http.StatusNoContent)
}

func (a *application) logout(w http.ResponseWriter, r *http.Request, id string, _ *webSession) {
	var input struct {
		All bool `json:"all"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	if !a.auth.revoke(id, input.All) {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}
	setSessionCookie(w, "", 0)
	w.WriteHeader(http.StatusNoContent)
}

func (a *application) dashboard(w http.ResponseWriter, r *http.Request, _ string, _ *webSession) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	view, err := a.backend.Dashboard(ctx)
	if err != nil {
		backendError(w, err)
		return
	}
	writeJSON(w, view)
}

func (a *application) createTerminal(w http.ResponseWriter, r *http.Request, _ string, session *webSession) {
	var input struct {
		Project string `json:"project"`
		Kind    string `json:"kind"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	if !validHex(input.Project, 64) || (input.Kind != "shell" && input.Kind != "claude") {
		http.Error(w, "Invalid project or terminal type", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if session.ctx.Err() != nil || ctx.Err() != nil {
		http.Error(w, "Request canceled", http.StatusRequestTimeout)
		return
	}
	terminal, err := a.backend.CreateTerminal(ctx, input.Project, input.Kind)
	if err != nil {
		backendError(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, terminal)
}

func (a *application) closeTerminal(w http.ResponseWriter, r *http.Request, _ string, session *webSession) {
	id := r.PathValue("id")
	if !validHex(id, 16) {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if session.ctx.Err() != nil || ctx.Err() != nil {
		http.Error(w, "Request canceled", http.StatusRequestTimeout)
		return
	}
	if err := a.backend.CloseTerminal(ctx, id); err != nil {
		backendError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func backendError(w http.ResponseWriter, err error) {
	http.Error(w, "Cage operation unavailable", backendStatus(err))
}

func backendStatus(err error) int {
	var refusal workbench.WebOperationError
	if errors.As(err, &refusal) {
		switch code := int(refusal); code {
		case 400, 403, 404, 409, 413, 423, 429, 503:
			return code
		}
	}
	return http.StatusBadGateway
}
