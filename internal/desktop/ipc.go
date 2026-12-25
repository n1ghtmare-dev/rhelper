package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Pipe protocol: one JSON object per line in both directions.
//   - service → helper: proto.Request (screenshot, mouse, keyboard, act),
//     proto.Event{cancel} to stop one, and proto.Event{state} for the tray;
//   - helper → service: proto.Response to a Request (same ID) and
//     proto.Event{paused|exit|uninstall} from the tray.
//
// Events are told apart with proto.IsEvent.

// PipeName is the service's pipe.
const PipeName = `\\.\pipe\rhelper`

const (
	// callTimeout bounds one desktop operation so a hung helper never leaks
	// a pending call.
	callTimeout  = 60 * time.Second
	writeTimeout = 30 * time.Second
)

// VerifyFunc checks that a freshly connected pipe peer may be trusted.
type VerifyFunc func(net.Conn) error

// lineConn reads and writes JSON lines on a connection.
type lineConn struct {
	c   net.Conn
	dec *json.Decoder
	wmu sync.Mutex
}

func newLineConn(c net.Conn) *lineConn { return &lineConn{c: c, dec: json.NewDecoder(c)} }

func (l *lineConn) write(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	l.wmu.Lock()
	defer l.wmu.Unlock()
	_ = l.c.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = l.c.Write(b)
	return err
}

func (l *lineConn) read() (json.RawMessage, error) {
	var raw json.RawMessage
	err := l.dec.Decode(&raw)
	return raw, err
}

// Hub is the service side: it accepts the desktop helper on the pipe and
// forwards operations to it. Only one helper is served at a time; a newly
// verified helper replaces the previous one (session switch). The zero value
// is usable; set the fields before Serve.
type Hub struct {
	// Verify, if set, must accept a connection before it is served as the
	// helper (the service checks: SYSTEM and our own executable).
	Verify VerifyFunc
	// OnEvent receives events sent by the helper (tray actions).
	OnEvent func(proto.Event)
	// OnConnect, if set, is called (in its own goroutine) after a helper is
	// verified and connected; the service sends it the current state.
	OnConnect func()

	seq atomic.Uint64
	mu  sync.Mutex
	cur *peer
}

type peer struct {
	lc      *lineConn
	done    chan struct{}
	mu      sync.Mutex
	pending map[string]chan proto.Response
}

// Serve accepts helper connections on ln until ctx is done (then it closes ln
// and the current helper connection and returns ctx.Err()).
func (h *Hub) Serve(ctx context.Context, ln net.Listener) error {
	stop := context.AfterFunc(ctx, func() {
		ln.Close()
		h.mu.Lock()
		if h.cur != nil {
			h.cur.lc.c.Close()
		}
		h.mu.Unlock()
	})
	defer stop()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			slog.Warn("desktop pipe accept failed", "err", err)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
			continue
		}
		go h.serveConn(c)
	}
}

func (h *Hub) serveConn(c net.Conn) {
	if h.Verify != nil {
		if err := h.Verify(c); err != nil {
			slog.Warn("desktop pipe: rejected a client", "err", err)
			c.Close()
			return
		}
	}
	p := &peer{lc: newLineConn(c), done: make(chan struct{}), pending: map[string]chan proto.Response{}}
	h.mu.Lock()
	old := h.cur
	h.cur = p
	h.mu.Unlock()
	if old != nil {
		slog.Info("desktop helper replaced by a new one")
		old.lc.c.Close()
	}
	slog.Info("desktop helper connected")
	if h.OnConnect != nil {
		go h.OnConnect()
	}

	for {
		raw, err := p.lc.read()
		if err != nil {
			break
		}
		if proto.IsEvent(raw) {
			var ev proto.Event
			if json.Unmarshal(raw, &ev) == nil && h.OnEvent != nil {
				h.OnEvent(ev)
			}
			continue
		}
		var resp proto.Response
		if json.Unmarshal(raw, &resp) != nil || resp.ID == "" {
			slog.Warn("desktop helper sent a bad message")
			continue
		}
		p.mu.Lock()
		ch := p.pending[resp.ID]
		delete(p.pending, resp.ID)
		p.mu.Unlock()
		if ch != nil {
			ch <- resp // buffered
		}
	}
	c.Close()
	close(p.done)
	h.mu.Lock()
	if h.cur == p {
		h.cur = nil
	}
	h.mu.Unlock()
	slog.Info("desktop helper disconnected")
}

func (h *Hub) current() *peer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cur
}

