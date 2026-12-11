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
	Version          string
	Runtime          string
	AccountExists    bool
	AccountLocked    bool
	Running          bool
	EnvironmentReady *bool
	NetworkOpen      *bool
	NetworkPaused    bool
}

// ReadWebStatus opens a normal local controller session against an existing
// workload. It neither starts the workload nor requests trusted desktop access.
func ReadWebStatus(ctx context.Context, configPath string) (WebStatus, error) {
	var view WebStatus
	controller, err := connectController(filepath.Dir(configPath))
	if err != nil {
		return view, err
	}
	defer controller.close()
	entry, err := url.Parse(controller.launch.URL)
	if err != nil {
		return view, err
	}
	status, err := controller.callContext(ctx, http.MethodPost, "/api/session", map[string]string{"token": entry.Fragment}, nil)
	if err != nil || status != http.StatusOK {
		return view, errors.New("could not establish a local Cage session")
	}
	var manifest RemoteEntry
	status, err = controller.callContext(ctx, http.MethodGet, "/api/remote/manifest", nil, &manifest)
	if err != nil || status != http.StatusOK || manifest.APIProtocol != remoteAPIProtocol || !remoteInstanceID.MatchString(manifest.InstanceID) {
		return view, errors.New("Cage workload manifest unavailable")
	}
	view.Version = manifest.Version
	view.Runtime = manifest.Runtime

	var account struct {
		Exists            bool `json:"exists"`
		Unlocked          bool `json:"unlocked"`
		BackgroundRunning bool `json:"background_running"`
	}
	status, err = controller.callContext(ctx, http.MethodGet, "/api/account", nil, &account)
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
