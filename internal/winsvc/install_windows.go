package winsvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
)

// Spec names the service and its directories. DefaultSpec is the real one;
// tests use their own name ("RHelperTest") and temp dirs.
type Spec struct {
	Name        string // service name
	DisplayName string
	Description string
	InstallDir  string // holds rh-agent.exe
	DataDir     string // holds config.json and agent.log
	Config      string // config file; "" means DataDir\config.json
	Defender    bool   // remove the Defender exclusions on uninstall
}

// DefaultSpec: service "RHelper" ("RHelper Agent"), C:\Program Files\RHelper,
// C:\ProgramData\RHelper.
func DefaultSpec() Spec {
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	return Spec{
		Name:        "RHelper",
		DisplayName: "RHelper Agent",
		Description: "RHelper: управление этим устройством из Claude Code через посредника.",
		InstallDir:  filepath.Join(pf, "RHelper"),
		DataDir:     filepath.Dir(agent.ConfigPath()),
		Defender:    true,
	}
}

// ExePath is the installed binary.
func (sp Spec) ExePath() string { return filepath.Join(sp.InstallDir, "rh-agent.exe") }

// ConfigPath is the agent config the service runs with.
func (sp Spec) ConfigPath() string {
	if sp.Config != "" {
		return sp.Config
	}
	return filepath.Join(sp.DataDir, "config.json")
}

// LogPath is the service log (next to the config).
func (sp Spec) LogPath() string { return filepath.Join(filepath.Dir(sp.ConfigPath()), "agent.log") }

func (sp Spec) serviceArgs() []string { return []string{"service", "--config", sp.ConfigPath()} }

const (
	stopTimeout  = 20 * time.Second
	startTimeout = 10 * time.Second
)

// Install copies srcExe to sp.ExePath() (unless it already runs from there),
// creates or updates the service (an existing one is stopped first), sets the
// recovery actions, starts it and waits until it is Running (≤ 10 s).
// The device must be paired already: the installer runs "rh-agent pair" first.
func Install(sp Spec, srcExe string) error {
	cfg, err := agent.LoadConfig(sp.ConfigPath())
	if err != nil {
		return fmt.Errorf("устройство ещё не привязано: сначала выполните «rh-agent pair» (%v)", err)
	}
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("нет доступа к диспетчеру служб (запустите от имени администратора): %w", err)
	}
	defer m.Disconnect()

	s, err := m.OpenService(sp.Name)
	exists := err == nil
	if exists {
		defer func() { s.Close() }()
		if err := stopService(s); err != nil {
			return fmt.Errorf("не удалось остановить службу %s: %w", sp.Name, err)
		}
	} else if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return fmt.Errorf("служба %s: %w", sp.Name, err)
	}

	// The service (SYSTEM) writes agent.log into the config directory: it
	// must belong to SYSTEM+Administrators even if "rh-agent pair" ran
	// without elevation (a user-owned folder would let that user redirect
	// the SYSTEM log, e.g. through a junction). Re-saving the config hardens
	// the default directory (an untrusted one is moved aside and recreated)
	// and rewrites config.json with the private DACL.
	if agent.IsDefaultConfigDir(sp.ConfigPath()) {
		if err := agent.SaveConfig(sp.ConfigPath(), cfg); err != nil {
			return fmt.Errorf("не удалось защитить каталог настроек %s: %w", filepath.Dir(sp.ConfigPath()), err)
		}
	}

	target := sp.ExePath()
	if !samePath(srcExe, target) {
		if err := installExe(srcExe, target); err != nil {
			return fmt.Errorf("не удалось скопировать программу в %s: %w", sp.InstallDir, err)
		}
	}

	if !exists {
		s, err = m.CreateService(sp.Name, target, mgr.Config{
			ServiceType:      windows.SERVICE_WIN32_OWN_PROCESS,
			StartType:        mgr.StartAutomatic,
			DelayedAutoStart: true,
			ErrorControl:     mgr.ErrorNormal,
			DisplayName:      sp.DisplayName,
			Description:      sp.Description,
		}, sp.serviceArgs()...)
		if err != nil {
			return fmt.Errorf("не удалось создать службу %s: %w", sp.Name, err)
		}
		defer func() { s.Close() }()
	} else {
		c, err := s.Config()
		if err != nil {
			return fmt.Errorf("служба %s: %w", sp.Name, err)
		}
		c.BinaryPathName = cmdLine(target, sp.serviceArgs())
		c.StartType = mgr.StartAutomatic
		c.DelayedAutoStart = true
		c.DisplayName = sp.DisplayName
		c.Description = sp.Description
		if err := s.UpdateConfig(c); err != nil {
			return fmt.Errorf("не удалось обновить службу %s: %w", sp.Name, err)
		}
	}
	if err := setRecovery(s); err != nil {
		return fmt.Errorf("служба %s: настройка перезапуска: %w", sp.Name, err)
	}
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		return fmt.Errorf("не удалось запустить службу %s: %w", sp.Name, err)
	}
	if err := waitState(s, svc.Running, startTimeout); err != nil {
		return fmt.Errorf("служба %s не запустилась (журнал: %s): %w", sp.Name, sp.LogPath(), err)
	}
	return nil
}

