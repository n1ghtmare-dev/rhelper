//go:build !windows

package desktop

import (
	"context"
	"errors"
)

// ShellOpenCommand: see open_windows.go.
const ShellOpenCommand = "shell-open"

// ShellOpen: see open_windows.go.
func ShellOpen(target string) error {
	return errors.New("shell-open есть только в Windows")
}

// RunHelper: the desktop helper exists only on Windows in v1; elsewhere the
// desktop operations answer proto.ErrNoDesktop.
func RunHelper(ctx context.Context, o HelperOptions) error {
	return errors.New("помощник рабочего стола пока есть только в Windows")
}
