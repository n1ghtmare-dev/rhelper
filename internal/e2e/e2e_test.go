// Package e2e drives the whole chain in one process: a real relay, a real
// agent (agent.Pair + agent.Run with the real ops) and the rh-mcp tools over
// the go-sdk in-memory transport — rh_pair → rh_devices → rh_exec, chunked
// file transfer, and a command surviving a dropped connection.
package e2e

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/agent/ops"
	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/mcpserver"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/relaytest"
)

func toolText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

// proxy forwards TCP to the relay; killAll drops every connection through it
// (a network failure between the device and the relay).
type proxy struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	conns  []net.Conn
}

func startProxy(t *testing.T, target string) *proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &proxy{ln: ln, target: target}
	t.Cleanup(func() { ln.Close(); p.killAll() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			u, err := net.Dial("tcp", target)
			if err != nil {
				c.Close()
				continue
			}
			p.mu.Lock()
			p.conns = append(p.conns, c, u)
			p.mu.Unlock()
			go func() { io.Copy(u, c); u.Close() }()
			go func() { io.Copy(c, u); c.Close() }()
		}
	}()
	return p
}

func (p *proxy) url() string { return "http://" + p.ln.Addr().String() }

func (p *proxy) killAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.conns {
		c.Close()
	}
	p.conns = nil
}

// chain is a paired, connected device "e2e-pc" behind rh-mcp.
type chain struct {
	ctx   context.Context
	cs    *mcp.ClientSession
	proxy *proxy // nil unless started withProxy
}

