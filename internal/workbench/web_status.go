package workbench

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
)

// WebStatus is the read-only projection used by the standalone web client.
// Controller credentials, account details and job contents stay on the host.
type WebStatus struct {
	Version          string `json:"version"`
	Runtime          string `json:"runtime"`
	AccountExists    bool   `json:"account_exists"`
	AccountLocked    bool   `json:"account_locked"`
	Running          bool   `json:"running"`
	EnvironmentReady *bool  `json:"ready"`
	NetworkOpen      *bool  `json:"network_open"`
	NetworkPaused    bool   `json:"network_paused"`
}

// openWebController establishes a normal local session against an existing
// workload. It neither starts the workload nor requests trusted desktop access.
func openWebController(ctx context.Context, configPath string) (*controllerClient, RemoteEntry, error) {
	var manifest RemoteEntry
	controller, err := connectControllerContext(ctx, filepath.Dir(configPath))
	if err != nil {
		return nil, manifest, err
	}
	entry, err := url.Parse(controller.launch.URL)
	if err != nil {
		controller.close()
		return nil, manifest, err
	}
	if err = controller.webCall(ctx, http.MethodPost, "/api/session", map[string]string{"token": entry.Fragment}, nil); err != nil {
		controller.close()
		return nil, manifest, err
	}
	err = controller.webCall(ctx, http.MethodGet, "/api/remote/manifest", nil, &manifest)
	if err != nil || manifest.APIProtocol != remoteAPIProtocol || !remoteInstanceID.MatchString(manifest.InstanceID) {
		controller.close()
		return nil, manifest, errors.New("Cage workload manifest unavailable")
	}
	return controller, manifest, nil
}

func (controller *controllerClient) webStatus(ctx context.Context, manifest RemoteEntry) (WebStatus, error) {
	view := WebStatus{Version: manifest.Version, Runtime: manifest.Runtime}
	var account struct {
		Exists            bool `json:"exists"`
		Unlocked          bool `json:"unlocked"`
		BackgroundRunning bool `json:"background_running"`
	}
	status, err := controller.callContext(ctx, http.MethodGet, "/api/account", nil, &account)
	if err != nil || status != http.StatusOK {
		return view, errors.New("Cage account status unavailable")
	}
	view.AccountExists = account.Exists
	view.AccountLocked = !account.Unlocked
	view.Running = account.BackgroundRunning
	if view.AccountLocked {
		return view, nil
	}

	var runtimeStatus struct {
		Ready         *bool `json:"ready"`
		Running       bool  `json:"vm_running"`
		NetworkOpen   *bool `json:"network_open"`
		NetworkPaused bool  `json:"network_paused"`
	}
	status, err = controller.callContext(ctx, http.MethodGet, cliStatusPath, nil, &runtimeStatus)
	if status == http.StatusLocked && err == nil {
		view.AccountLocked = true
		return view, nil
	}
	if err != nil || status != http.StatusOK {
		return view, errors.New("Cage runtime status unavailable")
	}
	view.Running = runtimeStatus.Running
	view.EnvironmentReady = runtimeStatus.Ready
	view.NetworkOpen = runtimeStatus.NetworkOpen
	view.NetworkPaused = runtimeStatus.NetworkPaused
	return view, nil
}
