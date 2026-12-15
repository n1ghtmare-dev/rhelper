package agent

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

const (
	launchctl      = "/bin/launchctl"
	launchdService = "system/" + LaunchdLabel
)

// ServiceInstall is "rh-agent service-install" (as root): copies the binary
// to /usr/local/bin/rh-agent, writes the LaunchDaemon
// /Library/LaunchDaemons/ru.rhelper.agent.plist and (re)loads it (RunAtLoad
// starts it). The device must be paired already.
func ServiceInstall(cfgPath string) error {
	if err := requireRoot("service-install"); err != nil {
		return err
	}
	detachFromCaller()
	if err := requirePaired(cfgPath); err != nil {
		return err
	}
	exe, err := installSelf()
	if err != nil {
		return err
	}
	plist, err := RenderLaunchdPlist(UnitParams{Exe: exe, Args: serviceArgs(cfgPath), Log: LaunchdLogPath})
	if err != nil {
		return err
	}
	old, _ := os.ReadFile(LaunchdPlistPath)
	if err := writeTextFile(LaunchdPlistPath, plist); err != nil {
		return err
	}
	// A reinstall with the same plist: just restart the loaded daemon on the
	// new binary (run from inside it, this process ends here, all done).
	if string(old) == plist && command(launchctl, "kickstart", "-k", launchdService) == nil {
		return nil
	}
	return reloadDaemon()
}

// reloadScript unloads the daemon (not loaded is fine), enables it (one
// disabled earlier would not bootstrap) and loads it, retrying bootstrap
// for up to 10 s: bootout completes asynchronously. $0 is launchctl, $1 the
// service target, $2 the plist.
const reloadScript = `"$0" bootout "$1" >/dev/null 2>&1
"$0" enable "$1"
i=1
until "$0" bootstrap system "$2"; do
	[ "$i" -ge 10 ] && exit 1
	i=$((i+1))
	sleep 1
done`

// reloadDaemon runs reloadScript in a /bin/sh of its own session and waits
// for it. Run from inside the daemon (exec from Claude), bootout ends this
// process: the shell, outside the daemon's process group and not writing to
// a pipe of ours (its output goes to a temp file), still loads the new plist.
func reloadDaemon() error {
	out, err := os.CreateTemp("", "rhelper-launchctl-*.log")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	cmd := exec.Command("/bin/sh", "-c", reloadScript, launchctl, launchdService, LaunchdPlistPath)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Run(); err != nil {
		b, _ := os.ReadFile(out.Name())
		return fmt.Errorf("не удалось запустить службу (журнал: %s): %w: %s", LaunchdLogPath, err, strings.TrimSpace(string(b)))
	}
	return nil
}

// ServiceUninstall is "rh-agent service-uninstall" (as root): unpairs the
// device, removes the config, the log, the binary and the plist, then
// unloads the daemon (last: run from inside it, this process ends there).
func ServiceUninstall(cfgPath string) error {
	if err := requireRoot("service-uninstall"); err != nil {
		return err
	}
	detachFromCaller()
	err := unpairAndRemoveFiles(cfgPath, LaunchdLogPath, LaunchdPlistPath)
	if err := command(launchctl, "bootout", launchdService); err != nil {
		slog.Debug("launchctl bootout", "err", err)
	}
	return err
}
