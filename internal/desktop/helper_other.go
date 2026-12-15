//go:build !windows

package desktop

import (
	"context"
	"errors"
)

// RunHelper: the desktop helper exists only on Windows in v1; elsewhere the
// desktop operations answer proto.ErrNoDesktop.
func RunHelper(ctx context.Context, o HelperOptions) error {
	return errors.New("помощник рабочего стола пока есть только в Windows")
}
