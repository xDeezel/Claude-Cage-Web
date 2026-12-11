package workbench

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWebBrowserActionScope(t *testing.T) {
	for _, address := range []string{
		"https://example.org/a", "http://192.0.2.1:8080/", "https://[2001:db8::1]/",
	} {
		if _, ok := (WebBrowserAction{Action: "navigate", URL: address, ID: "tab"}).controllerInput(); !ok {
			t.Errorf("valid HTTPS/HTTP navigation rejected: %s", address)
		}
	}
	for _, address := range []string{
		"file:///tmp/file", "javascript:alert(1)", "https://user:pass@example.org",
		"http://localhost:18500", "http://127.0.0.1:18500", "http://127.1:18500",
		"http://0x7f.1:18500", "http://１２７.０.０.１:18500", "http://[::ffff:127.0.0.1]:18500", "http://192.168.1.1",
		"http://example.org\\@localhost", "http://device.local",
	} {
		if _, ok := (WebBrowserAction{Action: "navigate", URL: address, ID: "tab"}).controllerInput(); ok {
			t.Errorf("unexpected navigation accepted: %s", address)
		}
	}
	for _, action := range []string{"cookies", "editor", "settings", "extensions", "/api/account", "login-open"} {
		if _, ok := (WebBrowserAction{Action: action}).controllerInput(); ok {
			t.Errorf("non-web action accepted: %s", action)
		}
	}
	input, ok := (WebBrowserAction{Action: "new"}).controllerInput()
	if !ok || input.URL != "about:blank" {
		t.Fatal("new tab did not use a fixed blank page")
	}
}

func TestWebBrowserEventsRevealOnlyOrdinaryTabs(t *testing.T) {
	input := `event: clipboard
data: {"text":"private clipboard"}

: heartbeat

data: {"active":"valid","back":true,"downloads":[{"path":"/private"}],"tabs":[{"id":"valid","kind":"web","title":"Example","url":"https://example.org","favicon":"https://example.org/icon","workspace":"/host/folder"},{"id":"login","kind":"web","login":true,"url":"https://example.org"},{"id":"editor","kind":"editor"},{"id":"unsafe","kind":"web","url":"http://127.0.0.1:18500"}]}

`
	var events []string
	err := readWebBrowserEvents(strings.NewReader(input), func(state *WebBrowserState) error {
		if state == nil {
			events = append(events, "heartbeat")
			return nil
		}
		data, err := json.Marshal(state)
		events = append(events, string(data))
		return err
	})
	if err != nil || len(events) != 2 || events[0] != "heartbeat" ||
		!strings.Contains(events[1], `"active":"valid"`) ||
		strings.Contains(events[1], "private") || strings.Contains(events[1], "login") ||
		strings.Contains(events[1], "editor") || strings.Contains(events[1], "18500") ||
		strings.Contains(events[1], "/host/") || strings.Contains(events[1], "/icon") {
		t.Fatalf("unexpected stream projection: %v, %v", events, err)
	}
}