// setRecovery: restart after 5 s, three times, counter reset after a day;
// also for "non-crash" failures (service stopped with a non-zero exit code,
// e.g. 1 after the agent ended), which the update path relies on.
func setRecovery(s *mgr.Service) error {
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 5 * time.Second}
	if err := s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 24*60*60); err != nil {
		return err
	}
	return s.SetRecoveryActionsOnNonCrashFailures(true)
}

// Uninstall stops and deletes the service, unpairs the device on the relay
// (DELETE /api/self with the device secret; an unreachable relay is only a
// warning), removes the Defender exclusions (failures tolerated), the data
// dir (config, logs) and the install dir. If the running exe lives in the
// install dir, that dir is deleted by a detached cmd a few seconds later.
func Uninstall(sp Spec) error {
	cfg, cfgErr := agent.LoadConfig(sp.ConfigPath())

	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("нет доступа к диспетчеру служб (запустите от имени администратора): %w", err)
	}
	defer m.Disconnect()
	if s, err := m.OpenService(sp.Name); err == nil {
		if err := stopService(s); err != nil {
			slog.Warn("служба не остановилась, удаляю всё равно", "service", sp.Name, "err", err)
		}
		err := s.Delete()
		s.Close()
		if err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			return fmt.Errorf("не удалось удалить службу %s: %w", sp.Name, err)
		}
		if err := waitGone(m, sp.Name, stopTimeout); err != nil {
			slog.Warn("служба помечена на удаление, но ещё не исчезла", "service", sp.Name, "err", err)
		}
	} else if !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return fmt.Errorf("служба %s: %w", sp.Name, err)
	}

	if cfgErr != nil {
		slog.Warn("конфиг не прочитан, устройство на посреднике не отвязано (удалите его через Claude)", "err", cfgErr)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := agent.Unpair(ctx, cfg)
		cancel()
		if err != nil {
			slog.Warn("не удалось отвязать устройство на посреднике (удалите его через Claude)", "err", err)
		}
	}

	if sp.Defender {
		removeDefenderExclusions(sp.InstallDir, sp.DataDir)
	}

	var errs []error
	// Retried: right after the service stops, its desktop helper (killed
	// with it) may still hold desktop.log open for a moment.
	err = removeDir(sp.DataDir)
	for i := 0; err != nil && i < 5; i++ {
		time.Sleep(time.Second)
		err = removeDir(sp.DataDir)
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("не удалось удалить %s: %w", sp.DataDir, err))
	}
	if err := removeInstallDir(sp.InstallDir); err != nil {
		errs = append(errs, fmt.Errorf("не удалось удалить %s: %w", sp.InstallDir, err))
	}
	return errors.Join(errs...)
}

// stopService stops s (if running) and waits until it is Stopped.
func stopService(s *mgr.Service) error {
	st, err := s.Query()
	if err != nil {
		return err
	}
	if st.State == svc.Stopped {
		return nil
	}
	if st.State != svc.StopPending {
		if _, err := s.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
			return err
		}
	}
	return waitState(s, svc.Stopped, stopTimeout)
}

