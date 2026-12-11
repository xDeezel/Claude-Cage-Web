package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const sessionCookie = "__Host-cage-web"

type webSession struct {
	ctx    context.Context
	cancel context.CancelFunc
	csrf   string
}

type loginSource struct {
	limiter *rate.Limiter
	seen    time.Time
}

type sessions struct {
	mu      sync.Mutex
	key     string
	ttl     time.Duration
	active  map[string]*webSession
	sources map[string]loginSource
	budget  *rate.Limiter
}

func newSessions(key string, ttl time.Duration) *sessions {
	return &sessions{
		key: key, ttl: ttl, active: make(map[string]*webSession),
		sources: make(map[string]loginSource), budget: rate.NewLimiter(2, 60),
	}
}

func (s *sessions) attempt(remote string) bool {
	ip, _, err := net.SplitHostPort(remote)
	if err != nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	source, ok := s.sources[ip]
	if !ok {
		if len(s.sources) >= 1024 {
			for addr, entry := range s.sources {
				if now.Sub(entry.seen) > time.Minute {
					delete(s.sources, addr)
				}
			}
			if len(s.sources) >= 1024 {
				return false
			}
		}
		source.limiter = rate.NewLimiter(rate.Every(10*time.Second), 6)
	}
	source.seen = now
	s.sources[ip] = source
	return source.limiter.AllowN(now, 1) && s.budget.AllowN(now, 1)
}

func randomWebToken() string {
	var bytes [32]byte
	rand.Read(bytes[:])
	return hex.EncodeToString(bytes[:])
}

func (s *sessions) grant(key string) (string, int) {
	if subtle.ConstantTimeCompare([]byte(key), []byte(s.key)) != 1 {
		return "", http.StatusUnauthorized
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.active) >= 128 {
		return "", http.StatusTooManyRequests
	}
	id := randomWebToken()
	ctx, cancel := context.WithTimeout(context.Background(), s.ttl)
	s.active[id] = &webSession{ctx: ctx, cancel: cancel, csrf: randomWebToken()}
	context.AfterFunc(ctx, func() { s.revoke(id, false) })
	return id, http.StatusOK
}

func (s *sessions) get(r *http.Request) (string, *webSession) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return "", nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.active[cookie.Value]
	if session == nil || session.ctx.Err() != nil {
		return "", nil
	}
	return cookie.Value, session
}

func (s *sessions) revoke(id string, all bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for token, session := range s.active {
		if all || token == id {
			delete(s.active, token)
			session.cancel()
		}
	}
}

func setSessionCookie(w http.ResponseWriter, value string, ttl time.Duration) {
	maxAge := int(ttl.Seconds())
	if value == "" {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: value, Path: "/", MaxAge: maxAge,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
}
