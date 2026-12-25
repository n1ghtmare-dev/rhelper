package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/relay"
)

func TestLinkProfileWithApproval(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(client.ConfigEnv, filepath.Join(dir, "controller.json"))
	s, err := relay.New(relay.Config{DataDir: dir, AdminPassword: relay.HashPassword("test-password"), ControllerTokens: []string{"test-controller"}, Accounts: relay.AccountConfig{PublicURL: "https://relay.example.org"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	handler := s.Handler()
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = "relay.example.org"
		handler.ServeHTTP(w, r)
	}))
	defer local.Close()
	var session *http.Cookie
	post := func(path string, data map[string]string) map[string]any {
		t.Helper()
		b, _ := json.Marshal(data)
		req := httptest.NewRequest("POST", "https://relay.example.org/account/"+path, bytes.NewReader(b))
		req.Header.Set("X-RHelper", "web")
		req.Header.Set("Content-Type", "application/json")
		if session != nil {
			req.AddCookie(session)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("%s returned %d", path, w.Code)
		}
		for _, c := range w.Result().Cookies() {
			session = c
		}
		var result map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	post("auth/login", map[string]string{"login": "admin", "password": "test-password"})
	id := post("settings/invite", nil)["id"].(string)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- linkProfile(ctx, local.Client(), local.URL, id, "codex", &out) }()
	query := map[string]string{"id": id}
	for {
		status := post("link/status", query)
		if status["code"] != "" {
			query["code"] = status["code"].(string)
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("no request")
		case e := <-done:
			t.Fatalf("exited early: %v", e)
		case <-time.After(20 * time.Millisecond):
		}
	}
	profile := "ai-codex-" + id[:12]
	path := profilePath(profile)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("profile written before approval")
	}
	post("settings/approve", query)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg client.Config
	if json.Unmarshal(raw, &cfg) != nil || cfg.Token == "" || strings.Contains(out.String(), cfg.Token) || !strings.Contains(out.String(), "PROFILE="+profile) {
		t.Fatal("invalid config or secret in output")
	}
	if _, err := client.New(cfg.RelayURL, cfg.Token).Devices(ctx); err != nil {
		t.Fatal(err)
	}
	if !testing.Short() {
		bin := filepath.Join(dir, "rh-mcp")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		if output, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
			t.Fatalf("build: %s", output)
		}
		run, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		cmd := exec.Command(bin, "serve", "--profile", profile)
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "connection-test", Version: "1"}, nil).Connect(run, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer cs.Close()
		result, err := cs.CallTool(run, &mcp.CallToolParams{Name: "rh_devices", Arguments: map[string]any{}})
		if err != nil || result.IsError {
			t.Fatalf("rh_devices failed: %v", err)
		}
	}
	if err := linkProfile(ctx, local.Client(), local.URL, id, "codex", &out); err == nil {
		t.Fatal("overwrote profile")
	}
}
