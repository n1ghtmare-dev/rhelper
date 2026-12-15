package relay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// addDevice registers a device directly in the store and returns its secret.
func (e *testEnv) addDevice(t *testing.T, id, name string) string {
	t.Helper()
	secret := randomToken(32)
	if err := e.srv.store.Add(Device{ID: id, Name: name, SecretHash: HashSecret(secret)}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	return secret
}

// dialAgent opens the device WebSocket with secret (no Hello sent).
func (e *testEnv) dialAgent(t *testing.T, secret string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	url := "ws" + strings.TrimPrefix(e.http.URL, "http") + "/ws/device"
	c, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + secret}},
	})
	if c != nil {
		t.Cleanup(func() { c.CloseNow() })
	}
	return c, resp, err
}

// connectAgent dials, sends Hello and waits until the relay sees it online.
func (e *testEnv) connectAgent(t *testing.T, id, secret string) *websocket.Conn {
	t.Helper()
	c, _, err := e.dialAgent(t, secret)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, c, proto.Hello{DeviceID: id, Version: "1.0.0", OS: "windows", Arch: "amd64", Hostname: "host"}); err != nil {
		t.Fatalf("hello: %v", err)
	}
	waitFor(t, func() bool { return e.srv.online(id) })
	return c
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in 3s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// serveAgent answers requests with handler until the connection closes.
// handler returning nil means "do not answer".
func serveAgent(c *websocket.Conn, handler func(proto.Request) *proto.Response) {
	go func() {
		for {
			_, data, err := c.Read(context.Background())
			if err != nil {
				return
			}
			var req proto.Request
			if proto.IsEvent(data) || json.Unmarshal(data, &req) != nil {
				continue // events (e.g. "renamed" on connect) are not calls
			}
			if resp := handler(req); resp != nil {
				_ = wsjson.Write(context.Background(), c, resp)
			}
		}
	}()
}

func pong(req proto.Request) *proto.Response {
	return &proto.Response{ID: req.ID, OK: true, Result: json.RawMessage(`{"pong":true}`)}
}

func (e *testEnv) call(t *testing.T, device string, body any) (int, proto.Response, time.Duration) {
	t.Helper()
	start := time.Now()
	code, b := e.do(t, "POST", "/api/devices/"+device+"/call", e.token, body)
	took := time.Since(start)
	var resp proto.Response
	if code == http.StatusOK {
		if err := json.Unmarshal(b, &resp); err != nil {
			t.Fatalf("decode call: %v (%s)", err, b)
		}
	}
	return code, resp, took
}

func TestCallRoundTrip(t *testing.T) {
	e := newTestEnv(t)
	secret := e.addDevice(t, "dev1", "laptop")
	c := e.connectAgent(t, "dev1", secret)
	serveAgent(c, pong)

	code, resp, _ := e.call(t, "dev1", map[string]any{"op": proto.OpPing})
	if code != http.StatusOK || !resp.OK || resp.Error != "" || string(resp.Result) != `{"pong":true}` {
		t.Fatalf("call: %d %+v", code, resp)
	}
	d, _ := e.srv.store.ByID("dev1")
	if d.OS != "windows" || d.Version != "1.0.0" || d.LastSeen.IsZero() {
		t.Fatalf("Hello not recorded: %+v", d)
	}

	// Without a controller token the call endpoint is closed.
	if code, _ := e.do(t, "POST", "/api/devices/dev1/call", "", map[string]any{"op": "ping"}); code != http.StatusUnauthorized {
		t.Fatalf("call without token: %d", code)
	}
	// Unknown device → 404.
	if code, _, _ := e.call(t, "nope", map[string]any{"op": "ping"}); code != http.StatusNotFound {
		t.Fatalf("unknown device: %d", code)
	}
}

func TestCallByName(t *testing.T) {
	e := newTestEnv(t)
	secret := e.addDevice(t, "dev1", "Ноут-мамы")
	c := e.connectAgent(t, "dev1", secret)
	got := make(chan string, 1)
	serveAgent(c, func(req proto.Request) *proto.Response {
		got <- req.Op
		return pong(req)
	})
	code, resp, _ := e.call(t, "%D0%9D%D0%BE%D1%83%D1%82-%D0%BC%D0%B0%D0%BC%D1%8B", map[string]any{"op": proto.OpSysInfo})
	if code != http.StatusOK || !resp.OK {
		t.Fatalf("call by name: %d %+v", code, resp)
	}
	if op := <-got; op != proto.OpSysInfo {
		t.Fatalf("agent got op %q", op)
	}
}

