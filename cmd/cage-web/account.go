package main

import (
	"context"
	"net/http"
)

type accountBackend interface {
	SetWebAccountLock(context.Context, bool, string) error
	SetWebGuestTheme(context.Context, string) (bool, error)
}

func (a *application) registerAccount(mux *http.ServeMux) {
	b, ok := a.backend.(accountBackend)
	if !ok {
		return
	}
	mux.HandleFunc("POST /api/account/{action}", a.authorized(true, func(w http.ResponseWriter, r *http.Request, _ string, _ *webSession) {
		action := r.PathValue("action")
		if action != "lock" && action != "unlock" {
			http.NotFound(w, r)
			return
		}
		var input struct {
			Password string `json:"password"`
		}
		if !decodeJSON(w, r, &input) {
			return
		}
		if err := b.SetWebAccountLock(r.Context(), action == "lock", input.Password); err != nil {
			backendError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /api/settings/guest-theme", a.authorized(true, func(w http.ResponseWriter, r *http.Request, _ string, _ *webSession) {
		var input struct {
			Variant string `json:"variant"`
		}
		if !decodeJSON(w, r, &input) {
			return
		}
		synced, err := b.SetWebGuestTheme(r.Context(), input.Variant)
		if err != nil {
			backendError(w, err)
			return
		}
		writeJSON(w, map[string]bool{"synced": synced})
	}))
}