func waitState(s *mgr.Service, want svc.State, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		st, err := s.Query()
		if err != nil {
			return err
		}
		if st.State == want {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("за %v не дождался состояния %d (сейчас %d, код выхода %d/%d)",
				timeout, want, st.State, st.Win32ExitCode, st.ServiceSpecificExitCode)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func waitGone(m *mgr.Mgr, name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		s, err := m.OpenService(name)
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return nil
		}
		if err == nil {
			s.Close()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("служба %s всё ещё существует", name)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// cmdLine builds the service command line exactly like mgr.CreateService.
func cmdLine(exe string, args []string) string {
	s := syscall.EscapeArg(exe)
	for _, a := range args {
		s += " " + syscall.EscapeArg(a)
	}
	return s
}

func samePath(a, b string) bool {
	a, errA := filepath.Abs(a)
	b, errB := filepath.Abs(b)
	return errA == nil && errB == nil && strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// isInside reports whether path is inside dir.
func isInside(path, dir string) bool {
	p, errP := filepath.Abs(path)
	d, errD := filepath.Abs(dir)
	if errP != nil || errD != nil {
		return false
	}
	return strings.HasPrefix(strings.ToLower(p), strings.ToLower(filepath.Clean(d))+`\`)
}

// installExe copies src to dst via dst.new. A running old binary cannot be
// overwritten or deleted but can be renamed, so it is moved to dst.old first
// (removed now if possible, otherwise on the next install/uninstall).
func installExe(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".new"
	if err := copyFile(src, tmp); err != nil {
		os.Remove(tmp)
		return err
	}
	old := dst + ".old"
	os.Remove(old)
	if err := os.Rename(dst, old); err != nil && !errors.Is(err, os.ErrNotExist) {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Rename(old, dst) // put the previous binary back
		os.Remove(tmp)
		return err
	}
	os.Remove(old)
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// checkDeletable refuses paths whose removal would be a disaster if a Spec
// were misconfigured: relative paths and volume roots.
func checkDeletable(dir string) error {
	if dir == "" || !filepath.IsAbs(dir) || filepath.VolumeName(dir) == "" {
		return fmt.Errorf("%q: нужен абсолютный путь", dir)
	}
	clean := filepath.Clean(dir)
	if filepath.Dir(clean) == clean {
		return fmt.Errorf("%q: корень диска не удаляю", dir)
	}
	return nil
}

func removeDir(dir string) error {
	if err := checkDeletable(dir); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// removeInstallDir deletes dir now, or, when the running executable is
// inside it (uninstall started from C:\Program Files\RHelper\rh-agent.exe),
// schedules the deletion: Windows cannot delete a running exe.
//
// Deferred deletion uses a detached "cmd: wait ~3 s, rmdir" rather than
// MoveFileEx(MOVEFILE_DELAY_UNTIL_REBOOT): the folder is gone right after
// uninstall instead of after the next reboot (which may be weeks away), and
// one rmdir covers the whole tree; MoveFileEx would need an entry per file
// plus the directory and leaves a stale rh-agent.exe around until then.
func removeInstallDir(dir string) error {
	if err := checkDeletable(dir); err != nil {
		return err
	}
	if exe, err := os.Executable(); err == nil && isInside(exe, dir) {
		return deleteLater(dir)
	}
	return os.RemoveAll(dir)
}

// deleteLaterCmdLine is the cmd.exe command line that waits ~3 s (ping -n 4)
// and removes dir. /s makes cmd strip just the outer quotes. Characters cmd
// would interpret even inside quotes (%, ^, !, ") or that could break out of
// them are refused.
func deleteLaterCmdLine(dir string) (string, error) {
	if err := checkDeletable(dir); err != nil {
		return "", err
	}
	if strings.ContainsAny(dir, "\"%^!&|<>\r\n") {
		return "", fmt.Errorf("%q: недопустимые символы в пути", dir)
	}
	return fmt.Sprintf(`cmd.exe /d /s /c "ping -n 4 127.0.0.1 >nul & rmdir /s /q "%s""`, filepath.Clean(dir)), nil
}

// DetachDirPrefix names the temp directories "rh-agent service-install/
// -uninstall" relaunch themselves from (%TEMP%\rhelper-<cmd>-<random>).
const DetachDirPrefix = "rhelper-"

// IsDetachDir reports whether dir is directly inside os.TempDir() and named
// DetachDirPrefix*: the only directories DeleteDirLater removes.
func IsDetachDir(dir string) bool {
	if !filepath.IsAbs(dir) || !strings.HasPrefix(strings.ToLower(filepath.Base(dir)), DetachDirPrefix) {
		return false
	}
	return strings.EqualFold(longPath(filepath.Dir(filepath.Clean(dir))), longPath(filepath.Clean(os.TempDir())))
}

// longPath expands 8.3 short names (C:\Users\OLEG~1) so equal paths compare
// equal; p is returned as is if that fails.
func longPath(p string) string {
	u, err := windows.UTF16FromString(p)
	if err != nil {
		return p
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetLongPathName(&u[0], &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || int(n) > len(buf) {
		return p
	}
	return filepath.Clean(windows.UTF16ToString(buf[:n]))
}

// DeleteDirLater removes dir ~3 s from now by a detached cmd (for the
// detach temp directory holding the running exe). Anything but a
// DetachDirPrefix directory directly in os.TempDir() is refused.
func DeleteDirLater(dir string) error {
	if !IsDetachDir(dir) {
		return fmt.Errorf("%q: не временный каталог RHelper (%s*), не удаляю", dir, filepath.Join(os.TempDir(), DetachDirPrefix))
	}
	return deleteLater(dir)
}

func deleteLater(dir string) error {
	line, err := deleteLaterCmdLine(dir)
	if err != nil {
		return err
	}
	cmd := exec.Command(systemExe(`System32\cmd.exe`))
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine:       line,
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// removeDefenderExclusions removes the Add-MpPreference exclusions the
// installer added. Defender may be absent or managed by policy: failures are
// only logged.
func removeDefenderExclusions(paths ...string) {
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = "'" + strings.ReplaceAll(p, "'", "''") + "'"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, systemExe(`System32\WindowsPowerShell\v1.0\powershell.exe`),
		"-NoProfile", "-NonInteractive", "-Command",
		"Remove-MpPreference -ExclusionPath "+strings.Join(quoted, ",")+" -ErrorAction Stop")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if out, err := cmd.CombinedOutput(); err != nil {
		slog.Warn("не удалось убрать исключения Защитника Windows", "paths", paths, "err", err, "output", strings.TrimSpace(string(out)))
	}
}

// systemExe returns the full path of a Windows binary (no PATH lookup).
func systemExe(rel string) string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return filepath.Join(root, rel)
}
