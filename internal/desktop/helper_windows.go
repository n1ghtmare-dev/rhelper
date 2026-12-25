package desktop

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"golang.org/x/sys/windows"
)

// dialWait: how long a freshly launched helper waits for the service pipe.
const dialWait = 30 * time.Second

// RunHelper is "rh-agent desktop": the process the service starts in the
// user's session (as SYSTEM). It becomes DPI aware, connects to the service
// pipe, checks that the server is the service itself, serves screenshot,
// mouse, keyboard and act and shows the tray icon until the pipe closes or ctx is
// done. Call it on the main goroutine (the tray needs the main OS thread).
func RunHelper(ctx context.Context, o HelperOptions) error {
	setDPIAware() // before any capture
	raisePriority()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	name := o.PipeName
	if name == "" {
		name = PipeName
	}
	conn, err := dialRetry(ctx, name)
	if err != nil {
		return err
	}
	if err := VerifyPipeServer(exe)(conn); err != nil {
		conn.Close()
		return fmt.Errorf("канал %s открыт не службой RHelper: %w", name, err)
	}
	slog.Info("connected to the service pipe", "pipe", name)
	d := agent.NewDispatcher()
	NewLocal(winBackend{}).Register(d)
	tr := newTray(o.AgentLog)
	h := &Helper{Handle: d.Handle, OnState: func(ev proto.Event) {
		tr.state(ev)
		if o.OnState != nil {
			o.OnState(ev)
		}
	}}
	h.attach(conn)
	tr.helper = h
	if o.OnReady != nil {
		o.OnReady(h)
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- h.Serve(ctx, conn) }()
	return tr.run(serveErr)
}

// raisePriority: reading a window is hundreds of tiny exchanges with its
// process. On a busy machine every one of them waits for the processor, and a
// read takes seconds instead of a fraction of one. The helper works only when
// asked and then briefly, so letting it go first costs the others nothing.
// Programs it starts get the normal priority.
func raisePriority() {
	if err := windows.SetPriorityClass(windows.CurrentProcess(), windows.HIGH_PRIORITY_CLASS); err != nil {
		slog.Warn("cannot raise the priority", "err", err)
	}
}

func dialRetry(ctx context.Context, name string) (net.Conn, error) {
	dctx, cancel := context.WithTimeout(ctx, dialWait)
	defer cancel()
	for {
		c, err := Dial(dctx, name)
		if err == nil {
			return c, nil
		}
		select {
		case <-dctx.Done():
			return nil, fmt.Errorf("служба RHelper недоступна (%s): %w", name, err)
		case <-time.After(500 * time.Millisecond):
		}
	}
}
