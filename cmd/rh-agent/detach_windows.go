package main

import (
	"log"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/winsvc"
)

// "rh-agent service-install/-uninstall" run by Claude through the exec op
// lives in the exec Job Object (kill-on-close): stopping the service would
// kill it half-way. It relaunches a copy of itself out of the job
// (CREATE_BREAKAWAY_FROM_JOB; the exec job allows breakaway) from
// %TEMP%\rhelper-<cmd>-<rand>\rh-agent.exe — the Program Files binary can
// then be replaced or deleted — and returns at once. The copy logs to
// log.txt next to itself and removes its directory when it succeeded.
//
// %TEMP% of SYSTEM is C:\Windows\Temp, where Users may create entries: the
// directory is created fresh with a protected SYSTEM+Administrators DACL
// (agent.MkdirTempPrivate), and rh-agent.exe and log.txt are created only
// as new files (O_EXCL), so nothing planted there is ever run or written
// through.

// tempDirPrefix names the relaunch directories (and guards their deletion).
const tempDirPrefix = winsvc.DetachDirPrefix

// bgRun is the state of the relaunched copy (dir == "" otherwise).
var bgRun struct {
	dir string
	log *os.File
	err error
}

// maybeDetach returns a *backgroundError when this process relaunched
// itself in the background and must just exit; nil to carry on here.
func maybeDetach(cmdName, cfgPath, msg string) error {
	if os.Getenv(agent.EnvDetached) == "1" {
		startDetachedLog()
		return nil
	}
	if !agent.NeedsDetach(inJob(), os.Getenv) {
		return nil
	}
	if err := relaunchDetached(cmdName, cfgPath); err != nil {
		slog.Warn("cannot relaunch outside the exec job, running here", "err", err)
		return nil
	}
	return &backgroundError{msg: msg}
}

var procIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

// inJob reports whether this process is in any Job Object.
func inJob() bool {
	if procIsProcessInJob.Find() != nil {
		return false
	}
	var res int32
	r, _, _ := procIsProcessInJob.Call(uintptr(windows.CurrentProcess()), 0, uintptr(unsafe.Pointer(&res)))
	return r != 0 && res != 0
}

func relaunchDetached(cmdName, cfgPath string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := agent.MkdirTempPrivate(os.TempDir(), tempDirPrefix+strings.TrimPrefix(cmdName, "service-")+"-")
	if err != nil {
		return err
	}
	cp := filepath.Join(dir, "rh-agent.exe")
	if err := copyExe(exe, cp); err != nil {
		os.RemoveAll(dir)
		return err
	}
	if abs, err := filepath.Abs(cfgPath); err == nil {
		cfgPath = abs
	}
	cmd := exec.Command(cp, cmdName, "--config", cfgPath)
	cmd.Env = append(withoutEnv(os.Environ(), agent.EnvExec), agent.EnvDetached+"=1")
	// Not the temp dir: a working directory there would keep it from being
	// deleted.
	if sys, err := windows.GetSystemDirectory(); err == nil {
		cmd.Dir = sys
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB | windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		os.RemoveAll(dir)
		return err
	}
	slog.Info("relaunched in the background", "cmd", cmdName, "pid", cmd.Process.Pid, "log", filepath.Join(dir, "log.txt"))
	return cmd.Process.Release()
}

// withoutEnv drops key from env (Windows: names are case-insensitive).
func withoutEnv(env []string, key string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(strings.ToUpper(kv), strings.ToUpper(key)+"=") {
			out = append(out, kv)
		}
	}
	return out
}

// copyExe copies src to dst, which must not exist yet (O_EXCL).
func copyExe(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// startDetachedLog: the relaunched copy has no console; it logs to a new
// log.txt in its own directory (only a "rhelper-*" directory directly in
// %TEMP% qualifies, see winsvc.IsDetachDir).
func startDetachedLog() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	dir := filepath.Dir(exe)
	if !winsvc.IsDetachDir(dir) {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, "log.txt"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	bgRun.dir, bgRun.log = dir, f
	slog.SetDefault(slog.New(slog.NewTextHandler(f, nil)))
	log.SetOutput(f)
	slog.Info("background run started", "args", os.Args[1:])
}

// detachedResult records the outcome of the relaunched copy.
func detachedResult(err error) error {
	if bgRun.dir != "" {
		bgRun.err = err
		if err != nil {
			slog.Error("background run failed", "err", err)
		} else {
			slog.Info("background run done")
		}
	}
	return err
}

// detachedDone: after a successful background run the temp directory
// (with this running exe) is removed a few seconds later; after a failure
// it stays, with log.txt.
func detachedDone() {
	if bgRun.dir == "" {
		return
	}
	if bgRun.err == nil {
		if err := winsvc.DeleteDirLater(bgRun.dir); err != nil {
			slog.Warn("cannot schedule removal of the temp dir", "dir", bgRun.dir, "err", err)
		}
	}
	bgRun.log.Close()
}
