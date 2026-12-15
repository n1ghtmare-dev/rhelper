package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/relaytest"
)

// TestBinaryOverStdio builds rh-mcp, runs `setup`, then speaks MCP to the
// real binary over stdin/stdout (nothing but JSON-RPC may appear on stdout).
func TestBinaryOverStdio(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "rh-mcp")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	env := relaytest.Start(t)
	env.Connect(t, "pc", "linux", func(req proto.Request) (any, error) {
		return proto.ExecResult{Stdout: "hi"}, nil
	})

	cfg := filepath.Join(dir, "controller.json")
	if out, err := exec.Command(bin, "setup", "--relay", env.URL, "--token", env.Token, "--config", cfg).CombinedOutput(); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "RH_CONTROLLER_CONFIG="+cfg)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "rh_exec", Arguments: map[string]any{"device": "pc", "command": "echo hi"}})
	if err != nil {
		t.Fatalf("rh_exec: %v", err)
	}
	tc, _ := res.Content[0].(*mcp.TextContent)
	if res.IsError || tc == nil || !strings.Contains(tc.Text, "exit 0") || !strings.Contains(tc.Text, "hi") {
		t.Fatalf("rh_exec = %+v", res.Content)
	}
}
