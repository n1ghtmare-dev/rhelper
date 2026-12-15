package agent

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

func testConfigPath(t *testing.T) (string, Config) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := Config{RelayURL: "https://relay.example", DeviceID: "dev1", Secret: "s"}
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	return path, cfg
}

func TestPauseExpires(t *testing.T) {
	path, cfg := testConfigPath(t)
	now := time.Now()
	s := NewState(path, cfg, now)
	if s.Paused(now) {
		t.Fatal("paused right after start")
	}
	if err := s.Pause(now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !s.Paused(now.Add(59 * time.Minute)) {
		t.Fatal("Paused(now+59m) = false")
	}
	if s.Paused(now.Add(61 * time.Minute)) {
		t.Fatal("Paused(now+61m) = true")
	}

	// "на 1 час" is persisted: a restarted agent is still paused.
	got, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Paused || !got.PausedUntil.Equal(now.Add(time.Hour)) {
		t.Fatalf("config after Pause: paused=%v until=%v", got.Paused, got.PausedUntil)
	}
	s2 := NewState(path, got, now.Add(30*time.Minute))
	if !s2.Paused(now.Add(30*time.Minute)) || s2.Paused(now.Add(61*time.Minute)) {
		t.Fatal("pause not restored from config")
	}

	// "до перезагрузки" lives in memory only and clears the saved pause.
	if err := s.PauseUntilRestart(); err != nil {
		t.Fatal(err)
	}
	if !s.Paused(now.Add(24 * time.Hour)) {
		t.Fatal("PauseUntilRestart: not paused")
	}
	got, _ = LoadConfig(path)
	if got.Paused || !got.PausedUntil.IsZero() {
		t.Fatalf("PauseUntilRestart persisted: %+v", got)
	}
	if NewState(path, got, now).Paused(now) {
		t.Fatal("pause until restart survived a restart")
	}

	// "снять паузу".
	if err := s.Resume(); err != nil {
		t.Fatal(err)
	}
	if s.Paused(now) {
		t.Fatal("still paused after Resume")
	}
	got, _ = LoadConfig(path)
	if got.Paused {
		t.Fatal("Resume did not clear the config")
	}
}

func TestStateOldConfigPausedWithoutDeadline(t *testing.T) {
	path, cfg := testConfigPath(t)
	cfg.Paused = true // config written before PausedUntil existed
	now := time.Now()
	if s := NewState(path, cfg, now); !s.Paused(now.Add(1000 * time.Hour)) {
		t.Fatal("paused without deadline must stay paused")
	}
}

func TestPauseChangeNotifiesAndExpires(t *testing.T) {
	path, cfg := testConfigPath(t)
	s := NewState(path, cfg, time.Now())
	var mu sync.Mutex
	var got []bool
	changed := make(chan struct{}, 8)
	s.OnChange(func(p bool) {
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
		changed <- struct{}{}
	})
	wait := func(what string) {
		t.Helper()
		select {
		case <-changed:
		case <-time.After(3 * time.Second):
			t.Fatal("no change notification: " + what)
		}
	}
	s.Pause(time.Now().Add(80 * time.Millisecond))
	wait("pause")
	wait("expiry") // the deadline passes on its own
	if s.Paused(time.Now()) {
		t.Fatal("still paused after the deadline")
	}
	if c, _ := LoadConfig(path); c.Paused {
		t.Fatal("expired pause left in config")
	}
	s.PauseUntilRestart()
	wait("pause until restart")
	s.PauseUntilRestart() // no change, no notification
	s.Resume()
	wait("resume")
	s.Resume() // no change
	mu.Lock()
	defer mu.Unlock()
	want := []bool{true, false, true, false}
	if len(got) != len(want) {
		t.Fatalf("notifications %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("notifications %v, want %v", got, want)
		}
	}
}

// fakeClock is a manually advanced clock for Activity.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestActivityBusyWhileRunningAndTenSecondsAfter(t *testing.T) {
	clk := &fakeClock{t: time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)}
	a := NewActivity()
	a.now = clk.Now
	t0 := clk.Now()
	if a.Busy(t0) {
		t.Fatal("busy before any call")
	}
	a.Begin()
	a.Begin()
	clk.Add(time.Minute) // long operation
	if !a.Busy(clk.Now()) {
		t.Fatal("not busy during a call")
	}
	a.End()
	if !a.Busy(clk.Now().Add(time.Hour)) {
		t.Fatal("not busy while a second call is still running")
	}
	a.End()
	end := clk.Now()
	if !a.Busy(end.Add(9 * time.Second)) {
		t.Fatal("not busy 9 s after the last call")
	}
	if a.Busy(end.Add(11 * time.Second)) {
		t.Fatal("still busy 11 s after the last call")
	}
	if BusyHold != 10*time.Second {
		t.Fatalf("BusyHold = %v", BusyHold)
	}
}

