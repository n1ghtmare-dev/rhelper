package ops

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Without a desktop helper (any OS, or `rh-agent run`), desktop ops answer
// no_interactive_session rather than unknown_op.
func TestDesktopOpsWithoutHelper(t *testing.T) {
	for _, op := range []string{proto.OpScreenshot, proto.OpMouse, proto.OpKeyboard} {
		err := call(t, op, map[string]any{}, nil)
		if err == nil || err.Error() != proto.ErrNoDesktop {
			t.Errorf("%s: %v, want %s", op, err, proto.ErrNoDesktop)
		}
	}
}

type fakeForwarder struct{ ops []string }

func (f *fakeForwarder) Call(ctx context.Context, op string, args json.RawMessage) (json.RawMessage, error) {
	f.ops = append(f.ops, op+" "+string(args))
	if op == proto.OpKeyboard {
		return nil, errors.New("boom")
	}
	return json.RawMessage(`{"width":7}`), nil
}

func TestRegisterDesktopForwards(t *testing.T) {
	d := agent.NewDispatcher()
	Register(d)
	f := &fakeForwarder{}
	RegisterDesktop(d, f)
	ctx := context.Background()
	resp := d.Handle(ctx, proto.Request{ID: "1", Op: proto.OpScreenshot, Args: json.RawMessage(`{"display":-1}`)})
	if !resp.OK || string(resp.Result) != `{"width":7}` {
		t.Fatalf("screenshot: %+v", resp)
	}
	resp = d.Handle(ctx, proto.Request{ID: "2", Op: proto.OpKeyboard, Args: json.RawMessage(`{"keys":"enter"}`)})
	if resp.OK || resp.Error != "boom" {
		t.Fatalf("keyboard: %+v", resp)
	}
	resp = d.Handle(ctx, proto.Request{ID: "3", Op: proto.OpMouse})
	if !resp.OK {
		t.Fatalf("mouse: %+v", resp)
	}
	want := []string{`screenshot {"display":-1}`, `keyboard {"keys":"enter"}`, `mouse `}
	if len(f.ops) != 3 || f.ops[0] != want[0] || f.ops[1] != want[1] || f.ops[2] != want[2] {
		t.Fatalf("forwarded %q", f.ops)
	}
}