// Disconnect closes the connection to the helper, which makes it exit.
func (h *Hub) Disconnect() {
	if p := h.current(); p != nil {
		p.lc.c.Close()
	}
}

// Connected reports whether a helper is connected now.
func (h *Hub) Connected() bool { return h.current() != nil }

// Call sends op to the helper and returns its result. Without a helper (or
// if it disconnects before answering) the error is proto.ErrNoDesktop; an
// error reported by the helper is returned as is.
func (h *Hub) Call(ctx context.Context, op string, args json.RawMessage) (json.RawMessage, error) {
	p := h.current()
	if p == nil {
		return nil, errors.New(proto.ErrNoDesktop)
	}
	id := strconv.FormatUint(h.seq.Add(1), 10)
	ch := make(chan proto.Response, 1)
	p.mu.Lock()
	p.pending[id] = ch
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
	}()
	if err := p.lc.write(proto.Request{ID: id, Op: op, Args: args}); err != nil {
		return nil, errors.New(proto.ErrNoDesktop)
	}
	t := time.NewTimer(callTimeout)
	defer t.Stop()
	select {
	case resp := <-ch:
		if !resp.OK {
			if resp.Error == "" {
				resp.Error = "failed"
			}
			return nil, errors.New(resp.Error)
		}
		return resp.Result, nil
	case <-p.done:
		return nil, errors.New(proto.ErrNoDesktop)
	case <-t.C:
		_ = p.lc.write(proto.Event{Event: proto.EventCancel, Name: id})
		return nil, fmt.Errorf("%s: помощник рабочего стола не ответил за %s", proto.ErrTimeout, callTimeout)
	case <-ctx.Done():
		// The pause is a stop button: a batch of steps must not run on.
		_ = p.lc.write(proto.Event{Event: proto.EventCancel, Name: id})
		return nil, ctx.Err()
	}
}

// SendEvent sends ev (e.g. proto.EventState) to the helper, if connected.
func (h *Hub) SendEvent(ev proto.Event) error {
	p := h.current()
	if p == nil {
		return errors.New(proto.ErrNoDesktop)
	}
	return p.lc.write(ev)
}

// Helper is the helper side of the pipe: it runs requests from the service
// through Handle and passes state events to OnState (the tray, Task 9).
type Helper struct {
	// Handle runs one request (usually agent.Dispatcher.Handle).
	Handle func(ctx context.Context, req proto.Request) proto.Response
	// OnState, if set, receives events from the service (proto.EventState).
	// It runs on the read goroutine, so it must return quickly.
	OnState func(proto.Event)

	mu sync.Mutex
	lc *lineConn
}

// Serve serves conn until it closes or ctx is done; requests run in their
// own goroutines.
func (h *Helper) Serve(ctx context.Context, conn net.Conn) error {
	lc := h.attach(conn)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	defer conn.Close()
	var rmu sync.Mutex
	running := map[string]context.CancelFunc{} // by request ID, for EventCancel
	for {
		raw, err := lc.read()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("desktop pipe: %w", err)
		}
		if proto.IsEvent(raw) {
			var ev proto.Event
			if json.Unmarshal(raw, &ev) != nil {
				continue
			}
			if ev.Event == proto.EventCancel {
				rmu.Lock()
				if stop := running[ev.Name]; stop != nil {
					stop()
				}
				rmu.Unlock()
			} else if h.OnState != nil {
				h.OnState(ev)
			}
			continue
		}
		var req proto.Request
		if json.Unmarshal(raw, &req) != nil || req.ID == "" {
			slog.Warn("service sent a bad message")
			continue
		}
		rctx, stop := context.WithCancel(ctx)
		rmu.Lock()
		running[req.ID] = stop
		rmu.Unlock()
		go func() {
			resp := h.Handle(rctx, req)
			rmu.Lock()
			delete(running, req.ID)
			rmu.Unlock()
			stop()
			resp.ID = req.ID
			if err := lc.write(resp); err != nil {
				slog.Warn("desktop: send response failed", "op", req.Op, "err", err)
			}
		}()
	}
}

// attach makes conn the helper's connection (so Send works before Serve).
func (h *Helper) attach(conn net.Conn) *lineConn {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lc == nil || h.lc.c != conn {
		h.lc = newLineConn(conn)
	}
	return h.lc
}

// Send sends an event (proto.EventPaused, EventExit, EventUninstall) to the
// service.
func (h *Helper) Send(ev proto.Event) error {
	h.mu.Lock()
	lc := h.lc
	h.mu.Unlock()
	if lc == nil {
		return errors.New("помощник не подключён к службе")
	}
	return lc.write(ev)
}
