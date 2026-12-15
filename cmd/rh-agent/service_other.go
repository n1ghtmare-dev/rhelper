//go:build !windows

package main

import (
	"context"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/desktop"
)

func serviceInstall(cfgPath string) error   { return agent.ServiceInstall(cfgPath) }
func serviceUninstall(cfgPath string) error { return agent.ServiceUninstall(cfgPath) }

// serviceRun: systemd/launchd run "rh-agent service" in the foreground,
// logging to stderr; exit code 1 when the agent stops (also after a
// self-update) makes them restart it.
func serviceRun(cfgPath string, run func(ctx context.Context) error) error {
	return agent.ServiceRun(cfgPath, run)
}

// startDesktop: no desktop helper outside Windows in v1 (desktop ops answer
// no_interactive_session).
func startDesktop(ctx context.Context, d *agent.Dispatcher, dev *device) func() bool { return nil }

// desktopRun: the desktop helper exists only on Windows in v1.
func desktopRun(ctx context.Context) error { return desktop.RunHelper(ctx, desktop.HelperOptions{}) }
