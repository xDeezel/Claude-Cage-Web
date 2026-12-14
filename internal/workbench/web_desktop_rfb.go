package workbench

import (
	"bytes"
	"context"
	"crypto/des"
	"errors"
	"io"
	"math/bits"
	"net/http"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
	"github.com/gorilla/websocket"
)

const desktopRFBVersion = "RFB 003.008\n"

var errDesktopRFB = errors.New("desktop RFB handshake failed")

// A detached edge WebSocket may have closed while its Workbench transport
// still has buffered writes. Admit the next web input path only after the
// previous transport has closed and joined its writer.
func (s *Server) acquireWebDisplay(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		if s.webDisplayOwner.TryLock() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
	return false
}

func (s *Server) webBrowserDisplay(w http.ResponseWriter, r *http.Request) {
	if !s.acquireWebDisplay(r.Context()) {
		http.Error(w, "Desktop control busy", http.StatusConflict)
		return
	}
	defer s.webDisplayOwner.Unlock()
	s.vnc(w, r)
}

func (s *Server) webDesktopDisplay(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ready, password, observer := s.ready, s.credentials.VNCPassword, s.credentials.DesktopViewPassword
	s.mu.Unlock()
	// TigerVNC uses the first eight bytes and checks the full-control password
	// first. Never send an observer to the upstream without a distinct password.
	if !ready || !containerenv.Configured(s.profile) || len(password) != 8 || len(observer) != 8 || password == observer {
		http.Error(w, "XFCE desktop unavailable", http.StatusConflict)
		return
	}
	switch r.URL.Query().Get("mode") {
	case "view":
		password = observer
	case "control":
		if !s.acquireWebDisplay(r.Context()) {
			http.Error(w, "Desktop control busy", http.StatusConflict)
			return
		}
		defer s.webDisplayOwner.Unlock()
	default:
		http.Error(w, "Invalid desktop mode", http.StatusBadRequest)
		return
	}
	conn, err := s.dialContainerDisplay(r.Context())
	if err != nil {
		http.Error(w, "Desktop display unavailable", http.StatusBadGateway)
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
	if err := authenticateDesktopRFB(conn, password); err != nil {
		http.Error(w, "Desktop display unavailable", http.StatusBadGateway)
		return
	}
	_ = conn.SetDeadline(time.Time{})
	// The authenticated HTTPS gateway selects the TigerVNC rights. The
	// browser never negotiates with TigerVNC or receives either password.
	s.streamVNCWithHandshake(w, r, conn, conn, func() { _ = conn.Close() }, desktopViewerHandshake)
}

func authenticateDesktopRFB(conn io.ReadWriter, password string) error {
	version := make([]byte, len(desktopRFBVersion))
	if _, err := io.ReadFull(conn, version); err != nil || string(version) != desktopRFBVersion {
		return errDesktopRFB
	}
	if _, err := conn.Write(version); err != nil {
		return err
	}
	var count [1]byte
	if _, err := io.ReadFull(conn, count[:]); err != nil || count[0] == 0 {
		return errDesktopRFB
	}
	methods := make([]byte, count[0])
	if _, err := io.ReadFull(conn, methods); err != nil || bytes.IndexByte(methods, 2) < 0 {
		return errDesktopRFB
	}
	if _, err := conn.Write([]byte{2}); err != nil {
		return err
	}
	var challenge [16]byte
	if _, err := io.ReadFull(conn, challenge[:]); err != nil {
		return err
	}
	var key [8]byte
	copy(key[:], password)
	for i, value := range key {
		key[i] = bits.Reverse8(value)
	}
	// VncAuth's legacy cipher is used only over the private guest transport.
	// The external display uses authenticated HTTPS/WSS.
	cipher, err := des.NewCipher(key[:])
	if err != nil {
		return err
	}
	cipher.Encrypt(challenge[:8], challenge[:8])
	cipher.Encrypt(challenge[8:], challenge[8:])
	if _, err := conn.Write(challenge[:]); err != nil {
		return err
	}
	var result [4]byte
	if _, err := io.ReadFull(conn, result[:]); err != nil || result != [4]byte{} {
		return errDesktopRFB
	}
	return nil
}

func desktopViewerHandshake(socket *websocket.Conn) error {
	expect := func(value string) error {
		kind, data, err := socket.ReadMessage()
		if err != nil || kind != websocket.BinaryMessage || string(data) != value {
			return errDesktopRFB
		}
		return nil
	}
	if err := socket.WriteMessage(websocket.BinaryMessage, []byte(desktopRFBVersion)); err != nil {
		return err
	}
	if err := expect(desktopRFBVersion); err != nil {
		return err
	}
	if err := socket.WriteMessage(websocket.BinaryMessage, []byte{1, 1}); err != nil {
		return err
	}
	if err := expect("\x01"); err != nil {
		return err
	}
	// RFB SecurityResult (OK). The relay forwards the next byte, ClientInit.
	return socket.WriteMessage(websocket.BinaryMessage, []byte{0, 0, 0, 0})
}
