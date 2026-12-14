package workbench

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/containerenv"
	"github.com/gorilla/websocket"
)

type WebDesktopLaunch struct {
	App     string `json:"app"`
	Project string `json:"project,omitempty"`
}

func (b WebBackend) OpenDesktopDisplay(ctx context.Context, control bool) (*websocket.Conn, error) {
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return nil, err
	}
	defer c.close()
	mode := "view"
	if control {
		mode = "control"
	}
	return c.openWebSocket(ctx, "/api/web-desktop/display?mode="+mode)
}

func (b WebBackend) LaunchDesktopApp(ctx context.Context, input WebDesktopLaunch) error {
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return err
	}
	defer c.close()
	c.client.Timeout = 0
	return c.webCall(ctx, http.MethodPost, "/api/web-desktop/launch", input, nil)
}

func (b WebBackend) DesktopFile(ctx context.Context, method, project, name string, body io.Reader, length int64) (*http.Response, error) {
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return nil, err
	}
	defer c.close()
	if !validDesktopProject(project) || !desktopFileName(name) || (method != http.MethodGet && method != http.MethodPost) {
		return nil, WebOperationError(http.StatusBadRequest)
	}
	endpoint := c.origin + "/api/web-desktop/files/" + project + "?" + url.Values{"name": {name}}.Encode()
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	if method == http.MethodPost {
		req.Header.Set("Origin", c.origin)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.ContentLength = length
	}
	c.client.Timeout = 0
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		resp.Body.Close()
		return nil, WebOperationError(resp.StatusCode)
	}
	return resp, nil
}

func validDesktopProject(id string) bool {
	return len(id) == 64 && strings.Trim(id, "0123456789abcdef") == ""
}

func (s *Server) desktopProject(id string) (string, error) {
	if !validDesktopProject(id) {
		return "", WebOperationError(http.StatusBadRequest)
	}
	paths, err := s.projectPaths()
	if err != nil {
		return "", err
	}
	for _, path := range paths {
		if !isClientMountPath(path) && webProject(path).ID == id {
			if current, err := s.projectWorkspace(path); err == nil && current == path {
				return current, nil
			}
			break
		}
	}
	return "", WebOperationError(http.StatusForbidden)
}

func (s *Server) webDesktopReady() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ready && s.credentials.DesktopViewPassword != "" && containerenv.Configured(s.profile)
}

func (s *Server) webDesktopLaunch(w http.ResponseWriter, r *http.Request) {
	if !s.webDesktopReady() {
		http.Error(w, "XFCE desktop unavailable", http.StatusConflict)
		return
	}
	var input WebDesktopLaunch
	if !readJSON(w, r, &input, 4096) {
		return
	}
	if err := s.launchDesktopApp(r.Context(), input); err != nil {
		requestError(w, err)
		return
	}
	jsonReply(w, map[string]bool{"ok": true})
}

func (s *Server) launchDesktopApp(ctx context.Context, input WebDesktopLaunch) error {
	args := []string{"/usr/local/libexec/workbench-xfce-launch"}
	switch input.App {
	case "browser":
		args = append(args, "/usr/local/libexec/workbench-focus-browser")
	case "settings":
		_, err := s.browserAction(ctx, "settings", &browserInput{})
		return err
	case "shell", "claude", "files", "editor":
		workspace, err := s.desktopProject(input.Project)
		if err != nil {
			return err
		}
		if input.App == "editor" {
			_, err = s.browserAction(ctx, "editor", &browserInput{Workspace: workspace})
			return err
		}
		workspace, err = s.connectProject(workspace, false)
		if err != nil {
			return err
		}
		if input.App == "files" {
			args = append(args, "/usr/bin/thunar", guestPath(workspace))
			break
		}
		s.mu.Lock()
		command := claudeTerminalCommand(s.preferences)
		s.mu.Unlock()
		script := terminalScript(guestPath(workspace), input.App, command, "")
		if input.App == "claude" {
			selection, err := s.selectTerminalClaudeAccount(command, "auto", false, workspace)
			if err != nil {
				return err
			}
			if err := s.checkCLIAccountUse(selection, false); err != nil {
				return err
			}
			if selection.ID != "" {
				if selection.Subject == "" || !validClaudeGuestID(selection.GuestID) {
					return fmt.Errorf("selected Claude account is unavailable")
				}
				script = managedClaudeTerminalScript(guestPath(workspace), command, selection.GuestID, selection.Subject, false, "")
			}
		}
		args = append(args, "/usr/bin/xfce4-terminal", "--disable-server", "--execute", "/bin/bash", "-c", script)
	default:
		return WebOperationError(http.StatusBadRequest)
	}
	// The guest's systemd owns GUI processes independently of the SSH call.
	// Its existing cgroup and network gate apply to every launched program.
	prefix := "sudo /usr/bin/systemd-run --quiet --collect --expand-environment=no --uid=cage --working-directory=/home/cage --property=PartOf=browser-window-manager.service -- "
	_, err := s.guest(ctx, prefix+shellescape.QuoteCommand(args))
	return err
}
