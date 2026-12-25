package ops

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// desktopOps are executed by the desktop helper in the user's session.
var desktopOps = []string{proto.OpScreenshot, proto.OpMouse, proto.OpKeyboard, proto.OpAct}

// Forwarder passes a desktop operation to the helper (desktop.Hub); it
// returns proto.ErrNoDesktop when no helper is connected.
type Forwarder interface {
	Call(ctx context.Context, op string, args json.RawMessage) (json.RawMessage, error)
}

func noDesktop(ctx context.Context, args json.RawMessage) (any, error) {
	return nil, errors.New(proto.ErrNoDesktop)
}

// registerNoDesktop makes the desktop ops answer no_interactive_session (the
// default until RegisterDesktop: Linux/macOS, `rh-agent run`).
func registerNoDesktop(d *agent.Dispatcher) {
	for _, op := range desktopOps {
		d.Register(op, noDesktop)
	}
}

// RegisterDesktop routes screenshot, mouse, keyboard and act to f (the Windows
// service forwards them over the pipe to the desktop helper).
func RegisterDesktop(d *agent.Dispatcher, f Forwarder) {
	for _, op := range desktopOps {
		d.Register(op, func(ctx context.Context, args json.RawMessage) (any, error) {
			res, err := f.Call(ctx, op, args)
			if err != nil {
				return nil, err
			}
			return res, nil
		})
	}
}
