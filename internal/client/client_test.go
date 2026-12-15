package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/relaytest"
)

func pingHandler(req proto.Request) (any, error) {
	if req.Op == proto.OpPing {
		return map[string]bool{"pong": true}, nil
	}
	return nil, errors.New(proto.ErrUnknownOp)
}

func TestClientCallsRelay(t *testing.T) {
	env := relaytest.Start(t)
	c := client.New(env.URL, env.Token)
	ctx := context.Background()

	env.Connect(t, "pc", "windows", pingHandler)
	var out struct {
		Pong bool `json:"pong"`
	}
	if err := c.Call(ctx, "pc", proto.OpPing, nil, &out); err != nil {
		t.Fatalf("Call ping: %v", err)
	}
	if !out.Pong {
		t.Fatal("pong = false")
	}

	// A device that was online and dropped: offline since its last_seen.
	gone := env.Connect(t, "laptop", "windows", pingHandler)
	gone.Close()
	env.WaitOnline(t, "laptop", false)
	err := c.Call(ctx, "laptop", proto.OpPing, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "офлайн") || !strings.Contains(err.Error(), "laptop") {
		t.Fatalf("offline error = %v", err)
	}
	if !strings.Contains(err.Error(), " с ") {
		t.Fatalf("offline error has no last_seen: %v", err)
	}
	var ce *client.Error
	if !errors.As(err, &ce) || ce.Code != proto.ErrOffline {
		t.Fatalf("error is not *client.Error{device_offline}: %#v", err)
	}

	// Never connected.
	env.AddDevice(t, "never")
	if err := c.Call(ctx, "never", proto.OpPing, nil, nil); err == nil || !strings.Contains(err.Error(), "офлайн") {
		t.Fatalf("never-connected error = %v", err)
	}

	// Unknown device.
	if err := c.Call(ctx, "nope", proto.OpPing, nil, nil); err == nil || !strings.Contains(err.Error(), "не найдено") {
		t.Fatalf("unknown device error = %v", err)
	}
}

func TestClientErrorTexts(t *testing.T) {
	env := relaytest.Start(t)
	c := client.New(env.URL, env.Token)
	env.Connect(t, "srv", "windows", func(req proto.Request) (any, error) {
		return nil, errors.New(proto.ErrNoDesktop)
	})
	err := c.Call(context.Background(), "srv", proto.OpScreenshot, proto.ScreenshotArgs{}, nil)
	if err == nil || !strings.Contains(err.Error(), "на устройстве никто не вошёл в систему — доступны только команды") {
		t.Fatalf("no desktop error = %v", err)
	}
	env.Connect(t, "other", "windows", func(req proto.Request) (any, error) {
		return nil, errors.New("file too big")
	})
	if err := c.Call(context.Background(), "other", proto.OpFileRead, nil, nil); err == nil || !strings.Contains(err.Error(), "file too big") {
		t.Fatalf("plain error = %v", err)
	}
}

func TestClientExecTimeoutInArgs(t *testing.T) {
	env := relaytest.Start(t)
	c := client.New(env.URL, env.Token)
	got := make(chan proto.ExecArgs, 2)
	env.Connect(t, "pc", "windows", func(req proto.Request) (any, error) {
		var a proto.ExecArgs
		_ = json.Unmarshal(req.Args, &a)
		got <- a
		return proto.ExecResult{Stdout: "ok"}, nil
	})
	var res proto.ExecResult
	if err := c.Call(context.Background(), "pc", proto.OpExec, proto.ExecArgs{Command: "x"}, &res); err != nil {
		t.Fatal(err)
	}
	if a := <-got; a.TimeoutSec != proto.ExecDefaultTimeoutSec {
		t.Fatalf("timeout_sec in args = %d, want %d", a.TimeoutSec, proto.ExecDefaultTimeoutSec)
	}
	if err := c.Call(context.Background(), "pc", proto.OpExec, proto.ExecArgs{Command: "x", TimeoutSec: 7}, &res); err != nil {
		t.Fatal(err)
	}
	if a := <-got; a.TimeoutSec != 7 {
		t.Fatalf("timeout_sec in args = %d, want 7", a.TimeoutSec)
	}
	if res.Stdout != "ok" {
		t.Fatalf("stdout = %q", res.Stdout)
	}
}

func TestClientDevicesClaimRenameRemove(t *testing.T) {
	env := relaytest.Start(t)
	c := client.New(env.URL, env.Token)
	ctx := context.Background()

	code, b := env.Do(t, "POST", "/api/pair/start", nil)
	if code != 200 {
		t.Fatalf("pair start %d %s", code, b)
	}
	var start struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(b, &start)
	d, err := c.Claim(ctx, start.Code[:3]+"-"+start.Code[3:], "home")
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if d.ID == "" || d.Name != "home" {
		t.Fatalf("Claim = %+v", d)
	}
	if _, err := c.Claim(ctx, "000000", "x"); err == nil || !strings.Contains(err.Error(), "код") {
		t.Fatalf("bad code error = %v", err)
	}

	list, err := c.Devices(ctx)
	if err != nil || len(list) != 1 || list[0].Name != "home" || list[0].Online {
		t.Fatalf("Devices = %+v, %v", list, err)
	}
	if d, err := c.Rename(ctx, "home", "office"); err != nil || d.Name != "office" {
		t.Fatalf("Rename = %+v, %v", d, err)
	}
	if err := c.Remove(ctx, "office"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if err := c.Remove(ctx, "office"); err == nil {
		t.Fatal("second Remove succeeded")
	}
	if list, _ := c.Devices(ctx); len(list) != 0 {
		t.Fatalf("Devices after remove = %+v", list)
	}

	bad := client.New(env.URL, "wrong")
	if _, err := bad.Devices(ctx); err == nil || !strings.Contains(err.Error(), "токен") {
		t.Fatalf("bad token error = %v", err)
	}
}

func TestConfigSaveLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "controller.json")
	t.Setenv("RH_CONTROLLER_CONFIG", path)
	if client.ConfigPath() != path {
		t.Fatalf("ConfigPath = %q", client.ConfigPath())
	}
	if _, err := client.Load(); err == nil || !strings.Contains(err.Error(), "setup") {
		t.Fatalf("Load without config = %v", err)
	}
	if err := client.SaveConfig(path, client.Config{RelayURL: "ftp://x", Token: "t"}); err == nil {
		t.Fatal("SaveConfig accepted ftp URL")
	}
	if err := client.SaveConfig(path, client.Config{RelayURL: "https://rh.example.org/", Token: "tok"}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	b, _ := os.ReadFile(path)
	var raw map[string]string
	if err := json.Unmarshal(b, &raw); err != nil || raw["relay_url"] != "https://rh.example.org" || raw["token"] != "tok" {
		t.Fatalf("controller.json = %s", b)
	}
	c, err := client.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.RelayURL() != "https://rh.example.org" {
		t.Fatalf("RelayURL = %q", c.RelayURL())
	}
}
