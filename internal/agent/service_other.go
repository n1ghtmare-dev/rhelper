//go:build !windows && !linux && !darwin

package agent

import (
	"context"
	"errors"
)

// ErrNoService: rh-agent installs itself as a service on Windows, Linux
// (systemd) and macOS (launchd) only.
var ErrNoService = errors.New("на этой системе rh-agent не умеет ставить себя службой: запускайте «rh-agent run» своими средствами")

// ServiceInstall is "rh-agent service-install".
func ServiceInstall(cfgPath string) error { return ErrNoService }

// ServiceUninstall is "rh-agent service-uninstall".
func ServiceUninstall(cfgPath string) error { return ErrNoService }

// ServiceRun is "rh-agent service".
func ServiceRun(cfgPath string, run func(ctx context.Context) error) error { return ErrNoService }
