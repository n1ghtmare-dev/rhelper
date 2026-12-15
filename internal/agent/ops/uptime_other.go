//go:build !windows && !linux && !darwin

package ops

import (
	"errors"
	"time"
)

func systemUptime() (time.Duration, error) { return 0, errors.New("uptime: unsupported OS") }
