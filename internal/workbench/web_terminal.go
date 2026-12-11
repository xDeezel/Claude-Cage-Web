package workbench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// WebBackend exposes only the operations used by cage-web. It never gives
// callers a controller URL, cookie, launch ticket, or arbitrary request method.
type WebBackend struct{ ConfigPath string }

type WebProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type WebTerminal struct {
	ID       string `json:"id"`
	Project  string `json:"project"`
	Kind     string `json:"kind"`
	Closed   bool   `json:"closed"`
	Starting bool   `json:"cli_starting"`
}

type WebDashboard struct {
	Status      WebStatus     `json:"status"`
	Projects    []WebProject  `json:"projects"`
	Terminals   []WebTerminal `json:"terminals"`
	ClaudeReady *int          `json:"claude_ready"`
}

type webCatalog struct {
	Paths       []string `json:"projects"`
	ClaudeReady *int     `json:"claude_ready"`
}

type webTerminalRecord struct {
	WebTerminal
	Workspace string `json:"workspace"`
	HostInput bool   `json:"host_input"`
}

// WebOperationError carries a controller status without its private response.
type WebOperationError int

func (WebOperationError) Error() string { return "Cage operation refused" }

var webTerminalID = regexp.MustCompile(`^[a-f0-9]{16}$`)

func (s *Server) webTerminalCatalog(w http.ResponseWriter) {
	projects, err := s.projectPaths()
	if err != nil {
		requestError(w, err)
		return
	}
	catalog := webCatalog{Paths: []string{}}
	for _, path := range projects {
		if isClientMountPath(path) {
			continue
		}
		if workspace, err := validateWorkspace(path, s.profile); err == nil && workspace == path {
			catalog.Paths = append(catalog.Paths, workspace)
		}
	}
	if accounts, err := s.loadClaudeAccounts(); err == nil {
		ready := 0
		for _, account := range accounts.Accounts {
			if account.Enabled && account.Status == "ready" && !account.CodeUnlinked && !account.browserDraft() {
				ready++
			}
		}
		catalog.ClaudeReady = &ready
	}
	jsonReply(w, catalog)
}

func (c *controllerClient) webCall(ctx context.Context, method, path string, input, output any) error {
	status, err := c.callContext(ctx, method, path, input, output)
	if err != nil {
		return errors.New("local Cage request failed")
	}
	if status != http.StatusOK {
		return WebOperationError(status)
	}
	return nil
}

func (c *controllerClient) webCatalog(ctx context.Context) (webCatalog, error) {
	var catalog webCatalog
	err := c.webCall(ctx, http.MethodGet, "/api/status?view=web-terminals", nil, &catalog)
	return catalog, err
}

func webProject(path string) WebProject {
	digest := sha256.Sum256([]byte(path))
	return WebProject{ID: hex.EncodeToString(digest[:]), Name: filepath.Base(path)}
}

func (t webTerminalRecord) permitted(catalog webCatalog) bool {
	return webTerminalID.MatchString(t.ID) && !t.HostInput &&
		(t.Kind == "" || t.Kind == "shell" || t.Kind == "claude") && slices.Contains(catalog.Paths, t.Workspace)
}

func (c *controllerClient) webTerminals(ctx context.Context, catalog webCatalog) ([]WebTerminal, error) {
	var records []webTerminalRecord
	if err := c.webCall(ctx, http.MethodGet, "/api/terminals", nil, &records); err != nil {
		return nil, err
	}
	terminals := make([]WebTerminal, 0, len(records))
	for _, record := range records {
		if record.permitted(catalog) {
			record.Project = webProject(record.Workspace).ID
			if record.Kind == "" {
				record.Kind = "shell"
			}
			terminals = append(terminals, record.WebTerminal)
		}
	}
	return terminals, nil
}

func (b WebBackend) Dashboard(ctx context.Context) (WebDashboard, error) {
	c, manifest, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return WebDashboard{}, err
	}
	defer c.close()
	status, err := c.webStatus(ctx, manifest)
	view := WebDashboard{Status: status, Projects: []WebProject{}, Terminals: []WebTerminal{}}
	if err != nil || status.AccountLocked {
		return view, err
	}
	catalog, err := c.webCatalog(ctx)
	if err != nil {
		return view, err
	}
	view.ClaudeReady = catalog.ClaudeReady
	for _, path := range catalog.Paths {
		view.Projects = append(view.Projects, webProject(path))
	}
	view.Terminals, err = c.webTerminals(ctx, catalog)
	return view, err
}

