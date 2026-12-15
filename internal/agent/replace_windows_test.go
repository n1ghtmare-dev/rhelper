package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A running exe is replaced (renamed to .old), a second update while the
// .old image still runs uses .old-<n>, and CleanupOld removes the old images
// once their processes are gone.
func TestReplaceRunningExe(t *testing.T) {
	sys, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "System32", "PING.EXE"))
	if err != nil {
		t.Skip("no PING.EXE:", err)
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "rh-agent.exe")
	if err := os.WriteFile(exe, sys, 0o755); err != nil {
		t.Fatal(err)
	}
	start := func() *exec.Cmd {
		cmd := exec.Command(exe, "-n", "60", "127.0.0.1")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		return cmd
	}
	newFile := func(content []byte) string {
		p := filepath.Join(dir, ".rh-agent.exe.new-test")
		if err := os.WriteFile(p, content, 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}

	first := start()
	if err := replaceExe(exe, newFile(sys)); err != nil {
		t.Fatalf("replace running exe: %v", err)
	}
	second := start() // the "new" binary runs, the .old one still runs too
	if err := replaceExe(exe, newFile([]byte("v3"))); err != nil {
		t.Fatalf("replace with a busy .old: %v", err)
	}
	if got := readFile(t, exe); got != "v3" {
		t.Fatalf("exe = %q", got)
	}
	var olds []string
	for _, n := range dirNames(t, exe) {
		if strings.HasPrefix(n, "rh-agent.exe.old") {
			olds = append(olds, n)
		}
	}
	if len(olds) != 2 {
		t.Fatalf("old images = %v, want .old and .old-<n>", olds)
	}

	// Both still running: nothing can be removed yet.
	CleanupOld(context.Background(), exe, time.Millisecond, 1)
	if n := len(dirNames(t, exe)); n != 3 {
		t.Fatalf("files = %v", dirNames(t, exe))
	}
	// They exit while CleanupOld retries.
	go func() {
		time.Sleep(300 * time.Millisecond)
		first.Process.Kill()
		second.Process.Kill()
	}()
	CleanupOld(context.Background(), exe, 100*time.Millisecond, 50)
	if names := dirNames(t, exe); len(names) != 1 || names[0] != "rh-agent.exe" {
		t.Fatalf("after cleanup: %v", names)
	}
}
