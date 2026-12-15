// Package deploy holds the service definitions rh-agent installs on Linux
// (systemd unit) and macOS (launchd daemon plist), as text/template sources
// rendered by internal/agent (RenderSystemdUnit, RenderLaunchdPlist).
package deploy

import _ "embed"

// SystemdUnit is /etc/systemd/system/rhelper.service.
//
//go:embed rhelper.service.tmpl
var SystemdUnit string

// LaunchdPlist is /Library/LaunchDaemons/ru.rhelper.agent.plist.
//
//go:embed ru.rhelper.agent.plist.tmpl
var LaunchdPlist string
