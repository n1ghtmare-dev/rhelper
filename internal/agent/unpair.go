package agent

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
)

// ErrUnknownDevice: the relay does not know the device secret (the device
// was already removed from the relay).
var ErrUnknownDevice = errors.New("посредник не знает это устройство (уже отвязано?)")

// Unpair asks the relay to forget this device (DELETE /api/self with the
// device secret). Used by service-uninstall before the config is deleted.
func Unpair(ctx context.Context, cfg Config) error {
	base := strings.TrimRight(cfg.RelayURL, "/")
	if _, err := parseRelayURL(base); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, base+"/api/self", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Secret)
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	switch resp.StatusCode {
	case http.StatusNoContent, http.StatusOK:
		return nil
	case http.StatusUnauthorized:
		return ErrUnknownDevice
	default:
		return &httpError{status: resp.StatusCode, body: strings.TrimSpace(string(b))}
	}
}
