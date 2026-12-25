package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/agent/ops"
	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/mcpserver"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/relaytest"
)

// connect runs the MCP server for c over in-memory transports and returns a client session.
func connect(t *testing.T, c *client.Client) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := mcpserver.New(c).Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool %s: %v", name, err)
	}
	return res
}

func text(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func TestMCPToolsListed(t *testing.T) {
	env := relaytest.Start(t)
	cs := connect(t, client.New(env.URL, env.Token))
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, tool := range res.Tools {
		have[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("tool %s has no description", tool.Name)
		}
		if tool.Name == "rh_exec" {
			b, _ := json.Marshal(tool.InputSchema)
			var s struct {
				Required []string `json:"required"`
			}
			_ = json.Unmarshal(b, &s)
			sort.Strings(s.Required)
			if strings.Join(s.Required, ",") != "command" {
				t.Errorf("rh_exec required = %v (schema %s)", s.Required, b)
			}
		}
	}
	want := []string{"rh_devices", "rh_pair", "rh_rename", "rh_unpair", "rh_exec", "rh_sysinfo",
		"rh_screenshot", "rh_click", "rh_mouse", "rh_type", "rh_keys", "rh_push_file",
		"rh_pull_file", "rh_fetch_url", "rh_update", "rh_do", "rh_look", "rh_telegram"}
	for _, n := range want {
		if !have[n] {
			t.Errorf("tool %s is missing", n)
		}
	}
	if len(res.Tools) != len(want) {
		var names []string
		for n := range have {
			names = append(names, n)
		}
		sort.Strings(names)
		t.Errorf("tools = %v", names)
	}
}

func TestMCPExec(t *testing.T) {
	env := relaytest.Start(t)
	got := make(chan proto.ExecArgs, 4)
	execAgent := func(req proto.Request) (any, error) {
		var a proto.ExecArgs
		_ = json.Unmarshal(req.Args, &a)
		got <- a
		return proto.ExecResult{Stdout: "hello from " + a.Shell, ExitCode: 0, DurationMs: 12}, nil
	}
	env.Connect(t, "win", "windows", execAgent)
	env.Connect(t, "nix", "linux", execAgent)
	cs := connect(t, client.New(env.URL, env.Token))

	res := callTool(t, cs, "rh_exec", map[string]any{"device": "win", "command": "Get-Date"})
	if res.IsError {
		t.Fatalf("rh_exec error: %s", text(res))
	}
	out := text(res)
	if !strings.Contains(out, "hello from powershell") || !strings.Contains(out, "exit 0") {
		t.Fatalf("rh_exec text = %q", out)
	}
	a := <-got
	if a.Shell != "powershell" || a.Command != "Get-Date" || a.TimeoutSec != proto.ExecDefaultTimeoutSec {
		t.Fatalf("exec args = %+v", a)
	}

	callTool(t, cs, "rh_exec", map[string]any{"device": "nix", "command": "date", "timeout_sec": 5, "cwd": "/tmp"})
	if a := <-got; a.Shell != "bash" || a.TimeoutSec != 5 || a.Cwd != "/tmp" {
		t.Fatalf("exec args = %+v", a)
	}
	callTool(t, cs, "rh_exec", map[string]any{"device": "win", "command": "ver", "shell": "cmd"})
	if a := <-got; a.Shell != "cmd" {
		t.Fatalf("exec args = %+v", a)
	}
}

func TestMCPExecOfflineIsToolError(t *testing.T) {
	env := relaytest.Start(t)
	env.AddDevice(t, "far")
	cs := connect(t, client.New(env.URL, env.Token))
	res := callTool(t, cs, "rh_exec", map[string]any{"device": "far", "command": "x"})
	if !res.IsError || !strings.Contains(text(res), "офлайн") {
		t.Fatalf("result = %+v %q", res.IsError, text(res))
	}
}

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMCPScreenshotReturnsImage(t *testing.T) {
	env := relaytest.Start(t)
	pic := pngBytes(t, 2, 2)
	var mu sync.Mutex
	var args proto.ScreenshotArgs
	env.Connect(t, "pc", "windows", func(req proto.Request) (any, error) {
		if req.Op != proto.OpScreenshot {
			return nil, errors.New(proto.ErrUnknownOp)
		}
		mu.Lock()
		_ = json.Unmarshal(req.Args, &args)
		mu.Unlock()
		return proto.Screenshot{PNGB64: base64.StdEncoding.EncodeToString(pic), Width: 2, Height: 2, Scale: 1}, nil
	})
	cs := connect(t, client.New(env.URL, env.Token))
	res := callTool(t, cs, "rh_screenshot", map[string]any{"device": "pc"})
	if res.IsError {
		t.Fatalf("rh_screenshot error: %s", text(res))
	}
	var img *mcp.ImageContent
	for _, c := range res.Content {
		if ic, ok := c.(*mcp.ImageContent); ok {
			img = ic
		}
	}
	if img == nil {
		t.Fatalf("no image content: %+v", res.Content)
	}
	if img.MIMEType != "image/png" || !bytes.Equal(img.Data, pic) {
		t.Fatalf("image = %s, %d bytes", img.MIMEType, len(img.Data))
	}
	if !strings.Contains(text(res), "2×2") {
		t.Fatalf("text = %q", text(res))
	}
	checkArgs := func(want proto.ScreenshotArgs) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if args != want {
			t.Fatalf("screenshot arguments = %+v, want %+v", args, want)
		}
	}
	checkArgs(proto.ScreenshotArgs{Display: -1, Format: "jpeg"})
	res = callTool(t, cs, "rh_screenshot", map[string]any{"device": "pc", "display": 0, "max_side": 800})
	if res.IsError {
		t.Fatal(text(res))
	}
	checkArgs(proto.ScreenshotArgs{Display: 0, MaxSide: 800, Format: "jpeg"})
	for _, side := range []int{-1, proto.ScreenshotDefaultSide + 1} {
		res = callTool(t, cs, "rh_screenshot", map[string]any{"device": "pc", "max_side": side})
		if !res.IsError || !strings.Contains(text(res), "max_side") {
			t.Fatalf("max_side=%d: %s", side, text(res))
		}
		checkArgs(proto.ScreenshotArgs{Display: 0, MaxSide: 800, Format: "jpeg"})
	}
}