// call runs a tool that must succeed.
func (c *chain) call(t *testing.T, name string, args map[string]any) string {
	t.Helper()
	res, err := c.cs.CallTool(c.ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if res.IsError {
		t.Fatalf("%s tool error: %s", name, toolText(res))
	}
	return toolText(res)
}

func (c *chain) waitOnline(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		out := c.call(t, "rh_devices", nil)
		if strings.Contains(out, "e2e-pc") && strings.Contains(out, "онлайн") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("device not online: %q", out)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func startChain(t *testing.T, withProxy bool) *chain {
	t.Helper()
	env := relaytest.Start(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)

	// MCP server ↔ client over in-memory transports.
	st, ct := mcp.NewInMemoryTransports()
	ss, err := mcpserver.New(client.New(env.URL, env.Token)).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	c := &chain{ctx: ctx, cs: cs}

	// The agent pairs; the code shown to the user goes to rh_pair.
	codes := make(chan string, 1)
	paired := make(chan agent.Config, 1)
	pairErr := make(chan error, 1)
	go func() {
		cfg, err := agent.Pair(ctx, env.URL, func(code string) { codes <- code })
		if err != nil {
			pairErr <- err
			return
		}
		paired <- cfg
	}()
	var code string
	select {
	case code = <-codes:
	case err := <-pairErr:
		t.Fatalf("Pair: %v", err)
	case <-ctx.Done():
		t.Fatal("no pairing code")
	}
	if out := c.call(t, "rh_pair", map[string]any{"code": code, "name": "e2e-pc"}); !strings.Contains(out, "e2e-pc") {
		t.Fatalf("rh_pair = %q", out)
	}
	var cfg agent.Config
	select {
	case cfg = <-paired:
	case err := <-pairErr:
		t.Fatalf("Pair: %v", err)
	case <-ctx.Done():
		t.Fatal("agent did not get its secret")
	}
	if withProxy {
		c.proxy = startProxy(t, strings.TrimPrefix(env.URL, "http://"))
		cfg.RelayURL = c.proxy.url()
	}

	// The agent connects with the real operations.
	d := agent.NewDispatcher()
	d.Register(proto.OpPing, agent.PingHandler)
	ops.Register(d)
	actx, acancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { agent.Run(actx, cfg, d, agent.NewHello("e2e", false)); close(done) }()
	t.Cleanup(func() { acancel(); <-done })
	c.waitOnline(t)
	return c
}

func TestEndToEnd(t *testing.T) {
	c := startChain(t, false)
	cmd := "date +%Y"
	if runtime.GOOS == "windows" {
		cmd = "(Get-Date).Year"
	}
	out := c.call(t, "rh_exec", map[string]any{"device": "e2e-pc", "command": cmd, "timeout_sec": 60})
	year := time.Now().Format("2006")
	if !strings.Contains(out, year) || !strings.Contains(out, "exit 0") {
		t.Fatalf("rh_exec = %q", out)
	}
}

// A ~7 MiB file goes there and back in 2 MiB chunks through relay and agent.
func TestEndToEndChunkedFiles(t *testing.T) {
	c := startChain(t, false)
	dir := t.TempDir()
	data := make([]byte, 7<<20+333)
	for i := range data {
		data[i] = byte(i*31 + i>>11)
	}
	src := filepath.Join(dir, "src.bin")
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(dir, "device", "nested", "file.bin")
	if out := c.call(t, "rh_push_file", map[string]any{"device": "e2e-pc", "local_path": src, "remote_path": remote}); !strings.Contains(out, "7340365") {
		t.Fatalf("rh_push_file = %q", out)
	}
	if b, err := os.ReadFile(remote); err != nil || !bytes.Equal(b, data) {
		t.Fatalf("on the device: %d bytes, %v", len(b), err)
	}
	back := filepath.Join(dir, "back", "file.bin")
	if out := c.call(t, "rh_pull_file", map[string]any{"device": "e2e-pc", "remote_path": remote, "local_path": back}); !strings.Contains(out, "7340365") {
		t.Fatalf("rh_pull_file = %q", out)
	}
	if b, err := os.ReadFile(back); err != nil || !bytes.Equal(b, data) {
		t.Fatalf("pulled back: %d bytes, %v", len(b), err)
	}
	for _, d := range []string{filepath.Dir(remote), filepath.Dir(back)} {
		if ents, _ := os.ReadDir(d); len(ents) != 1 {
			t.Errorf("%s holds %d entries, want only the file (no temp leftovers)", d, len(ents))
		}
	}
}

// heartbeat reads the counter a running command keeps writing ("" if none).
func heartbeat(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

// beating reports whether the counter in p changes within window.
func beating(p string, window time.Duration) bool {
	first := heartbeat(p)
	deadline := time.Now().Add(window)
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		if v := heartbeat(p); v != "" && v != first {
			return true
		}
	}
	return false
}

// R10: a command keeps running when the device's connection drops and the
// agent reconnects; it still dies at its own timeout.
func TestEndToEndExecSurvivesReconnect(t *testing.T) {
	c := startChain(t, true)
	hb := filepath.Join(t.TempDir(), "hb.txt")
	cmd := "i=0; while true; do i=$((i+1)); echo $i > '" + hb + "'; sleep 0.1; done"
	if runtime.GOOS == "windows" {
		cmd = "$i = 0; while ($true) { $i++; try { [IO.File]::WriteAllText('" + hb + "', \"$i\") } catch {}; Start-Sleep -Milliseconds 100 }"
	}
	const timeoutSec = 8
	began := time.Now()
	execDone := make(chan string, 1)
	go func() {
		res, err := c.cs.CallTool(c.ctx, &mcp.CallToolParams{Name: "rh_exec", Arguments: map[string]any{"device": "e2e-pc", "command": cmd, "timeout_sec": timeoutSec}})
		switch {
		case err != nil:
			execDone <- err.Error()
		default:
			execDone <- toolText(res)
		}
	}()
	if !beating(hb, 5*time.Second) {
		t.Fatal("the command did not start")
	}

	c.proxy.killAll() // the network between device and relay fails
	select {
	case out := <-execDone:
		if !strings.Contains(out, "оборвалась") {
			t.Errorf("rh_exec after the drop = %q, want the disconnect error", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("rh_exec did not return after the connection dropped")
	}
	c.waitOnline(t) // the agent reconnected
	if !strings.Contains(c.call(t, "rh_sysinfo", map[string]any{"device": "e2e-pc"}), "Агент") {
		t.Fatal("no sysinfo after reconnect")
	}
	if time.Since(began) > (timeoutSec-2)*time.Second {
		t.Skipf("reconnect took too long (%v) to check the command before its timeout", time.Since(began))
	}
	if !beating(hb, 2*time.Second) {
		t.Fatal("the command died with the connection")
	}

	// It is still bounded by its timeout: the tree is killed then.
	time.Sleep(time.Until(began.Add(timeoutSec*time.Second + 2*time.Second)))
	if beating(hb, 1500*time.Millisecond) {
		t.Fatalf("the command still runs %v after its %d s timeout", time.Since(began), timeoutSec)
	}
}