func TestCallOffline(t *testing.T) {
	e := newTestEnv(t)
	e.addDevice(t, "dev1", "laptop")
	code, resp, took := e.call(t, "dev1", map[string]any{"op": "ping"})
	if code != http.StatusOK || resp.OK || resp.Error != proto.ErrOffline {
		t.Fatalf("offline: %d %+v", code, resp)
	}
	if took > time.Second {
		t.Fatalf("offline took %v", took)
	}
}

func TestCallAgentDropsMidCall(t *testing.T) {
	e := newTestEnv(t)
	secret := e.addDevice(t, "dev1", "laptop")
	c := e.connectAgent(t, "dev1", secret)
	serveAgent(c, func(req proto.Request) *proto.Response {
		c.CloseNow()
		return nil
	})
	code, resp, took := e.call(t, "dev1", map[string]any{"op": "exec", "timeout_sec": 60})
	if code != http.StatusOK || resp.OK || resp.Error == "" {
		t.Fatalf("drop: %d %+v", code, resp)
	}
	if took > 2*time.Second {
		t.Fatalf("drop took %v", took)
	}
	waitFor(t, func() bool { return !e.srv.online("dev1") })
}

func TestCallTimeout(t *testing.T) {
	e := newTestEnv(t)
	e.srv.callGrace = 200 * time.Millisecond
	secret := e.addDevice(t, "dev1", "laptop")
	c := e.connectAgent(t, "dev1", secret)
	serveAgent(c, func(proto.Request) *proto.Response { return nil })
	code, resp, took := e.call(t, "dev1", map[string]any{"op": "exec", "timeout_sec": 1})
	if code != http.StatusOK || resp.OK || resp.Error != proto.ErrTimeout {
		t.Fatalf("timeout: %d %+v", code, resp)
	}
	if took < 1100*time.Millisecond || took > 3*time.Second {
		t.Fatalf("timeout took %v, want ~1.2s", took)
	}
	// The connection stays usable and the pending map is cleaned up.
	if !e.srv.online("dev1") {
		t.Fatal("device went offline after timeout")
	}
	waitFor(t, func() bool { return e.srv.hub.pendingCount("dev1") == 0 })
}

func TestPausedRejects(t *testing.T) {
	e := newTestEnv(t)
	secret := e.addDevice(t, "dev1", "laptop")
	c := e.connectAgent(t, "dev1", secret)
	serveAgent(c, pong)

	on, off := true, false
	ctx := context.Background()
	if err := wsjson.Write(ctx, c, proto.Event{Event: proto.EventPaused, Value: &on}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { d, _ := e.srv.store.ByID("dev1"); return d.Paused })

	code, resp, _ := e.call(t, "dev1", map[string]any{"op": "ping"})
	if code != http.StatusOK || resp.OK || resp.Error != proto.ErrPaused {
		t.Fatalf("paused: %d %+v", code, resp)
	}
	code, body := e.do(t, "GET", "/api/devices", e.token, nil)
	var list []map[string]any
	if err := json.Unmarshal(body, &list); err != nil || code != http.StatusOK {
		t.Fatalf("devices: %d %s", code, body)
	}
	if len(list) != 1 || list[0]["paused"] != true || list[0]["online"] != true {
		t.Fatalf("devices list: %s", body)
	}

	if err := wsjson.Write(ctx, c, proto.Event{Event: proto.EventPaused, Value: &off}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { d, _ := e.srv.store.ByID("dev1"); return !d.Paused })
	if _, resp, _ := e.call(t, "dev1", map[string]any{"op": "ping"}); !resp.OK {
		t.Fatalf("after unpause: %+v", resp)
	}
}

// readEvent reads messages from the agent's socket until an Event arrives.
func readEvent(t *testing.T, c *websocket.Conn) proto.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("no event: %v", err)
		}
		if !proto.IsEvent(data) {
			continue
		}
		var ev proto.Event
		if err := json.Unmarshal(data, &ev); err != nil {
			t.Fatal(err)
		}
		return ev
	}
}