func TestMCPInputTools(t *testing.T) {
	env := relaytest.Start(t)
	type call struct {
		op   string
		args json.RawMessage
	}
	calls := make(chan call, 8)
	env.Connect(t, "pc", "windows", func(req proto.Request) (any, error) {
		if req.Op == proto.OpAct {
			return nil, errors.New(proto.ErrUnknownOp) // an agent from before rh_do
		}
		calls <- call{req.Op, req.Args}
		return map[string]bool{"ok": true}, nil
	})
	cs := connect(t, client.New(env.URL, env.Token))

	check := func(tool string, args map[string]any, op string, want any) {
		t.Helper()
		res := callTool(t, cs, tool, args)
		if res.IsError {
			t.Fatalf("%s error: %s", tool, text(res))
		}
		c := <-calls
		if c.op != op {
			t.Fatalf("%s sent op %q, want %q", tool, c.op, op)
		}
		wb, _ := json.Marshal(want)
		var gotV, wantV any
		_ = json.Unmarshal(c.args, &gotV)
		_ = json.Unmarshal(wb, &wantV)
		gb, _ := json.Marshal(gotV)
		wb, _ = json.Marshal(wantV)
		if string(gb) != string(wb) {
			t.Fatalf("%s args = %s, want %s", tool, gb, wb)
		}
	}
	check("rh_click", map[string]any{"device": "pc", "x": 10, "y": 20}, proto.OpMouse, proto.MouseArgs{Action: "click", X: 10, Y: 20})
	check("rh_click", map[string]any{"device": "pc", "x": 1, "y": 2, "button": "right"}, proto.OpMouse, proto.MouseArgs{Action: "right", X: 1, Y: 2})
	check("rh_click", map[string]any{"device": "pc", "x": 1, "y": 2, "double": true}, proto.OpMouse, proto.MouseArgs{Action: "double", X: 1, Y: 2})
	check("rh_mouse", map[string]any{"device": "pc", "action": "scroll", "x": 5, "y": 6, "dy": -3}, proto.OpMouse, proto.MouseArgs{Action: "scroll", X: 5, Y: 6, Dy: -3})
	check("rh_type", map[string]any{"device": "pc", "text": "Привет"}, proto.OpKeyboard, proto.KeyboardArgs{Text: "Привет"})
	check("rh_keys", map[string]any{"device": "pc", "keys": "win+r"}, proto.OpKeyboard, proto.KeyboardArgs{Keys: "win+r"})
	check("rh_fetch_url", map[string]any{"device": "pc", "url": "https://x/y.zip", "remote_path": `C:\t\y.zip`}, proto.OpDownload, proto.DownloadArgs{URL: "https://x/y.zip", Path: `C:\t\y.zip`})

	if res := callTool(t, cs, "rh_click", map[string]any{"device": "pc", "x": 1, "y": 2, "button": "left-ish"}); !res.IsError {
		t.Fatal("bad button accepted")
	}
}

