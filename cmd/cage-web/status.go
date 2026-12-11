package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
)

//go:embed status.html
var statusHTML string

//go:embed status.css
var statusCSS string

var statusPage = template.Must(template.New("status").Parse(statusHTML))

func statusHandler(authority, key string, readStatus func(context.Context) (workbench.WebStatus, error)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		status, err := readStatus(ctx)
		page := struct {
			Status                       workbench.WebStatus
			Unavailable                  bool
			Environment, Account, Egress string
			Readiness                    string
		}{
			Status:      status,
			Unavailable: err != nil,
			Environment: "Остановлена",
			Account:     "Разблокирована",
			Egress:      "Недоступно",
		}
		if status.Running {
			page.Environment = "Работает"
		}
		if status.AccountLocked {
			page.Account = "Заблокирована"
		}
		if !status.AccountExists {
			page.Account = "Требуется настройка"
		}
		if status.EnvironmentReady != nil {
			page.Readiness = "Не готово"
			if *status.EnvironmentReady {
				page.Readiness = "Готово"
			}
		}
		if status.NetworkOpen != nil {
			page.Egress = "Закрыта"
			if *status.NetworkOpen {
				page.Egress = "Открыта"
			}
			if status.NetworkPaused {
				page.Egress = "Приостановлена"
			}
		}
		var body bytes.Buffer
		if err := statusPage.Execute(&body, page); err != nil {
			http.Error(w, "Page unavailable", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if page.Unavailable {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_, _ = w.Write(body.Bytes())
	})
	mux.HandleFunc("GET /status.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write([]byte(statusCSS))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.TLS == nil || !strings.EqualFold(r.Host, authority) {
			http.Error(w, "HTTPS host refused", http.StatusForbidden)
			return
		}
		user, password, ok := r.BasicAuth()
		matches := subtle.ConstantTimeCompare([]byte(password), []byte(key))
		if !ok || user != "cage" || matches != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="Claude Cage Web", charset="UTF-8"`)
			http.Error(w, "Authentication required", http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
