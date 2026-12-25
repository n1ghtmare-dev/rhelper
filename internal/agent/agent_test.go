package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/relay"
)

// trackingListener remembers every accepted connection so a "relay restart"
// can kill them all, like a dying process would (httptest.Server.Close leaves
// hijacked WebSocket connections open).
type trackingListener struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.mu.Lock()
		l.conns = append(l.conns, c)
		l.mu.Unlock()
	}
	return c, err
}

func (l *trackingListener) killAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		c.Close()
	}
	l.conns = nil
}

// relayEnv runs a real relay.Server over HTTP on a fixed local address.
type relayEnv struct {
	dir   string
	token string
	hash  string
	addr  string
	url   string
	srv   *relay.Server
	hs    *httptest.Server
	ln    *trackingListener
}

func newRelayEnv(t *testing.T) *relayEnv {
	t.Helper()
	token, hash := relay.NewToken()
	e := &relayEnv{dir: t.TempDir(), token: token, hash: hash, addr: "127.0.0.1:0"}
	e.start(t)
	t.Cleanup(e.stop)
	return e
}

// start (re)creates the relay from the same data dir on the same address.
func (e *relayEnv) start(t *testing.T) {
	t.Helper()
	// relay.New logs to os.Stdout; silence it for the agent tests.
	stdout := os.Stdout
	if devnull, err := os.Open(os.DevNull); err == nil {
		os.Stdout = devnull
		defer func() { os.Stdout = stdout; devnull.Close() }()
	}
	srv, err := relay.New(relay.Config{DataDir: e.dir, ControllerTokenHashes: []string{e.hash}})
	if err != nil {
		t.Fatalf("relay.New: %v", err)
	}
	var ln net.Listener
	for i := 0; i < 50; i++ { // the old socket may need a moment to release the port
		ln, err = net.Listen("tcp", e.addr)
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("listen %s: %v", e.addr, err)
	}
	e.addr = ln.Addr().String()
	e.ln = &trackingListener{Listener: ln}
	e.srv = srv
	e.hs = httptest.NewUnstartedServer(srv.Handler())
	e.hs.Listener = e.ln
	e.hs.Start()
	e.url = e.hs.URL
}

// stop kills the relay including live device WebSockets.
func (e *relayEnv) stop() {
	if e.hs == nil {
		return
	}
	e.ln.Close()
	e.ln.killAll()
	e.hs.Close()
	e.hs = nil
}

func (e *relayEnv) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var rd bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd.Reset(b)
	}
	req, err := http.NewRequest(method, e.url+path, &rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	buf.ReadFrom(resp.Body)
	return resp.StatusCode, buf.Bytes()
}

