package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

func TestReadAccessKey(t *testing.T) {
	key := strings.Repeat("ab", 32)
	for _, tt := range []struct {
		name, data string
		valid      bool
	}{
		{"hex with newline", key + "\n", true},
		{"short", key[:63], false},
		{"non-hex", strings.Repeat("z", 64), false},
		{"extra line", key + "\nunexpected", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "key")
			if err := host.CreatePrivateFile(path, []byte(tt.data)); err != nil {
				t.Fatal(err)
			}
			got, err := readAccessKey(path)
			if tt.valid && (err != nil || got != key) {
				t.Fatal("valid access key refused")
			}
			if !tt.valid && err == nil {
				t.Fatal("invalid access key accepted")
			}
		})
	}
}
