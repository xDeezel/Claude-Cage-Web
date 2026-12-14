package workbench

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type WebBrowserTab struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	URL     string `json:"url"`
	Favicon string `json:"favicon,omitempty"`
}

type WebBrowserState struct {
	Active  string          `json:"active"`
	Back    bool            `json:"back"`
	Forward bool            `json:"forward"`
	Tabs    []WebBrowserTab `json:"tabs"`
}

type WebBrowserCredentials struct {
	Password     string  `json:"password"`
	DisplayScale float64 `json:"display_scale"`
	DynamicScale bool    `json:"dynamic_scale"`
	PixelWheel   bool    `json:"pixel_wheel"`
	DesktopMode  bool    `json:"desktop_mode,omitempty"`
}

type WebBrowserAction struct {
	Action string  `json:"action"`
	ID     string  `json:"id,omitempty"`
	URL    string  `json:"url,omitempty"`
	Text   string  `json:"text,omitempty"`
	Width  int     `json:"width,omitempty"`
	Height int     `json:"height,omitempty"`
	Scale  float64 `json:"scale,omitempty"`
	X      int     `json:"x,omitempty"`
	Y      int     `json:"y,omitempty"`
	DeltaX int     `json:"deltaX,omitempty"`
	DeltaY int     `json:"deltaY,omitempty"`
}

type WebBrowserReply struct {
	Handled bool    `json:"handled,omitempty"`
	Scale   float64 `json:"scale,omitempty"`
}

var (
	webBrowserTabID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	webFavicon      = regexp.MustCompile(`^data:image/png;base64,[A-Za-z0-9+/]+={0,2}$`)
	webNumericLabel = regexp.MustCompile(`^(?:[0-9]+|0x[0-9a-f]*)$`)
	webDNSName      = regexp.MustCompile(`^[a-z0-9.-]+$`)
)

func webBrowserURL(value string) bool {
	if len(value) > 4096 || strings.ContainsAny(value, "\\") {
		return false
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		(u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		return ip.Zone() == "" && ip.IsGlobalUnicast() && !ip.IsPrivate() &&
			!netip.MustParsePrefix("100.64.0.0/10").Contains(ip)
	}
	dot := strings.LastIndexByte(host, '.')
	return dot > 0 && dot < len(host)-1 && !webNumericLabel.MatchString(host[dot+1:]) &&
		!strings.HasSuffix(host, ".localhost") && !strings.HasSuffix(host, ".local") &&
		webDNSName.MatchString(host)
}

func decodeWebBrowserState(data []byte) (WebBrowserState, error) {
	var snapshot struct {
		Active  string `json:"active"`
		Back    bool   `json:"back"`
		Forward bool   `json:"forward"`
		Tabs    []struct {
			WebBrowserTab
			Kind  string `json:"kind"`
			Login bool   `json:"login"`
		} `json:"tabs"`
	}
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return WebBrowserState{}, errors.New("invalid Cage browser state")
	}
	state := WebBrowserState{Tabs: []WebBrowserTab{}}
	for _, source := range snapshot.Tabs {
		if source.Kind != "web" || source.Login || !webBrowserTabID.MatchString(source.ID) {
			continue
		}
		tab := source.WebBrowserTab
		if !webBrowserURL(tab.URL) && tab.URL != "about:blank" {
			tab.URL = ""
		}
		if len(tab.Favicon) > 8192 || !webFavicon.MatchString(tab.Favicon) {
			tab.Favicon = ""
		}
		state.Tabs = append(state.Tabs, tab)
		if tab.ID == snapshot.Active {
			state.Active, state.Back, state.Forward = tab.ID, snapshot.Back, snapshot.Forward
		}
	}
	return state, nil
}

func (c *controllerClient) webBrowserTabs(ctx context.Context) (WebBrowserState, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+"/api/browser/tabs", nil)
	if err != nil {
		return WebBrowserState{}, err
	}
	response, err := c.client.Do(req)
	if err != nil {
		return WebBrowserState{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return WebBrowserState{}, WebOperationError(response.StatusCode)
	}
	snapshot, err := io.ReadAll(io.LimitReader(response.Body, browserResponseLimit+1))
	if err != nil || len(snapshot) > browserResponseLimit {
		return WebBrowserState{}, errors.New("invalid Cage browser response size")
	}
	return decodeWebBrowserState(snapshot)
}

