package winsvc

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestStopChildProcess is the helper of TestChildStop: it exits with code 0
// when its stdin closes, or never.
func TestStopChildProcess(t *testing.T) {
	switch os.Getenv("RH_STOP_CHILD") {
	case "polite":
		os.Stdin.Read(make([]byte, 1))
		os.Exit(0)
	case "hung":
		time.Sleep(time.Minute)
	}
}

// A helper that exits when asked is not killed (it has a tray icon to
// remove); one that does not is.
func TestChildStop(t *testing.T) {
	for _, c := range []struct {
		mode string
		wait time.Duration
		code uint32
	}{{"polite", 20 * time.Second, 0}, {"hung", 200 * time.Millisecond, 1}} {
		t.Run(c.mode, func(t *testing.T) {
			cmd := exec.Command(os.Args[0], "-test.run=^TestStopChildProcess$")
			cmd.Env = append(os.Environ(), "RH_STOP_CHILD="+c.mode)
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer cmd.Process.Kill()
			p, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
			if err != nil {
				t.Fatal(err)
			}
			(&child{proc: p, pid: uint32(cmd.Process.Pid)}).stop(func() { in.Close() }, c.wait)
			cmd.Wait()
			if got := uint32(cmd.ProcessState.ExitCode()); got != c.code {
				t.Fatalf("exit code %d, want %d", got, c.code)
			}
		})
	}
}
