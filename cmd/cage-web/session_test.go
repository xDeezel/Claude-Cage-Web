package main

import (
	"bytes"
	"net/http"
	"testing"
	"time"
)

func TestWebEntropyFailurePublishesNoSession(t *testing.T) {
	s := newSessions(testKey, time.Hour)
	for _, length := range []int{0, 5, 32, 63} {
		s.entropy = bytes.NewReader(make([]byte, length))
		id, status := s.grant(testKey)
		if status != http.StatusServiceUnavailable || id != "" || len(s.active) != 0 {
			t.Fatalf("short entropy read of %d bytes published a session", length)
		}
	}
}

func TestWebStaleLogoutCannotRevokeOtherSessions(t *testing.T) {
	s := newSessions(testKey, time.Hour)
	old, code := s.grant(testKey)
	if code != http.StatusOK {
		t.Fatal(code)
	}
	other, code := s.grant(testKey)
	if code != http.StatusOK {
		t.Fatal(code)
	}
	defer s.revoke(other, false)
	if !s.revoke(old, false) || s.revoke(old, true) || s.active[other].ctx.Err() != nil {
		t.Fatal("stale authorization revoked another session")
	}
}