// online reports whether GET /api/devices lists id as online.
func (e *relayEnv) online(t *testing.T, id string) bool {
	t.Helper()
	code, b := e.do(t, "GET", "/api/devices", nil)
	if code != http.StatusOK {
		t.Fatalf("devices: %d %s", code, b)
	}
	var list []struct {
		ID     string `json:"id"`
		Online bool   `json:"online"`
		Paused bool   `json:"paused"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatalf("decode devices: %v (%s)", err, b)
	}
	for _, d := range list {
		if d.ID == id {
			return d.Online
		}
	}
	return false
}

func (e *relayEnv) call(t *testing.T, id, op string) proto.Response {
	t.Helper()
	code, b := e.do(t, "POST", "/api/devices/"+id+"/call", map[string]any{"op": op, "timeout_sec": 5})
	if code != http.StatusOK {
		t.Fatalf("call: %d %s", code, b)
	}
	var resp proto.Response
	if err := json.Unmarshal(b, &resp); err != nil {
		t.Fatalf("decode call: %v (%s)", err, b)
	}
	return resp
}

func waitUntil(t *testing.T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s: not within %s", what, within)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func pingDispatcher() *Dispatcher {
	d := NewDispatcher()
	d.Register(proto.OpPing, func(ctx context.Context, args json.RawMessage) (any, error) {
		return map[string]bool{"pong": true}, nil
	})
	return d
}

// fastBackoff shortens reconnect delays for the duration of the test.
func fastBackoff(t *testing.T) {
	t.Helper()
	oldMin, oldMax := backoffMin, backoffMax
	backoffMin, backoffMax = 50*time.Millisecond, 400*time.Millisecond
	t.Cleanup(func() { backoffMin, backoffMax = oldMin, oldMax })
}

func runAgent(t *testing.T, cfg Config, d *Dispatcher, opts ...Options) (cancel func()) {
	t.Helper()
	ctx, cancelCtx := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, cfg, d, proto.Hello{Version: "test", OS: "windows", Arch: "amd64", Hostname: "h"}, opts...)
	}()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancelCtx()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Run returned %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Run did not return after cancel")
		}
	}
	t.Cleanup(stop)
	return stop
}

func TestPairThenCall(t *testing.T) {
	e := newRelayEnv(t)
	old := pairPollInterval
	pairPollInterval = 50 * time.Millisecond
	t.Cleanup(func() { pairPollInterval = old })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	codes := make(chan string, 1)
	type result struct {
		cfg Config
		err error
	}
	res := make(chan result, 1)
	go func() {
		cfg, err := Pair(ctx, e.url+"/", func(code string) { codes <- code })
		res <- result{cfg, err}
	}()

	var code string
	select {
	case code = <-codes:
	case r := <-res:
		t.Fatalf("Pair returned early: %+v", r)
	case <-ctx.Done():
		t.Fatal("no code shown")
	}
	if !regexp.MustCompile(`^\d{3}-\d{3}$`).MatchString(code) {
		t.Fatalf("code %q is not shown as 482-913", code)
	}
	if st, b := e.do(t, "POST", "/api/pair/claim", map[string]string{"code": code, "name": "laptop"}); st != http.StatusOK {
		t.Fatalf("claim: %d %s", st, b)
	}
	var r result
	select {
	case r = <-res:
	case <-ctx.Done():
		t.Fatal("Pair did not finish after claim")
	}
	if r.err != nil {
		t.Fatalf("Pair: %v", r.err)
	}
	cfg := r.cfg
	if cfg.DeviceID == "" || cfg.Secret == "" || cfg.RelayURL != e.url || cfg.Paused {
		t.Fatalf("Pair config: %+v (relay %s)", cfg, e.url)
	}

	// Config round-trips through disk with restricted permissions.
	path := filepath.Join(t.TempDir(), "sub", "config.json")
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	checkConfigPerms(t, path)
	got, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got != cfg {
		t.Fatalf("LoadConfig = %+v, want %+v", got, cfg)
	}

	runAgent(t, got, pingDispatcher())
	waitUntil(t, 3*time.Second, "device online", func() bool { return e.online(t, cfg.DeviceID) })
	resp := e.call(t, cfg.DeviceID, proto.OpPing)
	if !resp.OK || string(resp.Result) != `{"pong":true}` {
		t.Fatalf("ping: %+v", resp)
	}
	if resp := e.call(t, "laptop", "no_such_op"); resp.OK || resp.Error != proto.ErrUnknownOp {
		t.Fatalf("unknown op: %+v", resp)
	}
}

func TestPairExpired(t *testing.T) {
	old := pairPollInterval
	pairPollInterval = 10 * time.Millisecond
	t.Cleanup(func() { pairPollInterval = old })
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			w.Write([]byte(`{"pair_id":"p1","code":"123456"}`))
			return
		}
		w.Write([]byte(`{"status":"expired"}`))
	}))
	defer hs.Close()
	var shown string
	_, err := Pair(context.Background(), hs.URL, func(c string) { shown = c })
	if !errors.Is(err, ErrPairExpired) {
		t.Fatalf("Pair err = %v, want ErrPairExpired", err)
	}
	if shown != "123-456" {
		t.Fatalf("shown %q", shown)
	}
}

func addDevice(t *testing.T, e *relayEnv, id, name string) Config {
	t.Helper()
	secret := "secret-" + id
	if err := e.srv.Store().Add(relay.Device{ID: id, Name: name, SecretHash: relay.HashSecret(secret)}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	return Config{RelayURL: e.url, DeviceID: id, Secret: secret}
}

func TestReconnectAfterRelayRestart(t *testing.T) {
	fastBackoff(t)
	e := newRelayEnv(t)
	cfg := addDevice(t, e, "dev1", "laptop")
	runAgent(t, cfg, pingDispatcher())
	waitUntil(t, 3*time.Second, "device online", func() bool { return e.online(t, "dev1") })

	// Restart: kill the relay with its connections, start a new one on the
	// same address from the same devices.json.
	e.stop()
	e.start(t)
	waitUntil(t, 5*time.Second, "device online after relay restart", func() bool { return e.online(t, "dev1") })
	if resp := e.call(t, "dev1", proto.OpPing); !resp.OK {
		t.Fatalf("ping after restart: %+v", resp)
	}
}

func TestPausedSentAfterHelloAndEvents(t *testing.T) {
	fastBackoff(t)
	hellos := make(chan proto.Hello, 4)
	events := make(chan proto.Event, 4)
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/ws/device" || r.Header.Get("Authorization") != "Bearer s3cret" {
			http.Error(w, "bad", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		ctx := r.Context()
		var h proto.Hello
		if err := wsjson.Read(ctx, c, &h); err != nil {
			return
		}
		hellos <- h
		var ev proto.Event
		if err := wsjson.Read(ctx, c, &ev); err != nil {
			return
		}
		events <- ev
		wsjson.Write(ctx, c, proto.Event{Event: proto.EventRenamed, Name: "новое имя"})
		c.Read(ctx) // hold until the agent goes away
	}))
	defer hs.Close()

	got := make(chan proto.Event, 1)
	cfg := Config{RelayURL: hs.URL, DeviceID: "dev9", Secret: "s3cret", Paused: true}
	runAgent(t, cfg, NewDispatcher(), Options{OnEvent: func(ev proto.Event) { got <- ev }})

	select {
	case h := <-hellos:
		if h.DeviceID != "dev9" || h.Version != "test" {
			t.Fatalf("hello: %+v", h)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no hello")
	}
	select {
	case ev := <-events:
		if ev.Event != proto.EventPaused || ev.Value == nil || !*ev.Value {
			t.Fatalf("event after hello: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no paused event")
	}
	select {
	case ev := <-got:
		if ev.Event != proto.EventRenamed || ev.Name != "новое имя" {
			t.Fatalf("OnEvent: %+v", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("OnEvent not called")
	}
}

func TestDispatcherUnknownOpAndPanic(t *testing.T) {
	d := NewDispatcher()
	d.Register("boom", func(ctx context.Context, args json.RawMessage) (any, error) {
		panic("kaboom")
	})
	d.Register("fail", func(ctx context.Context, args json.RawMessage) (any, error) {
		return nil, errors.New("no_interactive_session")
	})
	d.Register("echo", func(ctx context.Context, args json.RawMessage) (any, error) {
		return args, nil
	})
	ctx := context.Background()

	resp := d.Handle(ctx, proto.Request{ID: "1", Op: "nope"})
	if resp.ID != "1" || resp.OK || resp.Error != proto.ErrUnknownOp {
		t.Fatalf("unknown op: %+v", resp)
	}
	resp = d.Handle(ctx, proto.Request{ID: "2", Op: "boom"})
	if resp.ID != "2" || resp.OK || resp.Error == "" || !regexp.MustCompile(`panic.*kaboom`).MatchString(resp.Error) {
		t.Fatalf("panic: %+v", resp)
	}
	resp = d.Handle(ctx, proto.Request{ID: "3", Op: "fail"})
	if resp.OK || resp.Error != "no_interactive_session" {
		t.Fatalf("error: %+v", resp)
	}
	resp = d.Handle(ctx, proto.Request{ID: "4", Op: "echo", Args: json.RawMessage(`{"a":1}`)})
	if !resp.OK || resp.Error != "" || string(resp.Result) != `{"a":1}` {
		t.Fatalf("echo: %+v", resp)
	}
	// Zero-value dispatcher is usable.
	var zero Dispatcher
	if resp := zero.Handle(ctx, proto.Request{ID: "5", Op: "ping"}); resp.Error != proto.ErrUnknownOp {
		t.Fatalf("zero dispatcher: %+v", resp)
	}
}

func TestBackoff(t *testing.T) {
	b := backoff{min: time.Second, max: 30 * time.Second}
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30}
	for i, w := range want {
		d := b.next()
		base := w * time.Second
		if d < base*8/10 || d > base*12/10 {
			t.Fatalf("step %d: %v not within ±20%% of %v", i, d, base)
		}
	}
	b.reset()
	if d := b.next(); d < 800*time.Millisecond || d > 1200*time.Millisecond {
		t.Fatalf("after reset: %v", d)
	}
}

func TestWSURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://relay.example.org":   "wss://relay.example.org/ws/device",
		"https://relay.example.org/":  "wss://relay.example.org/ws/device",
		"http://127.0.0.1:8790":       "ws://127.0.0.1:8790/ws/device",
		"https://example.com/prefix/": "wss://example.com/prefix/ws/device",
	} {
		got, err := wsURL(in)
		if err != nil || got != want {
			t.Errorf("wsURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, ok := range []string{"http://localhost:1", "http://[::1]:1", "http://127.0.0.2"} {
		if _, err := wsURL(ok); err != nil {
			t.Errorf("wsURL(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"ftp://x", "http://example.com", "http://10.0.0.1:8790", "https://", "relay.example.org"} {
		if _, err := wsURL(bad); err == nil {
			t.Errorf("wsURL(%q) must fail", bad)
		}
	}
	// Run and Pair refuse plain http to a remote host before any traffic.
	if err := Run(context.Background(), Config{RelayURL: "http://example.com", DeviceID: "d", Secret: "s"}, NewDispatcher(), proto.Hello{}); err == nil {
		t.Error("Run with remote http must fail")
	}
	if _, err := Pair(context.Background(), "http://example.com", func(string) { t.Error("code shown") }); err == nil {
		t.Error("Pair with remote http must fail")
	}
}

func TestCheckConfigWritable(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a", "b", "config.json")
	if err := CheckConfigWritable(path); err != nil {
		t.Fatalf("CheckConfigWritable: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 0 {
		t.Fatalf("probe file left behind: %v", entries)
	}
	// Parent "directory" is a regular file: cannot be created.
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckConfigWritable(filepath.Join(file, "config.json")); err == nil {
		t.Fatal("CheckConfigWritable must fail when the directory cannot be created")
	}
}

// The temp file must be private from the moment it exists, before any byte
// of the secret is written.
func TestTempFilePrivateFromCreation(t *testing.T) {
	f, err := createPrivateTemp(t.TempDir())
	if err != nil {
		t.Fatalf("createPrivateTemp: %v", err)
	}
	defer os.Remove(f.Name())
	defer f.Close()
	checkConfigPerms(t, f.Name())
}

// R10: a call keeps running when the relay connection drops; its ctx is
// the agent's, not the connection's.
func TestHandlerSurvivesReconnect(t *testing.T) {
	fastBackoff(t)
	e := newRelayEnv(t)
	cfg := addDevice(t, e, "dev1", "laptop")
	started := make(chan context.Context, 1)
	release := make(chan struct{})
	d := pingDispatcher()
	d.Register("slow", func(ctx context.Context, _ json.RawMessage) (any, error) {
		started <- ctx
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, ctx.Err()
	})
	stop := runAgent(t, cfg, d)
	waitUntil(t, 3*time.Second, "device online", func() bool { return e.online(t, "dev1") })

	go func() { // the relay dies under this call: its HTTP error is expected
		b, _ := json.Marshal(map[string]any{"op": "slow", "timeout_sec": 30})
		req, _ := http.NewRequest("POST", e.url+"/api/devices/dev1/call", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+e.token)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	var hctx context.Context
	select {
	case hctx = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("handler not started")
	}
	e.stop()
	e.start(t)
	waitUntil(t, 5*time.Second, "device online after relay restart", func() bool { return e.online(t, "dev1") })
	if err := hctx.Err(); err != nil {
		t.Fatalf("handler ctx cancelled by the reconnect: %v", err)
	}
	if n := d.InFlight(); n != 1 {
		t.Fatalf("InFlight = %d, want 1", n)
	}
	// Stopping the agent itself does cancel it.
	stop()
	select {
	case <-hctx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("handler ctx not cancelled when the agent stopped")
	}
	close(release)
}

// R11: CancelInFlight (the pause) stops running calls; they answer paused.
func TestDispatcherCancelInFlight(t *testing.T) {
	d := NewDispatcher()
	var paused bool
	var mu sync.Mutex
	d.SetGate(func(string) error {
		mu.Lock()
		defer mu.Unlock()
		if paused {
			return errors.New(proto.ErrPaused)
		}
		return nil
	})
	started := make(chan struct{}, 2)
	d.Register("slow", func(ctx context.Context, _ json.RawMessage) (any, error) {
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return "finished", nil
		}
	})
	resps := make(chan proto.Response, 2)
	for i := range 2 {
		go func() { resps <- d.Handle(context.Background(), proto.Request{ID: string(rune('a' + i)), Op: "slow"}) }()
	}
	<-started
	<-started
	if n := d.InFlight(); n != 2 {
		t.Fatalf("InFlight = %d, want 2", n)
	}
	mu.Lock()
	paused = true
	mu.Unlock()
	if n := d.CancelInFlight(); n != 2 {
		t.Fatalf("CancelInFlight = %d, want 2", n)
	}
	for range 2 {
		select {
		case r := <-resps:
			if r.OK || r.Error != proto.ErrPaused {
				t.Fatalf("response %+v, want error %s", r, proto.ErrPaused)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("call not stopped by CancelInFlight")
		}
	}
	if n := d.InFlight(); n != 0 {
		t.Fatalf("InFlight after = %d", n)
	}
	if r := d.Handle(context.Background(), proto.Request{ID: "c", Op: "slow"}); r.Error != proto.ErrPaused {
		t.Fatalf("call during pause: %+v", r)
	}
}

// R12: after a 401 the agent waits unauthorizedBackoff, not the short backoff.
func TestUnauthorizedBacksOffLong(t *testing.T) {
	fastBackoff(t)
	old := unauthorizedBackoff
	unauthorizedBackoff = time.Hour
	defer func() { unauthorizedBackoff = old }()
	var mu sync.Mutex
	attempts := 0
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		attempts++
		mu.Unlock()
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer hs.Close()
	runAgent(t, Config{RelayURL: hs.URL, DeviceID: "d", Secret: "bad"}, NewDispatcher())
	time.Sleep(800 * time.Millisecond) // the short backoff would retry several times
	mu.Lock()
	defer mu.Unlock()
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}
