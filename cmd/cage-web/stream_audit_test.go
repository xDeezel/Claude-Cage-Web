package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/workbench"
	"github.com/gorilla/websocket"
)

const auditSocketPath = "/api/terminals/" + testTerminal + "/stream"

func auditOwner(t *testing.T, f webFixture) (*http.Client, string) {
	t.Helper()
	client := f.client(t)
	csrf := f.login(t, client)
	f.call(t, client, "POST", "/api/terminals", `{"project":"`+testProject+`","kind":"shell"}`, f.URL, csrf, 201)
	return client, csrf
}

func TestWebIdleAndLostConnection(t *testing.T) {
	if os.Getenv("CAGE_WEB_SOAK") != "1" {
		t.Skip("set CAGE_WEB_SOAK=1 for the production-timeout test")
	}
	t.Run("idle with pong", func(t *testing.T) {
		t.Parallel()
		f := startWebTest(t, time.Hour)
		client, _ := auditOwner(t, f)
		ws := f.socket(t, client, auditSocketPath, f.URL, 101)
		readFrame(t, ws, websocket.TextMessage, "replay")
		readFrame(t, ws, websocket.BinaryMessage, "ready")
		_ = ws.SetReadDeadline(time.Now().Add(85 * time.Second))
		pings := atomic.Int32{}
		pong := ws.PingHandler()
		ws.SetPingHandler(func(data string) error {
			pings.Add(1)
			return pong(data)
		})
		result := make(chan error, 1)
		go func() {
			kind, data, err := ws.ReadMessage()
			if err == nil && (kind != websocket.BinaryMessage || string(data) != "after-idle") {
				err = fmt.Errorf("unexpected output frame %d", kind)
			}
			result <- err
		}()
		start := time.Now()
		time.Sleep(65 * time.Second)
		writeFrame(t, ws, map[string]string{"type": "input", "data": "after-idle"})
		if err := <-result; err != nil || pings.Load() < 3 {
			t.Fatalf("idle relay failed: pings=%d, err=%v", pings.Load(), err)
		}
		t.Logf("bidirectional transfer after %.2f seconds without user input; %d pings", time.Since(start).Seconds(), pings.Load())
	})
	t.Run("missing pong", func(t *testing.T) {
		t.Parallel()
		f := startWebTest(t, time.Hour)
		client, _ := auditOwner(t, f)
		ws := f.socket(t, client, auditSocketPath, f.URL, 101)
		readFrame(t, ws, websocket.TextMessage, "replay")
		readFrame(t, ws, websocket.BinaryMessage, "ready")
		ws.SetPingHandler(func(string) error { return nil })
		start := time.Now()
		_ = ws.SetReadDeadline(start.Add(65 * time.Second))
		_, _, err := ws.ReadMessage()
		elapsed := time.Since(start)
		if err == nil || elapsed < 45*time.Second || elapsed > 57*time.Second {
			t.Fatalf("expected heartbeat timeout, elapsed=%s err=%v", elapsed, err)
		}
		t.Logf("unresponsive browser disconnected after %.2f seconds", elapsed.Seconds())
	})
}

type pendingDialBackend struct {
	*terminalFixture
	calls    atomic.Int32
	started  chan struct{}
	canceled chan struct{}
	unblock  chan struct{}
}

func (b *pendingDialBackend) OpenTerminal(ctx context.Context, id string, cursor workbench.WebReplayCursor) (*websocket.Conn, error) {
	if b.calls.Add(1) == 1 {
		close(b.started)
		<-ctx.Done()
		close(b.canceled)
		if b.unblock != nil {
			<-b.unblock
		}
		return nil, ctx.Err()
	}
	return b.terminalFixture.OpenTerminal(ctx, id, cursor)
}

func auditWait(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(4 * time.Second):
		t.Fatalf("waiting for %s", label)
	}
}

func TestWebDisconnectCancelsPendingUpstream(t *testing.T) {
	b := &pendingDialBackend{terminalFixture: newTerminalFixture(t), started: make(chan struct{}), canceled: make(chan struct{})}
	f := webFixture{startWebBackend(t, time.Hour, b), b.terminalFixture}
	client, _ := auditOwner(t, f)
	ws := f.socket(t, client, auditSocketPath, f.URL, 101)
	auditWait(t, b.started, "upstream dial")
	_ = ws.Close()
	auditWait(t, b.canceled, "browser cancellation reaching upstream")
}

