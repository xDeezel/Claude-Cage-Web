package workbench

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

func (s *Server) vnc(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	ready := s.ready
	s.mu.Unlock()
	if !ready {
		http.Error(w, "环境尚未就绪", 409)
		return
	}
	release, err := s.browserViews.acquire(s.changeBrowserVisibility)
	if err != nil {
		requestError(w, err)
		return
	}
	defer release()
	if !containerenv.Configured(s.profile) {
		// The browser listens on its guest's loopback. Use this profile's
		// SSH connection even when another VM still forwards the old host port.
		s.streamVNCOverSSH(w, r, "-T", "-W", "127.0.0.1:15900", s.sshTarget())
		return
	}
	remote, err := s.dialContainerDisplay(r.Context())
	if err != nil {
		if err == WebOperationError(http.StatusConflict) {
			http.Error(w, "容器画面连接尚未就绪", http.StatusConflict)
		} else {
			http.Error(w, "画面连接暂时不可用", http.StatusBadGateway)
		}
		return
	}
	defer remote.Close()
	s.streamVNC(w, r, remote, remote, func() { _ = remote.Close() })
}

func (s *Server) dialContainerDisplay(ctx context.Context) (net.Conn, error) {
	environment, err := containerenv.Load(s.profile)
	if err != nil {
		return nil, err
	}
	state, err := environment.State(ctx)
	if err != nil || !state.Ready {
		return nil, WebOperationError(http.StatusConflict)
	}
	return (&net.Dialer{Timeout: 6 * time.Second}).DialContext(ctx, "tcp", state.VNCAddress)
}

func (s *Server) streamVNCOverSSH(w http.ResponseWriter, r *http.Request, args ...string) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	cmd := s.sshCommand(ctx, args...)
	cmd.WaitDelay = 2 * time.Second
	reader, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, "无法连接应用画面", 502)
		return
	}
	defer reader.Close()
	writer, err := cmd.StdinPipe()
	if err != nil {
		http.Error(w, "无法连接应用画面", 502)
		return
	}
	defer writer.Close()
	if err = cmd.Start(); err != nil {
		http.Error(w, "无法连接应用画面", 502)
		return
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	s.streamVNC(w, r, reader, writer, func() { cancel(); _ = writer.Close(); _ = reader.Close() })
}

func (s *Server) streamVNC(w http.ResponseWriter, r *http.Request, reader io.Reader, writer io.Writer, closeTransport func()) {
	s.streamVNCWithHandshake(w, r, reader, writer, closeTransport, nil)
}

func (s *Server) streamVNCWithHandshake(w http.ResponseWriter, r *http.Request, reader io.Reader, writer io.Writer, closeTransport func(), handshake func(*websocket.Conn) error) {
	var once sync.Once
	closeRemote := func() { once.Do(closeTransport) }
	defer closeRemote()
	ws, e := s.upgrade(w, r)
	if e != nil {
		return
	}
	defer ws.Close()
	ws.SetReadLimit(4 << 20)
	if handshake != nil {
		_ = ws.SetReadDeadline(time.Now().Add(8 * time.Second))
		_ = ws.SetWriteDeadline(time.Now().Add(8 * time.Second))
		stop := context.AfterFunc(r.Context(), func() { _ = ws.Close(); closeRemote() })
		err := handshake(ws)
		stop()
		if err != nil {
			return
		}
		_ = ws.SetReadDeadline(time.Time{})
	}
	closeStreams := func() { _ = ws.Close(); closeRemote() }
	stop := context.AfterFunc(r.Context(), closeStreams)
	done := make(chan struct{})
	// A menu capture can briefly pause the guest while pointer events continue.
	// Bound both count and bytes; four tiny mouse packets must not tear down a
	// healthy display. No protocol bytes are discarded or reordered.
	input := make(chan []byte, 64)
	var queuedBytes atomic.Int64
	written := make(chan struct{})
	defer func() {
		stop()
		closeStreams()
		close(input)
		<-done
		<-written
	}()
	// Keep reading WebSocket close/control frames even while the guest stops
	// accepting input. Overflow closes this display connection without dropping
	// bytes into an otherwise live RFB stream.
	go func() {
		defer close(written)
		defer closeStreams()
		for data := range input {
			if _, err := writer.Write(data); err != nil {
				return
			}
			queuedBytes.Add(-int64(len(data)))
		}
	}()
	go func() {
		defer close(done)
		defer ws.Close()
		b := make([]byte, 64<<10)
		for {
			n, e := reader.Read(b)
			if n > 0 {
				_ = ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if ws.WriteMessage(websocket.BinaryMessage, b[:n]) != nil {
					return
				}
			}
			if e != nil {
				return
			}
		}
	}()
	for {
		kind, b, e := ws.ReadMessage()
		if e != nil {
			return
		}
		if kind == websocket.BinaryMessage {
			if queuedBytes.Add(int64(len(b))) > 8<<20 {
				diagnostics.Log("warn", "display-transport", "input byte limit reached")
				return
			}
			// Allow short input bursts to drain. A stalled guest still has a
			// bounded queue and cannot hide a client disconnect indefinitely.
			timer := time.NewTimer(3 * time.Second)
			select {
			case input <- b:
				timer.Stop()
			case <-r.Context().Done():
				timer.Stop()
				return
			case <-timer.C:
				diagnostics.Log("warn", "display-transport", "input stalled: bounded queue did not drain")
				return
			}
		}
	}
}