func TestActivityNotifiesBusyAndIdle(t *testing.T) {
	a := NewActivity()
	a.hold = 50 * time.Millisecond
	changes := make(chan bool, 8)
	a.OnChange(func(b bool) { changes <- b })
	a.Begin()
	a.Begin()
	a.End()
	a.End()
	want := []bool{true, false}
	for _, w := range want {
		select {
		case b := <-changes:
			if b != w {
				t.Fatalf("change %v, want %v", b, w)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("no change to %v", w)
		}
	}
	// A call within the hold time keeps it busy without a flip.
	a.Begin()
	a.End()
	if b := <-changes; !b {
		t.Fatal("want busy")
	}
	time.Sleep(20 * time.Millisecond)
	a.Begin()
	a.End()
	select {
	case b := <-changes:
		if b {
			t.Fatal("got a second busy=true without idle in between")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("never idle")
	}
}

func TestDispatcherGateAndObserver(t *testing.T) {
	d := NewDispatcher()
	ran := 0
	d.Register("op", func(ctx context.Context, args json.RawMessage) (any, error) { ran++; return nil, nil })
	var begins, ends int
	d.SetObserver(func() { begins++ }, func() { ends++ })
	paused := true
	d.SetGate(func(op string) error {
		if paused {
			return errors.New(proto.ErrPaused)
		}
		return nil
	})
	resp := d.Handle(context.Background(), proto.Request{ID: "1", Op: "op"})
	if resp.OK || resp.Error != proto.ErrPaused || ran != 0 || begins != 0 {
		t.Fatalf("paused: %+v ran=%d begins=%d", resp, ran, begins)
	}
	paused = false
	resp = d.Handle(context.Background(), proto.Request{ID: "2", Op: "op"})
	if !resp.OK || ran != 1 || begins != 1 || ends != 1 {
		t.Fatalf("running: %+v ran=%d begins=%d ends=%d", resp, ran, begins, ends)
	}
}

// TestLivePauseReachesRelay: pausing while connected is sent to the relay at
// once (calls are refused there with device_paused), and so is resuming.
func TestLivePauseReachesRelay(t *testing.T) {
	fastBackoff(t)
	e := newRelayEnv(t)
	cfg := addDevice(t, e, "dev1", "laptop")
	path := filepath.Join(t.TempDir(), "config.json")
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	st := NewState(path, cfg, time.Now())
	changed := make(chan struct{}, 1)
	st.OnChange(func(bool) {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	online := make(chan bool, 8)
	runAgent(t, cfg, pingDispatcher(), Options{
		Paused:        func() bool { return st.Paused(time.Now()) },
		PausedChanged: changed,
		OnOnline:      func(on bool) { online <- on },
	})
	select {
	case on := <-online:
		if !on {
			t.Fatal("OnOnline(false) first")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("OnOnline not called")
	}
	waitUntil(t, 3*time.Second, "device online", func() bool { return e.online(t, "dev1") })
	if resp := e.call(t, "dev1", proto.OpPing); !resp.OK {
		t.Fatalf("ping: %+v", resp)
	}
	st.Pause(time.Now().Add(time.Hour))
	waitUntil(t, 3*time.Second, "relay sees pause", func() bool {
		return e.call(t, "dev1", proto.OpPing).Error == proto.ErrPaused
	})
	st.Resume()
	waitUntil(t, 3*time.Second, "relay sees resume", func() bool { return e.call(t, "dev1", proto.OpPing).OK })
}
