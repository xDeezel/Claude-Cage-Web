package workbench

import (
	"context"
	"net/http"
)

func (b WebBackend) SetWebAccountLock(ctx context.Context, lock bool, password string) error {
	action := "lock"
	if !lock {
		action = "unlock"
	}
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return err
	}
	defer c.close()
	return c.webCall(ctx, http.MethodPost, "/api/account/"+action, map[string]string{"password": password}, nil)
}

func (b WebBackend) SetWebGuestTheme(ctx context.Context, variant string) (bool, error) {
	if variant != "light" && variant != "dark" {
		return false, WebOperationError(http.StatusBadRequest)
	}
	c, _, err := openWebController(ctx, b.ConfigPath)
	if err != nil {
		return false, err
	}
	defer c.close()
	var result struct {
		Synced bool `json:"synced"`
	}
	err = c.webCall(ctx, http.MethodPost, "/api/appearance/guest-theme", map[string]string{"variant": variant}, &result)
	return result.Synced, err
}
