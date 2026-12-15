package agent

import (
	"context"
	"encoding/json"
	"os"
	"runtime"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// NewHello describes this device for the relay.
func NewHello(version string, desktop bool) proto.Hello {
	host, _ := os.Hostname()
	return proto.Hello{Version: version, OS: runtime.GOOS, Arch: runtime.GOARCH, Hostname: host, Desktop: desktop}
}

// PingHandler answers proto.OpPing with {"pong":true}.
func PingHandler(ctx context.Context, args json.RawMessage) (any, error) {
	return map[string]bool{"pong": true}, nil
}
