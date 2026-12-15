package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Handler runs one operation. The result is JSON-encoded into Response.Result
// (json.RawMessage is passed through as is); an error's text becomes
// Response.Error, so return proto.Err* codes as errors.New(proto.ErrX).
type Handler func(ctx context.Context, args json.RawMessage) (any, error)

// Dispatcher maps operations to handlers. The zero value is ready to use;
// Register and Handle are safe for concurrent use.
type Dispatcher struct {
	mu       sync.RWMutex
	handlers map[string]Handler
	gate     func(op string) error
	begin    func()
	end      func()

	fmu      sync.Mutex // guards inflight and nextCall
	inflight map[uint64]context.CancelCauseFunc
	nextCall uint64
}

// errPausedCause cancels the calls in flight when the pause starts.
var errPausedCause = errors.New(proto.ErrPaused)

// NewDispatcher returns an empty dispatcher.
func NewDispatcher() *Dispatcher { return &Dispatcher{} }

// Register sets the handler for op, replacing any previous one.
func (d *Dispatcher) Register(op string, h Handler) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.handlers == nil {
		d.handlers = make(map[string]Handler)
	}
	d.handlers[op] = h
}

// SetGate sets a check run before every request: a non-nil error becomes
// the response error and the handler is not run (the pause: proto.ErrPaused).
func (d *Dispatcher) SetGate(f func(op string) error) {
	d.mu.Lock()
	d.gate = f
	d.mu.Unlock()
}

// SetObserver sets callbacks run right before and after every handler that
// runs (the tray's busy icon, see Activity).
func (d *Dispatcher) SetObserver(begin, end func()) {
	d.mu.Lock()
	d.begin, d.end = begin, end
	d.mu.Unlock()
}

// InFlight reports how many calls are running now (deferred auto-update).
func (d *Dispatcher) InFlight() int {
	d.fmu.Lock()
	defer d.fmu.Unlock()
	return len(d.inflight)
}

// CancelInFlight cancels every call running now (R11: the pause is the
// user's stop button). Their handlers see ctx cancelled — exec kills its
// process tree — and the calls answer proto.ErrPaused. Call it after the
// pause is on, so the gate refuses whatever comes next.
func (d *Dispatcher) CancelInFlight() int {
	d.fmu.Lock()
	cancels := make([]context.CancelCauseFunc, 0, len(d.inflight))
	for _, c := range d.inflight {
		cancels = append(cancels, c)
	}
	d.fmu.Unlock()
	for _, c := range cancels {
		c(errPausedCause)
	}
	return len(cancels)
}

// track registers a call in flight; the returned func unregisters it.
func (d *Dispatcher) track(cancel context.CancelCauseFunc) (untrack func()) {
	d.fmu.Lock()
	defer d.fmu.Unlock()
	if d.inflight == nil {
		d.inflight = make(map[uint64]context.CancelCauseFunc)
	}
	d.nextCall++
	id := d.nextCall
	d.inflight[id] = cancel
	return func() {
		d.fmu.Lock()
		delete(d.inflight, id)
		d.fmu.Unlock()
	}
}

// Handle runs the handler for req.Op. An unknown op yields proto.ErrUnknownOp;
// a panicking handler yields an error response instead of crashing the agent.
// The handler's ctx is cancelled by CancelInFlight (the call then answers
// proto.ErrPaused).
func (d *Dispatcher) Handle(ctx context.Context, req proto.Request) (resp proto.Response) {
	resp.ID = req.ID
	d.mu.RLock()
	h := d.handlers[req.Op]
	gate, begin, end := d.gate, d.begin, d.end
	d.mu.RUnlock()
	// Registered before the gate: a pause that starts in between either
	// cancels this call or is seen by the gate.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	untrack := d.track(cancel)
	defer untrack()
	if gate != nil {
		if err := gate(req.Op); err != nil {
			resp.Error = err.Error()
			return resp
		}
	}
	if h == nil {
		resp.Error = proto.ErrUnknownOp
		return resp
	}
	if begin != nil {
		begin()
	}
	if end != nil {
		defer end()
	}
	defer func() {
		if p := recover(); p != nil {
			slog.Error("handler panic", "op", req.Op, "panic", p, "stack", string(debug.Stack()))
			resp = proto.Response{ID: req.ID, Error: fmt.Sprintf("panic: %v", p)}
		}
	}()
	result, err := h(ctx, req.Args)
	if errors.Is(context.Cause(ctx), errPausedCause) {
		resp.Error = proto.ErrPaused // stopped by the pause, whatever the handler made of it
		return resp
	}
	if err != nil {
		resp.Error = err.Error()
		if resp.Error == "" {
			resp.Error = "failed"
		}
		return resp
	}
	if result != nil {
		raw, ok := result.(json.RawMessage)
		if !ok {
			raw, err = json.Marshal(result)
			if err != nil {
				resp.Error = "encode result: " + err.Error()
				return resp
			}
		}
		resp.Result = raw
	}
	resp.OK = true
	return resp
}
