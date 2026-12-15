package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
)

// errNoSystemd: the unit needs systemd as the init system.
var errNoSystemd = errors.New("systemd не найден (нет /run/systemd/system): службу RHelper можно поставить только на систему с systemd; на других запускайте «rh-agent run» средствами своей системы инициализации")

func hasSystemd() bool {
	fi, err := os.Stat("/run/systemd/system")
	return err == nil && fi.IsDir()
}

// ServiceInstall is "rh-agent service-install" (as root): copies the binary
// to /usr/local/bin/rh-agent, writes /etc/systemd/system/rhelper.service,
// enables it and (re)starts it. The device must be paired already.
func ServiceInstall(cfgPath string) error {
	if err := requireRoot("service-install"); err != nil {
		return err
	}
	detachFromCaller()
	if !hasSystemd() {
		return errNoSystemd
	}
	if err := requirePaired(cfgPath); err != nil {
		return err
	}
	exe, err := installSelf()
	if err != nil {
		return err
	}
	unit, err := RenderSystemdUnit(UnitParams{Exe: exe, Args: serviceArgs(cfgPath)})
	if err != nil {
		return err
	}
	if err := writeTextFile(SystemdUnitPath, unit); err != nil {
		return err
	}
	if err := command("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err := command("systemctl", "enable", SystemdUnitName); err != nil {
		return fmt.Errorf("не удалось включить службу: %w", err)
	}
	// restart, not start: a reinstall must pick up the new binary and unit.
	if err := command("systemctl", "restart", SystemdUnitName); err != nil {
		return fmt.Errorf("не удалось запустить службу (журнал: journalctl -u rhelper -n 50): %w", err)
	}
	// Type=simple: "restart" returns once the process is started; give a
	// failing start (bad config, ...) a moment to show.
	time.Sleep(2 * time.Second)
	if err := command("systemctl", "is-active", "--quiet", SystemdUnitName); err != nil {
		return fmt.Errorf("служба не работает (журнал: journalctl -u rhelper -n 50): %w", err)
	}
	return nil
}

// ServiceUninstall is "rh-agent service-uninstall" (as root): unpairs the
// device, removes the config and the binary, disables and stops the service
// and removes its unit file.
func ServiceUninstall(cfgPath string) error {
	if err := requireRoot("service-uninstall"); err != nil {
		return err
	}
	detachFromCaller()
	errs := []error{unpairAndRemoveFiles(cfgPath)}
	if !hasSystemd() {
		slog.Warn("systemd не найден, службу не трогаю")
		return errors.Join(errs...)
	}
	if _, err := os.Stat(SystemdUnitPath); err == nil {
		if err := command("systemctl", "disable", SystemdUnitName); err != nil {
			slog.Warn("не удалось выключить службу", "err", err)
		}
	}
	removeUnit := func() {
		if err := os.Remove(SystemdUnitPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("не удалось удалить %s: %w", SystemdUnitPath, err))
		}
		if err := command("systemctl", "daemon-reload"); err != nil {
			slog.Warn("systemctl daemon-reload", "err", err)
		}
	}
	// Started from inside the service (exec from Claude), stopping it kills
	// this process too: remove the unit file first (a running unit stays
	// loaded until it is stopped).
	if insideService() {
		removeUnit()
	}
	if err := command("systemctl", "stop", SystemdUnitName); err != nil {
		slog.Warn("не удалось остановить службу", "err", err)
	}
	removeUnit()
	return errors.Join(errs...)
}

// insideService reports whether this process runs in the rhelper.service
// cgroup.
func insideService() bool {
	b, err := os.ReadFile("/proc/self/cgroup")
	return err == nil && strings.Contains(string(b), "/"+SystemdUnitName)
}
