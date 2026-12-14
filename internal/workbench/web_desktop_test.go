package workbench

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWebDesktopProjectTransferBoundaries(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cloud desktop files use Linux")
	}
	directory := t.TempDir()
	project := filepath.Join(directory, "project")
	outside := filepath.Join(directory, "outside.txt")
	if err := os.Mkdir(project, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(project, "escape")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(directory, "project-link")
	if err := os.Symlink(project, link); err != nil {
		t.Fatal(err)
	}
	if _, err := openDesktopProject(link); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("linked project root accepted: %v", err)
	}
	root, err := openDesktopProject(project)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, name := range []string{"../outside.txt", ".git", "nested/file", "test\\file"} {
		if desktopFileName(name) {
			t.Fatalf("invalid desktop file name accepted: %s", name)
		}
	}
	filename := "начало.txt"
	if err := saveDesktopFile(t.Context(), root, filename, strings.NewReader("проект")); err != nil {
		t.Fatal(err)
	}
	if err := saveDesktopFile(t.Context(), root, "escape", strings.NewReader("overwrite")); !errors.Is(err, os.ErrExist) {
		t.Fatalf("upload followed a link or replaced an existing file: %v", err)
	}
	for name, want := range map[string]int{filename: 200, "escape": 404} {
		w := httptest.NewRecorder()
		serveDesktopFile(w, httptest.NewRequest("GET", "/", nil), root, name)
		if w.Code != want || (want == 200 && w.Body.String() != "проект") {
			t.Fatalf("download %s: %d %q", name, w.Code, w.Body.String())
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := saveDesktopFile(ctx, root, "cancelled", strings.NewReader("partial")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if names, err := os.ReadDir(project); err != nil || len(names) != 2 {
		t.Fatalf("partial upload remained: %v %v", names, err)
	}
}

func TestWebDesktopRFBHandshake(t *testing.T) {
	guest, gateway := net.Pipe()
	defer gateway.Close()
	defer guest.Close()
	_ = guest.SetDeadline(time.Now().Add(5 * time.Second))
	_ = gateway.SetDeadline(time.Now().Add(5 * time.Second))
	go func() {
		defer guest.Close()
		_, _ = io.WriteString(guest, desktopRFBVersion)
		version := make([]byte, len(desktopRFBVersion))
		if _, err := io.ReadFull(guest, version); err != nil || string(version) != desktopRFBVersion {
			return
		}
		_, _ = guest.Write([]byte{2, 1, 2})
		method := make([]byte, 1)
		if _, err := io.ReadFull(guest, method); err != nil || method[0] != 2 {
			return
		}
		_, _ = guest.Write(make([]byte, 16))
		reply := make([]byte, 16)
		if _, err := io.ReadFull(guest, reply); err != nil || bytes.Equal(reply, make([]byte, 16)) {
			return
		}
		_, _ = guest.Write([]byte{0, 0, 0, 0})
	}()
	if err := authenticateDesktopRFB(gateway, "testview"); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		socket, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer socket.Close()
		_ = desktopViewerHandshake(socket)
	}))
	defer server.Close()
	ws, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	for _, stage := range []struct{ incoming, reply string }{
		{desktopRFBVersion, desktopRFBVersion}, {"\x01\x01", "\x01"}, {"\x00\x00\x00\x00", ""},
	} {
		kind, data, err := ws.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage || string(data) != stage.incoming {
			t.Fatalf("unexpected viewer handshake %q, %v", data, err)
		}
		if stage.reply != "" {
			if err := ws.WriteMessage(websocket.BinaryMessage, []byte(stage.reply)); err != nil {
				t.Fatal(err)
			}
		}
	}
}