func TestWebCompetingTakeoversWaitForRelayAndRejectRevokedOwner(t *testing.T) {
	b := &pendingDialBackend{terminalFixture: newTerminalFixture(t), started: make(chan struct{}), canceled: make(chan struct{}), unblock: make(chan struct{})}
	var once sync.Once
	unblock := func() { once.Do(func() { close(b.unblock) }) }
	defer unblock()
	f := webFixture{startWebBackend(t, time.Hour, b), b.terminalFixture}
	owner, _ := auditOwner(t, f)
	old := f.socket(t, owner, auditSocketPath, f.URL, 101)
	auditWait(t, b.started, "old upstream dial")
	revoked := f.client(t)
	csrf := f.login(t, revoked)
	first := f.socket(t, revoked, auditSocketPath+"?takeover=1", f.URL, 101)
	auditWait(t, b.canceled, "old owner revocation")
	winner := f.client(t)
	f.login(t, winner)
	second := f.socket(t, winner, auditSocketPath+"?takeover=1", f.URL, 101)
	f.call(t, revoked, "POST", "/api/logout", `{}`, f.URL, csrf, 204)
	readClose(t, first, closeUnauthorized)
	if n := b.calls.Load(); n != 1 {
		t.Fatalf("a contender dialed before the old relay drained: %d", n)
	}
	unblock()
	readClose(t, old, closeOccupied)
	readFrame(t, second, websocket.TextMessage, "replay")
	readFrame(t, second, websocket.BinaryMessage, "ready")
	writeFrame(t, second, map[string]string{"type": "input", "data": "winner"})
	readFrame(t, second, websocket.BinaryMessage, "winner")
	if n := b.calls.Load(); n != 2 {
		t.Fatalf("expected one replacement dial, got %d calls", n)
	}
}

func TestWebRejectsInvalidAndOversizedFrames(t *testing.T) {
	for _, test := range []struct {
		name string
		kind int
		text string
		code int
	}{
		{"malformed JSON", websocket.TextMessage, "{", websocket.ClosePolicyViolation},
		{"binary input", websocket.BinaryMessage, "text", websocket.ClosePolicyViolation},
		{"oversized frame", websocket.TextMessage, strings.Repeat("a", (256<<10)+1), websocket.CloseMessageTooBig},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := startWebTest(t, time.Hour)
			client, _ := auditOwner(t, f)
			ws := f.socket(t, client, auditSocketPath, f.URL, 101)
			readFrame(t, ws, websocket.TextMessage, "replay")
			readFrame(t, ws, websocket.BinaryMessage, "ready")
			if err := ws.WriteMessage(test.kind, []byte(test.text)); err != nil {
				t.Fatal(err)
			}
			readClose(t, ws, test.code)
		})
	}
}

type auditMultiBackend struct {
	*terminalFixture
}

func (b auditMultiBackend) OpenTerminal(ctx context.Context, _ string, cursor workbench.WebReplayCursor) (*websocket.Conn, error) {
	return b.terminalFixture.OpenTerminal(ctx, testTerminal, cursor)
}

func TestWebSmallProfileResourceUse(t *testing.T) {
	terminal := newTerminalFixture(t)
	f := webFixture{startWebBackend(t, time.Hour, auditMultiBackend{terminal}), terminal}
	client, _ := auditOwner(t, f)
	sample := func() (uint64, int) {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc, runtime.NumGoroutine()
	}
	baseHeap, baseGoroutines := sample()
	clients := make([]*websocket.Conn, 0, 4)
	for index := range 4 {
		path := fmt.Sprintf("/api/terminals/%016x/stream", index)
		ws := f.socket(t, client, path, f.URL, 101)
		readFrame(t, ws, websocket.TextMessage, "replay")
		readFrame(t, ws, websocket.BinaryMessage, "ready")
		clients = append(clients, ws)
	}
	start := time.Now()
	for range 60 {
		f.call(t, client, "GET", "/api/dashboard", "", "", "", 200)
	}
	elapsed := time.Since(start)
	activeHeap, activeGoroutines := sample()
	for _, ws := range clients {
		_ = ws.Close()
	}
	deadline := time.Now().Add(3 * time.Second)
	for runtime.NumGoroutine() > baseGoroutines+2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	endHeap, endGoroutines := sample()
	t.Logf("heap %.2f → %.2f → %.2f MiB; goroutines %d → %d → %d; 60 dashboard requests in %s",
		float64(baseHeap)/(1<<20), float64(activeHeap)/(1<<20), float64(endHeap)/(1<<20),
		baseGoroutines, activeGoroutines, endGoroutines, elapsed)
	if endGoroutines > baseGoroutines+2 {
		t.Fatal("terminal goroutines did not return to baseline")
	}
}

