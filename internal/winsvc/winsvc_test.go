//go:build windows

package winsvc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/relaytest"
)

func testSpec(t *testing.T) Spec {
	dir := t.TempDir()
	return Spec{
		Name:        "RHelperTest",
		DisplayName: "RHelper Agent (test)",
		Description: "RHelper test service",
		InstallDir:  filepath.Join(dir, "Program Files", "RHelperTest"),
		DataDir:     filepath.Join(dir, "ProgramData", "RHelperTest"),
	}
}

func TestDefaultSpec(t *testing.T) {
	sp := DefaultSpec()
	if sp.Name != "RHelper" || sp.DisplayName != "RHelper Agent" || !sp.Defender {
		t.Fatalf("default spec: %+v", sp)
	}
	if !strings.EqualFold(sp.ConfigPath(), agent.ConfigPath()) {
		t.Fatalf("config path %s, want %s", sp.ConfigPath(), agent.ConfigPath())
	}
	if !strings.HasSuffix(sp.ExePath(), `\RHelper\rh-agent.exe`) || !strings.HasSuffix(sp.LogPath(), `\RHelper\agent.log`) {
		t.Fatalf("paths: %s %s", sp.ExePath(), sp.LogPath())
	}
}

func TestInstallRequiresPairedConfig(t *testing.T) {
	sp := testSpec(t)
	err := Install(sp, os.Args[0])
	if err == nil || !strings.Contains(err.Error(), "rh-agent pair") {
		t.Fatalf("Install without config: %v", err)
	}
	if _, serr := os.Stat(sp.InstallDir); !os.IsNotExist(serr) {
		t.Fatalf("install dir created before the config check: %v", serr)
	}
}

func TestDeleteLaterCmdLine(t *testing.T) {
	got, err := deleteLaterCmdLine(`C:\Program Files\RHelper`)
	if err != nil {
		t.Fatal(err)
	}
	want := `cmd.exe /d /s /c "ping -n 4 127.0.0.1 >nul & rmdir /s /q "C:\Program Files\RHelper""`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	for _, bad := range []string{``, `C:\`, `relative\dir`, `C:\a"b`, `C:\%TEMP%`, `C:\a&b`, `C:\a^b`} {
		if _, err := deleteLaterCmdLine(bad); err == nil {
			t.Errorf("deleteLaterCmdLine(%q) accepted", bad)
		}
	}
}

