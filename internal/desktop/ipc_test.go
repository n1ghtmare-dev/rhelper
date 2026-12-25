//go:build windows

package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// testListen opens a test-unique pipe that only the current user may use.
func testListen(t *testing.T) (string, net.Listener) {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf(`\\.\pipe\rhelper-test-%s-%d-%d`, t.Name(), os.Getpid(), time.Now().UnixNano())
	ln, err := Listen(name, "D:P(A;;GA;;;"+u.User.Sid.String()+")")
	if err != nil {
		t.Fatal(err)
	}
	return name, ln
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestIPCRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	name, ln := testListen(t)

	var verified atomic.Int32
	events := make(chan proto.Event, 4)
	onConnect := make(chan struct{}, 1)
	hub := &Hub{
		Verify:    func(net.Conn) error { verified.Add(1); return nil },
		OnEvent:   func(ev proto.Event) { events <- ev },
		OnConnect: func() { onConnect <- struct{}{} },
	}
	served := make(chan error, 1)
	go func() { served <- hub.Serve(ctx, ln) }()

	if _, err := hub.Call(ctx, proto.OpScreenshot, nil); err == nil || err.Error() != proto.ErrNoDesktop {
		t.Fatalf("call without helper: %v, want %s", err, proto.ErrNoDesktop)
	}

	conn, err := Dial(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	states := make(chan proto.Event, 4)
	h := &Helper{
		Handle: func(ctx context.Context, req proto.Request) proto.Response {
			if req.Op != proto.OpScreenshot {
				return proto.Response{ID: req.ID, Error: "bad op " + req.Op}
			}
			var a proto.ScreenshotArgs
			if err := json.Unmarshal(req.Args, &a); err != nil {
				return proto.Response{ID: req.ID, Error: err.Error()}
			}
			res, _ := json.Marshal(proto.Screenshot{PNGB64: "iVBORw0KGgo=", Width: a.MaxSide, Height: 300, Scale: 0.5, OriginX: a.Display})
			return proto.Response{ID: req.ID, OK: true, Result: res}
		},
		OnState: func(ev proto.Event) { states <- ev },
	}
	helperDone := make(chan error, 1)
	go func() { helperDone <- h.Serve(ctx, conn) }()
	waitFor(t, "helper connected", hub.Connected)
	if verified.Load() != 1 {
		t.Fatalf("verify called %d times", verified.Load())
	}
	select {
	case <-onConnect:
	case <-time.After(5 * time.Second):
		t.Fatal("OnConnect not called")
	}

	args, _ := json.Marshal(proto.ScreenshotArgs{Display: -1, MaxSide: 800})
	raw, err := hub.Call(ctx, proto.OpScreenshot, args)
	if err != nil {
		t.Fatal(err)
	}
	var shot proto.Screenshot
	if err := json.Unmarshal(raw, &shot); err != nil {
		t.Fatal(err)
	}
	if shot.Width != 800 || shot.Height != 300 || shot.OriginX != -1 || shot.PNGB64 == "" {
		t.Fatalf("screenshot through pipe: %+v", shot)
	}
	// An error reported by the helper comes back as the error text.
	if _, err := hub.Call(ctx, proto.OpMouse, nil); err == nil || err.Error() != "bad op mouse" {
		t.Fatalf("helper error: %v", err)
	}

	// Helper → service event.
	if err := h.Send(proto.Event{Event: proto.EventExit}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-events:
		if ev.Event != proto.EventExit {
			t.Fatalf("event %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("no event from helper")
	}
	// Service → helper state.
	if err := hub.SendEvent(proto.Event{Event: proto.EventState, Online: true, Name: "ноутбук"}); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-states:
		if ev.Event != proto.EventState || !ev.Online || ev.Name != "ноутбук" {
			t.Fatalf("state %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("no state at helper")
	}

	// Helper goes away: calls fail with no_interactive_session again.
	conn.Close()
	<-helperDone
	waitFor(t, "helper disconnected", func() bool { return !hub.Connected() })
	if _, err := hub.Call(ctx, proto.OpScreenshot, args); err == nil || err.Error() != proto.ErrNoDesktop {
		t.Fatalf("call after helper left: %v", err)
	}

	cancel()
	select {
	case <-served:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after cancel")
	}
}

// A pending call fails promptly when the helper disconnects mid-call.
func TestIPCHelperDiesMidCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	name, ln := testListen(t)
	hub := &Hub{}
	go hub.Serve(ctx, ln)
	conn, err := Dial(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	h := &Helper{Handle: func(ctx context.Context, req proto.Request) proto.Response {
		conn.Close() // dies without answering
		return proto.Response{ID: req.ID, OK: true}
	}}
	go h.Serve(ctx, conn)
	waitFor(t, "helper connected", hub.Connected)
	start := time.Now()
	if _, err := hub.Call(ctx, proto.OpScreenshot, nil); err == nil || err.Error() != proto.ErrNoDesktop {
		t.Fatalf("call: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("call hung after helper died")
	}
}

// A second verified helper replaces the first one (session switch).
func TestIPCNewHelperReplacesOld(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	name, ln := testListen(t)
	hub := &Hub{}
	go hub.Serve(ctx, ln)
	serve := func(tag string) (net.Conn, chan error) {
		c, err := Dial(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		h := &Helper{Handle: func(ctx context.Context, req proto.Request) proto.Response {
			return proto.Response{ID: req.ID, OK: true, Result: json.RawMessage(`"` + tag + `"`)}
		}}
		done := make(chan error, 1)
		go func() { done <- h.Serve(ctx, c) }()
		return c, done
	}
	_, oldDone := serve("old")
	waitFor(t, "first helper", hub.Connected)
	serve("new")
	select {
	case <-oldDone: // the service dropped the old helper
	case <-time.After(5 * time.Second):
		t.Fatal("old helper not dropped")
	}
	waitFor(t, "second helper", hub.Connected)
	raw, err := hub.Call(ctx, proto.OpScreenshot, nil)
	if err != nil || string(raw) != `"new"` {
		t.Fatalf("call went to %s, %v", raw, err)
	}
}

func TestIPCRejectsUnverifiedClient(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	name, ln := testListen(t)
	rejected := make(chan struct{}, 1)
	hub := &Hub{Verify: func(net.Conn) error { rejected <- struct{}{}; return errors.New("not our helper") }}
	go hub.Serve(ctx, ln)
	conn, err := Dial(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	<-rejected
	// The service closes the connection: the client reads EOF.
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("rejected client could read")
	}
	if hub.Connected() {
		t.Fatal("rejected client counted as helper")
	}
}

// The real peer check refuses a process that is not SYSTEM (this test process).
func TestCheckPeerRejectsNonSystem(t *testing.T) {
	if u, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil && u.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		t.Skip("running as SYSTEM")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	err = checkPeer(uint32(os.Getpid()), exe)
	if err == nil || !strings.Contains(err.Error(), "SYSTEM") {
		t.Fatalf("checkPeer(self): %v", err)
	}
}

// Disconnect makes the helper's Serve return, so that it can exit by itself.
func TestIPCDisconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	name, ln := testListen(t)
	hub := &Hub{}
	hub.Disconnect() // nobody there: nothing happens
	go hub.Serve(ctx, ln)
	c, err := Dial(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- (&Helper{}).Serve(ctx, c) }()
	waitFor(t, "helper connected", hub.Connected)
	hub.Disconnect()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("helper still serving")
	}
}