func (b WebBackend) BrowserTabs(ctx context.Context) (WebBrowserState, error) {
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return WebBrowserState{}, err
	}
	defer c.close()
	return c.webBrowserTabs(ctx)
}

func (a WebBrowserAction) controllerInput() (browserInput, bool) {
	switch a.Action {
	case "new":
		if a.URL == "" {
			return browserInput{URL: "about:blank"}, true
		}
		return browserInput{URL: a.URL}, webBrowserURL(a.URL)
	case "activate", "close", "back", "forward", "reload":
		return browserInput{ID: a.ID}, webBrowserTabID.MatchString(a.ID)
	case "navigate":
		return browserInput{ID: a.ID, URL: a.URL}, webBrowserTabID.MatchString(a.ID) && webBrowserURL(a.URL)
	case "insert-text":
		return browserInput{ID: a.ID, Text: a.Text}, webBrowserTabID.MatchString(a.ID) && len(a.Text) > 0 && len(a.Text) <= 8192
	case "resize":
		return browserInput{Width: a.Width, Height: a.Height, Scale: a.Scale},
			a.Width >= 160 && a.Height >= 240 && a.Width <= 8192 && a.Height <= 8192 && a.Width*a.Height <= 16_000_000 && validDisplayDensity(a.Scale)
	case "wheel":
		input := browserInput{X: a.X, Y: a.Y, DeltaX: a.DeltaX, DeltaY: a.DeltaY}
		return input, validWheel(&input)
	}
	return browserInput{}, false
}

func (b WebBackend) BrowserAction(ctx context.Context, action WebBrowserAction) (WebBrowserReply, error) {
	var reply WebBrowserReply
	input, ok := action.controllerInput()
	if !ok {
		return reply, WebOperationError(http.StatusBadRequest)
	}
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return reply, err
	}
	defer c.close()
	if input.ID != "" {
		state, err := c.webBrowserTabs(ctx)
		if err != nil {
			return reply, err
		}
		found := false
		for _, tab := range state.Tabs {
			found = found || tab.ID == input.ID
		}
		if !found || (action.Action == "insert-text" && state.Active != input.ID) {
			return reply, WebOperationError(http.StatusNotFound)
		}
	}
	// The caller bounds this operation, including Cage's cold tab-open wait.
	c.client.Timeout = 0
	err = c.webCall(ctx, http.MethodPost, "/api/browser/"+action.Action, input, &reply)
	return reply, err
}

func (b WebBackend) BrowserCredentials(ctx context.Context) (WebBrowserCredentials, error) {
	var credentials WebBrowserCredentials
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return credentials, err
	}
	defer c.close()
	err = c.webCall(ctx, http.MethodGet, "/api/vnc-credentials", nil, &credentials)
	return credentials, err
}

func (b WebBackend) OpenBrowserDisplay(ctx context.Context) (*websocket.Conn, error) {
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return nil, err
	}
	defer c.close()
	return c.openWebSocket(ctx, "/api/web-desktop/browser-display")
}

// BrowserEvents emits only tab snapshots and keepalives. Workbench's named
// events can contain clipboard contents or desktop metadata.
func (b WebBackend) BrowserEvents(ctx context.Context, emit func(*WebBrowserState) error) error {
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return err
	}
	defer c.close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+"/api/browser/events", nil)
	if err != nil {
		return err
	}
	// Clone the transport, keeping the private cookie jar and redirect policy.
	transport := c.client.Transport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.ResponseHeaderTimeout = 12 * time.Second
	client := *c.client
	client.Transport, client.Timeout = transport, 0
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return WebOperationError(response.StatusCode)
	}
	return readWebBrowserEvents(response.Body, emit)
}

func readWebBrowserEvents(body io.Reader, emit func(*WebBrowserState) error) error {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), (1<<20)+32)
	named := false
	for scanner.Scan() {
		line := scanner.Bytes()
		switch {
		case len(line) == 0:
			named = false
		case bytes.HasPrefix(line, []byte("event:")):
			named = true
		case len(line) > 0 && line[0] == ':':
			if err := emit(nil); err != nil {
				return err
			}
		case !named && bytes.HasPrefix(line, []byte("data: ")):
			state, err := decodeWebBrowserState(line[6:])
			if err != nil {
				return err
			}
			if err = emit(&state); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}