// TestDeleteLater runs the real detached cmd on a temp dir with a space in
// its name (like "Program Files").
func TestDeleteLater(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Program Files", "RH Test")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "rh-agent.exe"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := deleteLater(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("deleted immediately, want a delay: %v", err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("dir not deleted within 15 s")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// runHandler drives handler.Execute the way the SCM does. stopAfter < 0:
// do not send Stop, wait for the handler to return on its own.
func runHandler(t *testing.T, run func(ctx context.Context) error, stopAfter time.Duration) (exitCode uint32, took time.Duration) {
	t.Helper()
	h := &handler{run: run, stopWait: 4 * time.Second}
	req := make(chan svc.ChangeRequest)
	st := make(chan svc.Status, 16)
	done := make(chan uint32, 1)
	go func() {
		_, code := h.Execute(nil, req, st)
		done <- code
	}()
	deadline := time.After(5 * time.Second)
	for running := false; !running; {
		select {
		case s := <-st:
			running = s.State == svc.Running
			want := svc.AcceptStop | svc.AcceptShutdown
			if running && s.Accepts&want != want {
				t.Fatalf("accepts %v", s.Accepts)
			}
		case <-deadline:
			t.Fatal("service never reported Running")
		}
	}
	if stopAfter < 0 {
		select {
		case code := <-done:
			return code, 0
		case <-time.After(5 * time.Second):
			t.Fatal("handler did not return after the agent ended")
		}
	}
	time.Sleep(stopAfter)
	start := time.Now()
	req <- svc.ChangeRequest{Cmd: svc.Stop}
	select {
	case code := <-done:
		return code, time.Since(start)
	case <-time.After(10 * time.Second):
		t.Fatal("handler did not stop")
	}
	return 0, 0
}

func TestHandlerStopCancelsAgent(t *testing.T) {
	cancelled := make(chan struct{})
	code, took := runHandler(t, func(ctx context.Context) error {
		<-ctx.Done()
		close(cancelled)
		return ctx.Err()
	}, 50*time.Millisecond)
	select {
	case <-cancelled:
	default:
		t.Fatal("agent context not cancelled on Stop")
	}
	if code != 0 || took > 5*time.Second {
		t.Fatalf("exit code %d, stop took %v", code, took)
	}
}

func TestHandlerStopsInTimeEvenIfAgentHangs(t *testing.T) {
	_, took := runHandler(t, func(ctx context.Context) error {
		time.Sleep(time.Minute)
		return nil
	}, 0)
	if took > 5*time.Second {
		t.Fatalf("stop took %v", took)
	}
}

func TestHandlerAgentErrorIsFailure(t *testing.T) {
	code, _ := runHandler(t, func(ctx context.Context) error {
		return errors.New("boom")
	}, -1)
	if code != 1 {
		t.Fatalf("exit code %d, want 1 (so SCM recovery restarts the service)", code)
	}
}

// TestHandlerRequestedStopIsClean: «Выход» in the tray stops the service with
// exit code 0, which the SCM recovery (restart on non-crash failures, i.e. a
// non-zero exit code) does not act on — it stays stopped until reboot.
func TestHandlerRequestedStopIsClean(t *testing.T) {
	code, _ := runHandler(t, func(ctx context.Context) error {
		RequestStop(ctx)
		<-ctx.Done()
		return ctx.Err()
	}, -1)
	if code != 0 {
		t.Fatalf("exit code %d, want 0 (no recovery restart)", code)
	}
	RequestStop(context.Background()) // outside the service: no-op, no panic
}

// TestServiceInstallUninstall installs a real service. It needs an elevated
// console and is skipped otherwise (Ruling R4: never on the shared dev PC).
func TestServiceInstallUninstall(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("нужны права администратора: служба устанавливается по-настоящему")
	}
	if testing.Short() {
		t.Skip("short mode")
	}
	sp := testSpec(t)

	// A real relay with the device the service connects as.
	env := relaytest.Start(t)
	id, secret := env.AddDevice(t, "svc-test")
	if err := agent.SaveConfig(sp.ConfigPath(), agent.Config{RelayURL: env.URL, DeviceID: id, Secret: secret}); err != nil {
		t.Fatal(err)
	}

	exe := filepath.Join(t.TempDir(), "rh-agent.exe")
	build := exec.Command(filepath.Join(runtime.GOROOT(), "bin", "go"), "build", "-o", exe, "github.com/n1ghtmare-dev/rhelper/cmd/rh-agent")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	t.Cleanup(func() { // never leave a test service behind
		if m, err := mgr.Connect(); err == nil {
			if s, err := m.OpenService(sp.Name); err == nil {
				s.Control(svc.Stop)
				s.Delete()
				s.Close()
			}
			m.Disconnect()
		}
	})

	if err := Install(sp, exe); err != nil {
		t.Fatalf("Install: %v", err)
	}
	m, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(sp.Name)
	if err != nil {
		t.Fatalf("service not registered: %v", err)
	}
	if st, err := s.Query(); err != nil || st.State != svc.Running {
		t.Fatalf("state %v, err %v", st.State, err)
	}
	c, err := s.Config()
	if err != nil {
		t.Fatal(err)
	}
	if c.StartType != mgr.StartAutomatic || !c.DelayedAutoStart || c.DisplayName != sp.DisplayName {
		t.Fatalf("config: %+v", c)
	}
	if !strings.Contains(strings.ToLower(c.BinaryPathName), strings.ToLower(sp.ExePath())) {
		t.Fatalf("binary path %s, want %s", c.BinaryPathName, sp.ExePath())
	}
	acts, err := s.RecoveryActions()
	if err != nil || len(acts) != 3 || acts[0].Type != mgr.ServiceRestart || acts[0].Delay != 5*time.Second {
		t.Fatalf("recovery actions %+v, err %v", acts, err)
	}
	if period, err := s.ResetPeriod(); err != nil || period != 86400 {
		t.Fatalf("reset period %d, err %v", period, err)
	}
	if on, err := s.RecoveryActionsOnNonCrashFailures(); err != nil || !on {
		t.Fatalf("non-crash failures flag %v, err %v", on, err)
	}
	s.Close()
	env.WaitOnline(t, "svc-test", true)

	// Installing again (update path: stop, replace, start) keeps it working.
	if err := Install(sp, exe); err != nil {
		t.Fatalf("Install again: %v", err)
	}

	if err := Uninstall(sp); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if s, err := m.OpenService(sp.Name); err == nil {
		s.Close()
		t.Fatal("service still exists after Uninstall")
	}
	for _, p := range []string{sp.InstallDir, sp.DataDir} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s still exists: %v", p, err)
		}
	}
	if _, ok := env.Srv.Store().ByID(id); ok {
		t.Error("device still on the relay after Uninstall")
	}
}

// DeleteDirLater only removes "rhelper-*" directories directly in %TEMP%.
func TestIsDetachDir(t *testing.T) {
	tmp := os.TempDir()
	for dir, want := range map[string]bool{
		filepath.Join(tmp, "rhelper-install-0123abcd"):           true,
		filepath.Join(tmp, "RHelper-Uninstall-1"):                true,
		filepath.Join(tmp, "other-install-1"):                    false,
		filepath.Join(tmp, "sub", "rhelper-install-1"):           false,
		filepath.Join(filepath.Dir(tmp), "rhelper-install-1"):    false,
		`C:\Program Files\RHelper`:                               false,
		`rhelper-install-1`:                                      false,
		filepath.Join(tmp, "rhelper-install-1", "..", "Windows"): false,
	} {
		if got := IsDetachDir(dir); got != want {
			t.Errorf("IsDetachDir(%q) = %v, want %v", dir, got, want)
		}
	}
	victim := t.TempDir() // not a detach dir: refused, left alone
	if err := DeleteDirLater(victim); err == nil {
		t.Fatalf("DeleteDirLater(%s) accepted", victim)
	}
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("refused dir is gone: %v", err)
	}
}
