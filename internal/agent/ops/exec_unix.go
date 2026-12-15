//go:build unix

package ops

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// shellCommand builds the command for shell ("" = bash if present, else sh).
func shellCommand(ctx context.Context, shell, command string) (*exec.Cmd, error) {
	if shell == "" {
		shell = "sh"
		if _, err := os.Stat("/bin/bash"); err == nil {
			shell = "bash"
		}
	}
	switch shell {
	case "bash":
		return exec.CommandContext(ctx, "/bin/bash", "-lc", command), nil
	case "sh":
		return exec.CommandContext(ctx, "/bin/sh", "-c", command), nil
	}
	return nil, fmt.Errorf("shell %q is not supported here (use bash or sh)", shell)
}

// unixTree puts the command in its own process group and kills the group.
type unixTree struct{ cmd *exec.Cmd }

func newProcTree(cmd *exec.Cmd) procTree {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return &unixTree{cmd: cmd}
}

func (t *unixTree) start() error { return t.cmd.Start() }

func (t *unixTree) kill() error {
	// With Setpgid the group id equals the leader's pid.
	if err := unix.Kill(-t.cmd.Process.Pid, unix.SIGKILL); err != nil && err != unix.ESRCH {
		return t.cmd.Process.Kill()
	}
	return nil
}

// release leaves processes the command deliberately left running in background.
func (t *unixTree) release() {}