// TestRenameNotifiesAgent: the agent learns its name on connect and every
// rename (PATCH /api/devices/{id}) is pushed to it as Event{renamed}, so the
// tray title follows.
func TestRenameNotifiesAgent(t *testing.T) {
	e := newTestEnv(t)
	secret := e.addDevice(t, "dev1", "laptop")
	c := e.connectAgent(t, "dev1", secret)
	if ev := readEvent(t, c); ev.Event != proto.EventRenamed || ev.Name != "laptop" {
		t.Fatalf("on connect: %+v", ev)
	}
	if code, body := e.do(t, "PATCH", "/api/devices/dev1", e.token, map[string]string{"name": "Ноут мамы"}); code != http.StatusOK {
		t.Fatalf("patch: %d %s", code, body)
	}
	if ev := readEvent(t, c); ev.Event != proto.EventRenamed || ev.Name != "Ноут мамы" {
		t.Fatalf("after rename: %+v", ev)
	}
	// Renaming an offline device just works.
	c.CloseNow()
	waitFor(t, func() bool { return !e.srv.online("dev1") })
	if code, body := e.do(t, "PATCH", "/api/devices/dev1", e.token, map[string]string{"name": "laptop2"}); code != http.StatusOK {
		t.Fatalf("patch offline: %d %s", code, body)
	}
}

func TestWrongDeviceSecret(t *testing.T) {
	e := newTestEnv(t)
	e.addDevice(t, "dev1", "laptop")
	_, resp, err := e.dialAgent(t, "wrong-secret")
	if err == nil {
		t.Fatal("dial with wrong secret succeeded")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401, got %v", resp)
	}
	_, resp, err = e.dialAgent(t, "")
	if err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no secret: %v %v", resp, err)
	}
}

func TestNewConnectionReplacesOld(t *testing.T) {
	e := newTestEnv(t)
	e.srv.callGrace = 200 * time.Millisecond
	secret := e.addDevice(t, "dev1", "laptop")
	old := e.connectAgent(t, "dev1", secret)
	inCall := make(chan struct{})
	serveAgent(old, func(proto.Request) *proto.Response { close(inCall); return nil })

	type result struct {
		resp proto.Response
		took time.Duration
	}
	done := make(chan result, 1)
	go func() {
		_, resp, took := e.call(t, "dev1", map[string]any{"op": "exec", "timeout_sec": 30})
		done <- result{resp, took}
	}()
	<-inCall

	// A second connection takes over; the pending call on the old one fails fast.
	nc := e.connectAgent(t, "dev1", secret)
	serveAgent(nc, pong)
	select {
	case r := <-done:
		if r.resp.OK || r.resp.Error != proto.ErrDisconnected {
			t.Fatalf("old call: %+v", r.resp)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending call on replaced connection hangs")
	}
	// The old socket is closed by the relay.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, _, err := old.Read(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("old conn not closed: %v", err)
	}
	if _, resp, _ := e.call(t, "dev1", map[string]any{"op": "ping"}); !resp.OK {
		t.Fatalf("call on new conn: %+v", resp)
	}
	if !e.srv.online("dev1") {
		t.Fatal("device offline after old conn closed")
	}
}

func TestDeleteDropsConnection(t *testing.T) {
	e := newTestEnv(t)
	secret := e.addDevice(t, "dev1", "laptop")
	c := e.connectAgent(t, "dev1", secret)
	if code, body := e.do(t, "DELETE", "/api/devices/dev1", e.token, nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", code, body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var err error
	for err == nil { // skip the "renamed" event sent on connect
		_, _, err = c.Read(ctx)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("conn not closed after delete: %v", err)
	}
	if e.srv.online("dev1") {
		t.Fatal("deleted device still online")
	}
}

func TestHelloMustComeFirst(t *testing.T) {
	e := newTestEnv(t)
	secret := e.addDevice(t, "dev1", "laptop")
	c, _, err := e.dialAgent(t, secret)
	if err != nil {
		t.Fatal(err)
	}
	on := true
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, c, proto.Event{Event: proto.EventPaused, Value: &on}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Read(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("relay accepted event before Hello: %v", err)
	}
	if e.srv.online("dev1") {
		t.Fatal("online without Hello")
	}
}

func TestCallBadBody(t *testing.T) {
	e := newTestEnv(t)
	e.addDevice(t, "dev1", "laptop")
	if code, _, _ := e.call(t, "dev1", map[string]any{"args": map[string]any{}}); code != http.StatusBadRequest {
		t.Fatalf("missing op: %d", code)
	}
}

func TestStaticFiles(t *testing.T) {
	dl := t.TempDir()
	e := newTestEnv(t)
	e.srv.cfg.DownloadDir = dl
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dl, "install.ps1"), []byte("ps1"), 0o644))
	must(os.WriteFile(filepath.Join(dl, "install.sh"), []byte("sh"), 0o644))
	must(os.MkdirAll(filepath.Join(dl, "sub"), 0o755))
	must(os.WriteFile(filepath.Join(dl, "rh-agent-windows-amd64.exe"), []byte("exe"), 0o644))

	for path, want := range map[string]string{"/i": "ps1", "/i.sh": "sh", "/dl/rh-agent-windows-amd64.exe": "exe"} {
		code, body := e.do(t, "GET", path, "", nil)
		if code != http.StatusOK || string(body) != want {
			t.Fatalf("GET %s: %d %q", path, code, body)
		}
	}
	for _, path := range []string{"/dl/", "/dl/sub", "/dl/missing", "/dl/../relay.json", "/dl/%2e%2e/devices.json"} {
		if code, body := e.do(t, "GET", path, "", nil); code != http.StatusNotFound {
			t.Fatalf("GET %s: %d %q", path, code, body)
		}
	}
	must(os.Remove(filepath.Join(dl, "install.ps1")))
	if code, _ := e.do(t, "GET", "/i", "", nil); code != http.StatusNotFound {
		t.Fatalf("missing install.ps1: %d", code)
	}
}

