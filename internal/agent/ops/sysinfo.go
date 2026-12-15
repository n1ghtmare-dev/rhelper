package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/user"
	"runtime"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// SysInfoHandler returns the proto.OpSysInfo handler; desktop may be nil (false).
func SysInfoHandler(version string, desktop func() bool) agent.Handler {
	return func(ctx context.Context, args json.RawMessage) (any, error) {
		host, _ := os.Hostname()
		info := proto.SysInfo{OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: host, Version: version}
		if up, err := systemUptime(); err == nil {
			info.Uptime = FormatUptime(up)
		}
		if u, err := user.Current(); err == nil {
			info.User = u.Username
		}
		if desktop != nil {
			info.Desktop = desktop()
		}
		return info, nil
	}
}

// FormatUptime renders d as "2d 3h 7m" (leading zero units omitted, minutes always shown).
func FormatUptime(d time.Duration) string {
	m := int64(d / time.Minute)
	days, hours, mins := m/(24*60), (m/60)%24, m%60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, hours, mins)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	default:
		return fmt.Sprintf("%dm", mins)
	}
}