func (b WebBackend) CreateTerminal(ctx context.Context, project, kind string) (WebTerminal, error) {
	if kind != "shell" && kind != "claude" {
		return WebTerminal{}, WebOperationError(http.StatusBadRequest)
	}
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return WebTerminal{}, err
	}
	defer c.close()
	catalog, err := c.webCatalog(ctx)
	if err != nil {
		return WebTerminal{}, err
	}
	for _, path := range catalog.Paths {
		if webProject(path).ID != project {
			continue
		}
		// First attachment of a project and Claude account selection may
		// legitimately take longer than a local controller probe.
		createCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
		defer cancel()
		c.client.Timeout = 0
		var terminal webTerminalRecord
		input := terminalRequest{Workspace: path, Kind: kind}
		if kind == "claude" {
			input.ClaudeAccountID = "auto"
		}
		if err := c.webCall(createCtx, http.MethodPost, "/api/terminals", input, &terminal); err != nil {
			return WebTerminal{}, err
		}
		if !terminal.permitted(catalog) {
			return WebTerminal{}, errors.New("unexpected Cage terminal")
		}
		terminal.Project = project
		return terminal.WebTerminal, nil
	}
	return WebTerminal{}, WebOperationError(http.StatusForbidden)
}

// These routes are controller-side operation boundaries. Resolve the current
// terminal once and keep that reference, even if a login handoff reuses its ID.
func (s *Server) authorizedWebTerminal(id string) *terminalSession {
	if !webTerminalID.MatchString(id) {
		return nil
	}
	session := s.terminals.get(id)
	if session == nil {
		return nil
	}
	session.mu.Lock()
	workspace, kind, hostInput := session.workspace, session.kind, session.hostInput
	session.mu.Unlock()
	if hostInput || (kind != "" && kind != "shell" && kind != "claude") ||
		workspace == "" || isClientMountPath(workspace) {
		return nil
	}
	if current, err := s.projectWorkspace(workspace); err != nil || current != workspace {
		return nil
	}
	return session
}

func (s *Server) streamWebTerminal(w http.ResponseWriter, r *http.Request) {
	s.streamTerminalSession(w, r, s.authorizedWebTerminal(r.PathValue("id")))
}

func (s *Server) closeWebTerminal(w http.ResponseWriter, r *http.Request) {
	// Serialize the grant check and archive against project changes and
	// terminal replacement. Do not retain the operation lock for streams.
	if !s.op.TryLock() {
		http.Error(w, "Cage operation in progress", http.StatusConflict)
		return
	}
	defer s.op.Unlock()
	terminal := s.authorizedWebTerminal(r.PathValue("id"))
	if terminal == nil {
		http.NotFound(w, r)
		return
	}
	if r.Context().Err() != nil {
		http.Error(w, "Request canceled", http.StatusRequestTimeout)
		return
	}
	s.closeTerminalSession(w, terminal, func(id string) error {
		return s.setSessionArchivedLocked(id, true, nil)
	})
}

func (b WebBackend) CloseTerminal(ctx context.Context, id string) error {
	if !webTerminalID.MatchString(id) {
		return WebOperationError(http.StatusNotFound)
	}
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return err
	}
	defer c.close()
	return c.webCall(ctx, http.MethodDelete, "/api/web-terminals/"+id, nil, nil)
}

type WebReplayCursor struct {
	After      string
	Generation string
	Lease      string
}

func (b WebBackend) OpenTerminal(ctx context.Context, id string, cursor WebReplayCursor) (*websocket.Conn, error) {
	if !webTerminalID.MatchString(id) {
		return nil, WebOperationError(http.StatusNotFound)
	}
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return nil, err
	}
	defer c.close()
	query := url.Values{"replay": {"1"}}
	if cursor.After != "" {
		query.Set("after", cursor.After)
		query.Set("generation", cursor.Generation)
		query.Set("lease", cursor.Lease)
	}
	return c.openWebSocket(ctx, "/api/web-terminals/"+id+"/stream?"+query.Encode())
}

// Callers construct fixed controller paths and encode individual parameters.
func (c *controllerClient) openWebSocket(ctx context.Context, path string) (*websocket.Conn, error) {
	origin, err := url.Parse(c.origin)
	if err != nil {
		return nil, err
	}
	headers := http.Header{"Origin": {c.origin}}
	for _, cookie := range c.client.Jar.Cookies(origin) {
		headers.Add("Cookie", cookie.String())
	}
	// Gorilla bounds the handshake with a deadline. Close the transport on
	// cancellation as well, even after TCP dial has completed.
	var stopHandshake func() bool
	dialer := websocket.Dialer{
		HandshakeTimeout: 5 * time.Second,
		NetDialContext: func(dialContext context.Context, network, address string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(dialContext, network, address)
			if err == nil {
				stopHandshake = context.AfterFunc(ctx, func() { _ = conn.Close() })
			}
			return conn, err
		},
	}
	ws, response, err := dialer.DialContext(ctx, "ws"+strings.TrimPrefix(c.origin, "http")+path, headers)
	if stopHandshake != nil && !stopHandshake() && ws != nil {
		_ = ws.Close()
		return nil, context.Canceled
	}
	if err != nil && response != nil {
		response.Body.Close()
		return nil, WebOperationError(response.StatusCode)
	}
	return ws, err
}
