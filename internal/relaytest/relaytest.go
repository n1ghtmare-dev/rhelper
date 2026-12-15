// Package relaytest runs a real relay.Server over HTTP for tests of the
// controller side (client, MCP server) and provides a fake device agent.
// It is imported only from _test.go files.
package relaytest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/relay"
)

// Env is a running relay with one controller token.
type Env struct {
	URL   string // http://127.0.0.1:port
	Token string // controller token
	Srv   *relay.Server
	HS    *httptest.Server
}

// Start runs a relay in a temporary data dir; it is stopped on test cleanup.
// The relay's log output (os.Stdout) is discarded.
func Start(t testing.TB) *Env {
	t.Helper()
	token, hash := relay.NewToken()
	stdout := os.Stdout
	if devnull, err := os.Open(os.DevNull); err == nil {
		os.Stdout = devnull
		defer func() { os.Stdout = stdout; devnull.Close() }()
	}
	srv, err := relay.New(relay.Config{DataDir: t.TempDir(), ControllerTokenHashes: []string{hash}})
	if err != nil {
		t.Fatalf("relay.New: %v", err)
	}
	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)
	return &Env{URL: hs.URL, Token: token, Srv: srv, HS: hs}
}

// Do sends a request with the controller token and returns status and body.
func (e *Env) Do(t testing.TB, method, path string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// AddDevice pairs a new device named name through the relay's pairing API
// and returns its ID and secret. The device is not connected.
func (e *Env) AddDevice(t testing.TB, name string) (id, secret string) {
	t.Helper()
	code, b := e.Do(t, "POST", "/api/pair/start", nil)
	if code != http.StatusOK {
		t.Fatalf("pair start: %d %s", code, b)
	}
	var start struct {
		PairID string `json:"pair_id"`
		Code   string `json:"code"`
	}
	if err := json.Unmarshal(b, &start); err != nil {
		t.Fatal(err)
	}
	if code, b := e.Do(t, "POST", "/api/pair/claim", map[string]string{"code": start.Code, "name": name}); code != http.StatusOK {
		t.Fatalf("claim: %d %s", code, b)
	}
	code, b = e.Do(t, "GET", "/api/pair/"+start.PairID, nil)
	if code != http.StatusOK {
		t.Fatalf("pair get: %d %s", code, b)
	}
	var st struct {
		DeviceID string `json:"device_id"`
		Secret   string `json:"secret"`
	}
	if err := json.Unmarshal(b, &st); err != nil || st.Secret == "" {
		t.Fatalf("pair get: %s", b)
	}
	return st.DeviceID, st.Secret
}

// Handler answers one request of a fake agent: a result (JSON-encoded into
// Response.Result) or an error (its text becomes Response.Error).
type Handler func(req proto.Request) (any, error)

// FakeAgent is a connected fake device.
type FakeAgent struct {
	ID string
	ws *websocket.Conn
}

// Close drops the device's connection.
func (a *FakeAgent) Close() { a.ws.CloseNow() }

// Connect pairs a device named name with the given OS, connects it and
// serves requests with h until the test ends. It returns once the relay
// reports the device online.
func (e *Env) Connect(t testing.TB, name, goos string, h Handler) *FakeAgent {
	t.Helper()
	id, secret := e.AddDevice(t, name)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(e.URL, "http") + "/ws/device"
	ws, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + secret}},
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ws.SetReadLimit(96 << 20)
	t.Cleanup(func() { ws.CloseNow() })
	if err := wsjson.Write(ctx, ws, proto.Hello{DeviceID: id, Version: "1.0.0", OS: goos, Arch: "amd64", Hostname: name}); err != nil {
		t.Fatalf("hello: %v", err)
	}
	go func() {
		for {
			_, data, err := ws.Read(context.Background())
			if err != nil {
				return
			}
			var req proto.Request
			if proto.IsEvent(data) || json.Unmarshal(data, &req) != nil {
				continue // events (e.g. "renamed" on connect) are not calls
			}
			go func() {
				resp := proto.Response{ID: req.ID}
				res, err := h(req)
				if err != nil {
					resp.Error = err.Error()
				} else {
					resp.OK = true
					if res != nil {
						resp.Result, _ = json.Marshal(res)
					}
				}
				_ = wsjson.Write(context.Background(), ws, resp)
			}()
		}
	}()
	e.WaitOnline(t, name, true)
	return &FakeAgent{ID: id, ws: ws}
}

// WaitOnline waits up to 5 s until the device's online flag equals want.
func (e *Env) WaitOnline(t testing.TB, name string, want bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, b := e.Do(t, "GET", "/api/devices", nil)
		var list []struct {
			Name   string `json:"name"`
			Online bool   `json:"online"`
		}
		_ = json.Unmarshal(b, &list)
		for _, d := range list {
			if d.Name == name && d.Online == want {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("device %q online=%v not reached in 5s", name, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