// realFiles serves file_read/file_write with the agent's real operations.
func realFiles(fail func(req proto.Request) error) relaytest.Handler {
	d := agent.NewDispatcher()
	ops.Register(d)
	return func(req proto.Request) (any, error) {
		if fail != nil {
			if err := fail(req); err != nil {
				return nil, err
			}
		}
		resp := d.Handle(context.Background(), req)
		if !resp.OK {
			return nil, errors.New(resp.Error)
		}
		return resp.Result, nil
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

// Files go in chunks of at most proto.FileChunkSize; both ends replace the
// target only after the last chunk.
func TestMCPPushPullFile(t *testing.T) {
	env := relaytest.Start(t)
	var mu sync.Mutex
	var maxChunk int
	env.Connect(t, "pc", "windows", realFiles(func(req proto.Request) error {
		mu.Lock()
		defer mu.Unlock()
		maxChunk = max(maxChunk, len(req.Args))
		return nil
	}))
	cs := connect(t, client.New(env.URL, env.Token))
	dir := t.TempDir()
	data := make([]byte, 5*proto.FileChunkSize/2) // 5 MiB: three chunks
	for i := range data {
		data[i] = byte(i % 251)
	}
	src := filepath.Join(dir, "a.bin")
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(dir, "remote", "sub", "a.bin")
	res := callTool(t, cs, "rh_push_file", map[string]any{"device": "pc", "local_path": src, "remote_path": remote})
	if res.IsError {
		t.Fatalf("push: %s", text(res))
	}
	if b, err := os.ReadFile(remote); err != nil || !bytes.Equal(b, data) {
		t.Fatalf("pushed: %d bytes, %v", len(b), err)
	}
	if names := dirNames(t, filepath.Dir(remote)); len(names) != 1 {
		t.Fatalf("remote dir = %v, want only the file", names)
	}
	dst := filepath.Join(dir, "out", "b.bin")
	res = callTool(t, cs, "rh_pull_file", map[string]any{"device": "pc", "remote_path": remote, "local_path": dst})
	if res.IsError {
		t.Fatalf("pull: %s", text(res))
	}
	if b, err := os.ReadFile(dst); err != nil || !bytes.Equal(b, data) {
		t.Fatalf("pulled: %d bytes, %v", len(b), err)
	}
	if names := dirNames(t, filepath.Dir(dst)); len(names) != 1 {
		t.Fatalf("local dir = %v, want only the file", names)
	}
	mu.Lock()
	if maxChunk > 3<<20 {
		t.Errorf("largest request %d bytes, want <= 3 MiB", maxChunk)
	}
	mu.Unlock()

	// Empty files work too.
	empty := filepath.Join(dir, "empty")
	os.WriteFile(empty, nil, 0o644)
	if res := callTool(t, cs, "rh_push_file", map[string]any{"device": "pc", "local_path": empty, "remote_path": remote}); res.IsError {
		t.Fatalf("push empty: %s", text(res))
	}
	if b, err := os.ReadFile(remote); err != nil || len(b) != 0 {
		t.Fatalf("pushed empty: %d bytes, %v", len(b), err)
	}

	if res := callTool(t, cs, "rh_push_file", map[string]any{"device": "pc", "local_path": filepath.Join(dir, "missing"), "remote_path": "x"}); !res.IsError {
		t.Fatal("push of a missing file succeeded")
	}
	// Relative local paths are refused with an explanation.
	for _, tool := range []string{"rh_push_file", "rh_pull_file"} {
		res := callTool(t, cs, tool, map[string]any{"device": "pc", "local_path": "rel.bin", "remote_path": remote})
		if !res.IsError || !strings.Contains(text(res), "абсолютным") {
			t.Errorf("%s with a relative local_path: %v %q", tool, res.IsError, text(res))
		}
	}
}

// A transfer failing half-way leaves no target and no temp file on either side.
func TestMCPPushPullPartialFailure(t *testing.T) {
	env := relaytest.Start(t)
	var mu sync.Mutex
	calls := 0
	env.Connect(t, "pc", "windows", realFiles(func(req proto.Request) error {
		mu.Lock()
		defer mu.Unlock()
		var a proto.FileWriteArgs
		_ = json.Unmarshal(req.Args, &a)
		if a.Abort {
			return nil
		}
		calls++
		if calls == 2 { // the second chunk of each transfer fails
			return errors.New("disk full")
		}
		return nil
	}))
	cs := connect(t, client.New(env.URL, env.Token))
	dir := t.TempDir()
	data := make([]byte, 2*proto.FileChunkSize+10)
	src := filepath.Join(dir, "src", "a.bin")
	os.MkdirAll(filepath.Dir(src), 0o755)
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(dir, "remote", "a.bin")
	res := callTool(t, cs, "rh_push_file", map[string]any{"device": "pc", "local_path": src, "remote_path": remote})
	if !res.IsError || !strings.Contains(text(res), "disk full") {
		t.Fatalf("push = %v %q, want an error", res.IsError, text(res))
	}
	if names := dirNames(t, filepath.Dir(remote)); len(names) != 0 {
		t.Fatalf("remote dir after a failed push = %v, want empty", names)
	}

	mu.Lock()
	calls = 0
	mu.Unlock()
	dst := filepath.Join(dir, "out", "b.bin")
	res = callTool(t, cs, "rh_pull_file", map[string]any{"device": "pc", "remote_path": src, "local_path": dst})
	if !res.IsError {
		t.Fatal("pull succeeded despite a failed chunk")
	}
	if names := dirNames(t, filepath.Dir(dst)); len(names) != 0 {
		t.Fatalf("local dir after a failed pull = %v, want empty", names)
	}
}

func TestMCPTypeWhitespace(t *testing.T) {
	env := relaytest.Start(t)
	got := make(chan proto.KeyboardArgs, 1)
	env.Connect(t, "pc", "windows", func(req proto.Request) (any, error) {
		if req.Op == proto.OpAct {
			return nil, errors.New(proto.ErrUnknownOp) // an agent from before rh_do
		}
		var a proto.KeyboardArgs
		_ = json.Unmarshal(req.Args, &a)
		got <- a
		return nil, nil
	})
	cs := connect(t, client.New(env.URL, env.Token))
	if res := callTool(t, cs, "rh_type", map[string]any{"device": "pc", "text": "  \n"}); res.IsError {
		t.Fatalf("whitespace text refused: %s", text(res))
	}
	if a := <-got; a.Text != "  \n" {
		t.Fatalf("typed %q", a.Text)
	}
	if res := callTool(t, cs, "rh_type", map[string]any{"device": "pc", "text": ""}); !res.IsError {
		t.Fatal("empty text accepted")
	}
}

func TestMCPDevicesRenameUnpairUpdate(t *testing.T) {
	env := relaytest.Start(t)
	updates := make(chan string, 4)
	env.Connect(t, "pc", "windows", func(req proto.Request) (any, error) {
		if req.Op == proto.OpUpdate {
			updates <- "pc"
			return proto.UpdateResult{From: "1.0.0", To: "1.0.1"}, nil
		}
		return nil, errors.New(proto.ErrUnknownOp)
	})
	env.AddDevice(t, "off")
	cs := connect(t, client.New(env.URL, env.Token))

	out := text(callTool(t, cs, "rh_devices", nil))
	if !strings.Contains(out, "pc") || !strings.Contains(out, "онлайн") || !strings.Contains(out, "off") || !strings.Contains(out, "офлайн") {
		t.Fatalf("rh_devices = %q", out)
	}
	res := callTool(t, cs, "rh_update", map[string]any{"device": "all"})
	if res.IsError || !strings.Contains(text(res), "1.0.1") {
		t.Fatalf("rh_update all = %q", text(res))
	}
	if n := len(updates); n != 1 {
		t.Fatalf("update calls = %d, want 1 (only online)", n)
	}
	if res := callTool(t, cs, "rh_rename", map[string]any{"device": "pc", "name": "work"}); res.IsError {
		t.Fatalf("rename: %s", text(res))
	}
	if res := callTool(t, cs, "rh_unpair", map[string]any{"device": "off"}); res.IsError {
		t.Fatalf("unpair: %s", text(res))
	}
	out = text(callTool(t, cs, "rh_devices", nil))
	if !strings.Contains(out, "work") || strings.Contains(out, "off ") {
		t.Fatalf("rh_devices after = %q", out)
	}
}
