//go:build linux || darwin

package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// ServiceRun is "rh-agent service", started by systemd/launchd: the agent in
// the foreground, logging to stderr (journald; launchd: LaunchdLogPath).
// Like "rh-agent run" it fails (exit code 1) when the agent stops by itself,
// including after a self-update, and the service manager restarts it
// (Restart=always / KeepAlive). SIGTERM (service stop) is a clean exit.
func ServiceRun(cfgPath string, run func(ctx context.Context) error) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("rh-agent service starting", "pid", os.Getpid(), "config", cfgPath)
	err := run(ctx)
	switch {
	case ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled)):
		slog.Info("rh-agent service stopped by signal")
		return nil
	case err == nil:
		err = errors.New("агент завершился сам")
	}
	slog.Error("rh-agent service: agent stopped, exiting with code 1", "err", err)
	return err
}

// detachFromCaller is the first step of service-install/-uninstall. Run by
// Claude through the exec op ("sudo rh-agent service-uninstall"), the
// command sits in the exec's process group, which is SIGKILLed when the
// call ends — and Unpair ends the agent's session, so the call ends at once.
// A new session (or at least a new process group) keeps this process out of
// that kill; SIGHUP (the sudo pty or terminal going away) and SIGPIPE (the
// output pipe closed) are ignored, writes to a closed stdout/stderr just
// fail. Leaving the service's cgroup (systemd) is not attempted: the steps
// that stop the service come last.
func detachFromCaller() {
	if _, err := unix.Setsid(); err != nil {
		// Already a process group leader (e.g. sudo with use_pty runs the
		// command in its own session): a new group is enough or not needed.
		if err := unix.Setpgid(0, 0); err != nil {
			slog.Debug("detach: setpgid", "err", err)
		}
	}
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
}

// requireRoot: installing or removing the service changes system files.
func requireRoot(cmd string) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("нужны права администратора: запустите через sudo (sudo rh-agent %s)", cmd)
	}
	return nil
}

// requirePaired: the installer runs "rh-agent pair" before service-install.
func requirePaired(cfgPath string) error {
	if _, err := LoadConfig(cfgPath); err != nil {
		return fmt.Errorf("устройство ещё не привязано: сначала выполните «sudo rh-agent pair» (%v)", err)
	}
	return nil
}

// installSelf copies the running binary to UnixExePath (unless it already
// runs from there) and returns that path.
func installSelf() (string, error) {
	src, err := os.Executable()
	if err == nil {
		src, err = filepath.EvalSymlinks(src)
	}
	if err != nil {
		return "", fmt.Errorf("путь к программе: %w", err)
	}
	if same, err := filepath.EvalSymlinks(UnixExePath); err == nil && same == src {
		return UnixExePath, nil
	}
	if err := installFile(src, UnixExePath, 0o755); err != nil {
		return "", fmt.Errorf("не удалось скопировать программу в %s: %w", UnixExePath, err)
	}
	return UnixExePath, nil
}

// installFile copies src to dst through a temp file in dst's directory and
// an atomic rename (a running dst keeps its old inode).
func installFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeFileAtomic(dst, mode, func(w io.Writer) error {
		_, err := io.Copy(w, in)
		return err
	})
}

// writeFileAtomic writes dst (owned by the caller, root; mode) through a
// temp file + rename, creating its directory (0755) if needed.
func writeFileAtomic(dst string, mode os.FileMode, write func(io.Writer) error) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dst)+".new-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	err = write(tmp)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(name, dst)
	}
	if err != nil {
		os.Remove(name)
	}
	return err
}

// writeTextFile writes a service definition (0644).
func writeTextFile(dst, text string) error {
	err := writeFileAtomic(dst, 0o644, func(w io.Writer) error {
		_, err := io.WriteString(w, text)
		return err
	})
	if err != nil {
		return fmt.Errorf("не удалось записать %s: %w", dst, err)
	}
	return nil
}

// command runs a service-manager command; the error carries its output.
func command(name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		cmd := strings.Join(append([]string{name}, args...), " ")
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("%s: %w: %s", cmd, err, msg)
		}
		return fmt.Errorf("%s: %w", cmd, err)
	}
	return nil
}

// unpairAndRemoveFiles is the common part of service-uninstall: unpair the
// device on the relay (DELETE /api/self; an unreachable relay is only a
// warning), then remove the config (the default config directory, and
// cfgPath if it is elsewhere), the extra files and the installed binary.
// It runs before the service is stopped: an uninstall started from inside
// the service (exec from Claude) is killed when the service stops.
func unpairAndRemoveFiles(cfgPath string, extra ...string) error {
	if cfg, err := LoadConfig(cfgPath); err != nil {
		slog.Warn("конфиг не прочитан, устройство на посреднике не отвязано (удалите его через Claude)", "err", err)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := Unpair(ctx, cfg)
		cancel()
		if err != nil {
			slog.Warn("не удалось отвязать устройство на посреднике (удалите его через Claude)", "err", err)
		}
	}
	var errs []error
	remove := func(path string, all bool) {
		var err error
		if all {
			err = os.RemoveAll(path)
		} else if err = os.Remove(path); errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("не удалось удалить %s: %w", path, err))
		}
	}
	// The fixed default directory (never a directory derived from --config).
	defDir := filepath.Dir(ConfigPath())
	remove(defDir, true)
	if !sameDir(filepath.Dir(cfgPath), defDir) {
		remove(cfgPath, false)
	}
	for _, p := range extra {
		remove(p, false)
	}
	remove(UnixExePath, false)
	return errors.Join(errs...)
}
