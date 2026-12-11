package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
)

func TestStatusAccess(t *testing.T) {
	const authority = "cage.example.test"
	key := strings.Repeat("a", 64)
	probes := 0
	handler := statusHandler(authority, key, func(context.Context) (workbench.WebStatus, error) {
		probes++
		return workbench.WebStatus{Version: "<script>", Runtime: "container", AccountExists: true, AccountLocked: true, Running: true}, nil
	})
	for _, tt := range []struct {
		name, scheme, host, method, path, password string
		want                                       int
	}{
		{"anonymous", "https", authority, "GET", "/", "", 401},
		{"wrong key", "https", authority, "GET", "/", "incorrect", 401},
		{"plaintext", "http", authority, "GET", "/", key, 403},
		{"unexpected host", "https", "other.example.test", "GET", "/", key, 403},
		{"controller route", "https", authority, "GET", "/api/status", key, 404},
		{"mutation", "https", authority, "POST", "/", key, 405},
		{"style", "https", authority, "GET", "/status.css", key, 200},
		{"dashboard", "https", authority, "GET", "/", key, 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, tt.scheme+"://"+tt.host+tt.path, nil)
			if tt.password != "" {
				r.SetBasicAuth("cage", tt.password)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tt.want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status = %d, want %d; headers = %v", w.Code, tt.want, w.Header())
			}
			if tt.want == 401 && w.Header().Get("WWW-Authenticate") == "" {
				t.Fatal("authentication challenge missing")
			}
			if tt.name == "dashboard" {
				body := w.Body.String()
				for _, expected := range []string{"Работает", "Заблокирована", "container", "&lt;script&gt;"} {
					if !strings.Contains(body, expected) {
						t.Errorf("dashboard missing %q", expected)
					}
				}
				if strings.Contains(body, "<script>") || strings.Contains(body, key) || w.Header().Get("Set-Cookie") != "" {
					t.Fatal("dashboard exposed unescaped data or credentials")
				}
			}
		})
	}
	if probes != 1 {
		t.Fatalf("controller queried %d times, want one", probes)
	}
}

func TestStatusUnavailable(t *testing.T) {
	key := strings.Repeat("a", 64)
	handler := statusHandler("cage.example.test", key, func(context.Context) (workbench.WebStatus, error) {
		return workbench.WebStatus{}, errors.New("private controller details")
	})
	r := httptest.NewRequest(http.MethodGet, "https://cage.example.test/", nil)
	r.SetBasicAuth("cage", key)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "private controller details") {
		t.Fatalf("unexpected error response: %d %q", w.Code, w.Body)
	}
}
