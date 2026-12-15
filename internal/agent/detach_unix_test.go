//go:build linux || darwin

package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const detachHelperEnv = "RHELPER_TEST_DETACH_PIDFILE"

// TestDetachHelper is the child of TestDetachSurvivesGroupKill: it detaches,
// reports its pid and waits to be killed.
func TestDetachHelper(t *testing.T) {
	pidFile := os.Getenv(detachHelperEnv)
	if pidFile == "" {
		t.Skip("helper process only")
	}
	detachFromCaller()
	os.WriteFile(pidFile+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o600)
	os.Rename(pidFile+".tmp", pidFile)
	time.Sleep(30 * time.Second)
}

// TestDetachSurvivesGroupKill reproduces the exec op: a shell in its own
// process group runs the command (here: the helper, not a group leader);
// the call ends and the whole group gets SIGKILL. The detached helper must
// survive.
func TestDetachSurvivesGroupKill(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	sh := exec.Command("/bin/sh", "-c", `"$0" -test.run='^TestDetachHelper$' & wait`, os.Args[0])
	sh.Env = append(os.Environ(), detachHelperEnv+"="+pidFile)
	sh.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sh.Start(); err != nil {
		t.Fatal(err)
	}
	defer sh.Wait()

	var pid int
	for deadline := time.Now().Add(20 * time.Second); ; {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err = strconv.Atoi(strings.TrimSpace(string(b))); err != nil {
				t.Fatal(err)
			}
			break
		}
		if time.Now().After(deadline) {
			unix.Kill(-sh.Process.Pid, unix.SIGKILL)
			t.Fatal("helper did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	defer unix.Kill(pid, unix.SIGKILL)

	if err := unix.Kill(-sh.Process.Pid, unix.SIGKILL); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := unix.Kill(pid, 0); err != nil {
		t.Fatalf("detached helper %d killed with the group: %v", pid, err)
	}
	if pgid, err := unix.Getpgid(pid); err != nil || pgid == sh.Process.Pid {
		t.Errorf("helper pgid %d (err %v), shell group %d", pgid, err, sh.Process.Pid)
	}
}
