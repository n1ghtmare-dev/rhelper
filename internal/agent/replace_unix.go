//go:build !windows

package agent

import (
	"os"
	"os/exec"
)

// replaceExe puts newPath in place of exe. On Unix a rename over a running
// binary is atomic and safe: the running process keeps the old inode, the
// next start (systemd/launchd Restart=always) runs the new file.
func replaceExe(exe, newPath string) error { return os.Rename(newPath, exe) }

// hideWindow: nothing to hide outside Windows.
func hideWindow(*exec.Cmd) {}