type slowOutputBackend struct {
	*terminalFixture
	server *httptest.Server
}

func (b slowOutputBackend) OpenTerminal(ctx context.Context, _ string, _ workbench.WebReplayCursor) (*websocket.Conn, error) {
	ws, _, err := websocket.DefaultDialer.DialContext(ctx, "ws"+strings.TrimPrefix(b.server.URL, "http"), nil)
	return ws, err
}

func TestWebSlowReaderReleasesUpstream(t *testing.T) {
	ended := make(chan error, 1)
	send := make(chan struct{})
	var once sync.Once
	start := func() { once.Do(func() { close(send) }) }
	defer start()
	flood := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrader := websocket.Upgrader{}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			ended <- err
			return
		}
		defer ws.Close()
		<-send
		tcp := ws.UnderlyingConn().(*net.TCPConn)
		_ = tcp.SetWriteBuffer(32 << 10)
		_ = ws.SetWriteDeadline(time.Now().Add(12 * time.Second))
		data := make([]byte, 64<<10)
		for range 256 {
			if err := ws.WriteMessage(websocket.BinaryMessage, data); err != nil {
				ended <- err
				return
			}
		}
		ended <- nil
	}))
	t.Cleanup(flood.Close)
	terminal := newTerminalFixture(t)
	f := webFixture{startWebBackend(t, time.Hour, slowOutputBackend{terminal, flood}), terminal}
	client, _ := auditOwner(t, f)
	ws := f.socket(t, client, auditSocketPath, f.URL, 101)
	tcp := ws.UnderlyingConn().(interface{ NetConn() net.Conn }).NetConn().(*net.TCPConn)
	if err := tcp.SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	since := time.Now()
	start()
	select {
	case err := <-ended:
		if elapsed := time.Since(since); err == nil || elapsed < 4*time.Second {
			t.Fatalf("test did not exercise the write deadline: elapsed=%s, err=%v", elapsed, err)
		}
		t.Logf("slow browser released upstream after %.2f seconds", time.Since(since).Seconds())
	case <-time.After(9 * time.Second):
		t.Fatal("slow browser did not release upstream within the write budget")
	}
}

func TestWebFailedUpstreamReleasesLease(t *testing.T) {
	f := startWebTest(t, time.Hour)
	client := f.client(t)
	csrf := f.login(t, client)
	unavailable := f.socket(t, client, auditSocketPath, f.URL, 101)
	readClose(t, unavailable, closeUnavailable)
	f.call(t, client, "POST", "/api/terminals", `{"project":"`+testProject+`","kind":"shell"}`, f.URL, csrf, 201)
	next := f.socket(t, client, auditSocketPath, f.URL, 101)
	readFrame(t, next, websocket.TextMessage, "replay")
}

func TestWebExpiredContenderNeverAcquiresTerminal(t *testing.T) {
	b := &pendingDialBackend{terminalFixture: newTerminalFixture(t), started: make(chan struct{}), canceled: make(chan struct{}), unblock: make(chan struct{})}
	defer close(b.unblock)
	f := webFixture{startWebBackend(t, 2*time.Second, b), b.terminalFixture}
	owner, _ := auditOwner(t, f)
	_ = f.socket(t, owner, auditSocketPath, f.URL, 101)
	auditWait(t, b.started, "old upstream dial")
	contender := f.client(t)
	f.login(t, contender)
	queued := f.socket(t, contender, auditSocketPath+"?takeover=1", f.URL, 101)
	auditWait(t, b.canceled, "takeover cancellation")
	readClose(t, queued, closeUnauthorized)
	if n := b.calls.Load(); n != 1 {
		t.Fatalf("expired contender opened an upstream: %d calls", n)
	}
}