// Installers are served as UTF-8 text (PS 5.1 Invoke-RestMethod decodes by
// the charset; without it Cyrillic in install.ps1 turns into mojibake). /i
// drops the BOM install.ps1 is stored with: PS 5.1 irm keeps it as U+FEFF
// and iex then runs the first comment line as a command. /dl/install.ps1
// (saved and run as a file) keeps it.
func TestInstallerContentType(t *testing.T) {
	dl := t.TempDir()
	e := newTestEnv(t)
	e.srv.cfg.DownloadDir = dl
	// Without an explicit type ServeContent would use the server's MIME
	// table (/etc/mime.types: .sh → application/x-sh) or sniff the body:
	// these bodies sniff as text/html.
	ps1 := "\xEF\xBB\xBF<html> Write-Host 'Готово'\r\n"
	sh := "<html> echo 'Готово'\n"
	for name, body := range map[string]string{"install.ps1": ps1, "install.sh": sh, "manifest.json": "{}"} {
		if err := os.WriteFile(filepath.Join(dl, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ path, body, ctype string }{
		{"/i", ps1[len(utf8BOM):], "text/plain; charset=utf-8"},
		{"/i.sh", sh, "text/plain; charset=utf-8"},
		{"/dl/install.ps1", ps1, ""},
		{"/dl/manifest.json", "{}", "application/json"},
	} {
		resp, err := e.http.Client().Get(e.http.URL + c.path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(b) != c.body {
			t.Fatalf("GET %s: %d %q", c.path, resp.StatusCode, b)
		}
		if got := resp.Header.Get("Content-Type"); c.ctype != "" && got != c.ctype {
			t.Fatalf("GET %s: Content-Type %q, want %q", c.path, got, c.ctype)
		}
	}
}

// An installer over the in-memory limit of /i is an error, not a silently
// truncated script.
func TestInstallerTooLarge(t *testing.T) {
	dl := t.TempDir()
	e := newTestEnv(t)
	e.srv.cfg.DownloadDir = dl
	big := utf8BOM + strings.Repeat("#", maxInstallerSize)
	if err := os.WriteFile(filepath.Join(dl, "install.ps1"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, body := e.do(t, "GET", "/i", "", nil); code != http.StatusInternalServerError {
		t.Fatalf("GET /i (%d bytes): %d, %d bytes", len(big), code, len(body))
	}
	if err := os.WriteFile(filepath.Join(dl, "install.ps1"), []byte(big[:maxInstallerSize]), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, body := e.do(t, "GET", "/i", "", nil); code != http.StatusOK || len(body) != maxInstallerSize-len(utf8BOM) {
		t.Fatalf("GET /i at the limit: %d, %d bytes", code, len(body))
	}
}

func TestAddControllerToken(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	tok, err := AddControllerToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ControllerTokens) != 1 || cfg.ControllerTokens[0] != tok || cfg.Listen != DefaultListen {
		t.Fatalf("cfg after first token: %+v", cfg)
	}
	cfg.DownloadDir = "/srv/dl"
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(dir, "relay.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	tok2, err := AddControllerToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ControllerTokens) != 2 || cfg.ControllerTokens[1] != tok2 || cfg.DownloadDir != "/srv/dl" {
		t.Fatalf("cfg after second token: %+v", cfg)
	}
}
