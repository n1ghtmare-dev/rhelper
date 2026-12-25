package main

import (
	"context"
	"log"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/agent/ops"
	"github.com/n1ghtmare-dev/rhelper/internal/desktop"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/winsvc"
)

// spec is the real service; a non-default --config is passed to the service.
func spec(cfgPath string) winsvc.Spec {
	sp := winsvc.DefaultSpec()
	sp.Config = cfgPath
	return sp
}

func serviceInstall(cfgPath string) error {
	if bg := maybeDetach("service-install", cfgPath, "Установка запущена в фоне, служба перезапустится через несколько секунд."); bg != nil {
		return bg
	}
	defer detachedDone()
	exe, err := os.Executable()
	if err != nil {
		return detachedResult(err)
	}
	return detachedResult(winsvc.Install(spec(cfgPath), exe))
}

func serviceUninstall(cfgPath string) error {
	if bg := maybeDetach("service-uninstall", cfgPath, "Удаление запущено в фоне, устройство отключится через несколько секунд."); bg != nil {
		return bg
	}
	defer detachedDone()
	return detachedResult(winsvc.Uninstall(spec(cfgPath)))
}

// serviceCfgPath is the --config the service runs with (startDesktop needs it
// to start the uninstaller with the same config).
var serviceCfgPath string

func serviceRun(cfgPath string, run func(ctx context.Context) error) error {
	serviceCfgPath = cfgPath
	sp := spec(cfgPath)
	return winsvc.Run(sp.Name, sp.LogPath(), run)
}

// desktopRun is "rh-agent desktop": the helper the service starts in the
// user's session. It has no console, so it logs to desktop.log next to the
// service's agent.log (same rotation); the tray's «Открыть журнал» shows
// agent.log.
func desktopRun(ctx context.Context) error {
	sp := spec(agent.ConfigPath())
	dir := filepath.Dir(sp.LogPath())
	if lw, err := winsvc.OpenLog(filepath.Join(dir, desktop.HelperLog), winsvc.MaxLogSize); err == nil {
		defer lw.Close()
		slog.SetDefault(slog.New(slog.NewTextHandler(lw, nil)))
		log.SetOutput(lw)
	}
	slog.Info("desktop helper starting", "pid", os.Getpid())
	err := desktop.RunHelper(ctx, desktop.HelperOptions{AgentLog: sp.LogPath()})
	slog.Info("desktop helper stopped", "err", err)
	return err
}

// Pipe Listen retry delays (R7: the pipe can be briefly taken, e.g. by the
// previous instance of the service still shutting down).
const (
	listenRetryMin = time.Second
	listenRetryMax = 30 * time.Second
)

// startDesktop runs in the service: it opens the pipe (retrying with backoff
// 1s → 30s), then keeps the desktop helper ("rh-agent desktop") running in
// the user's session, routes screenshot/mouse/keyboard to it, sends it the
// tray state and carries out the tray's requests (pause, exit, uninstall).
// Until the pipe is up the desktop ops answer no_interactive_session.
func startDesktop(ctx context.Context, d *agent.Dispatcher, dev *device) func() bool {
	exe, err := os.Executable()
	if err != nil {
		slog.Error("desktop disabled: executable path", "err", err)
		return nil
	}
	publish := make(chan struct{}, 1)
	hub := &desktop.Hub{
		Verify:    desktop.VerifyHelperClient(exe),
		OnConnect: func() { poke(publish) },
		OnEvent: func(ev proto.Event) {
			slog.Info("event from desktop helper", "event", ev.Event)
			switch ev.Event {
			case proto.EventPaused:
				if err := dev.applyPause(ev, time.Now()); err != nil {
					slog.Warn("pause from tray", "err", err)
				}
			case proto.EventExit:
				slog.Info("«Выход» in the tray: stopping the service until reboot")
				winsvc.RequestStop(ctx)
			case proto.EventUninstall:
				// The helper asked the user and checked that the session user
				// is an administrator (desktop.sessionUserIsAdmin).
				startUninstaller(exe, serviceCfgPath)
			}
		},
	}
	dev.onChange(func() { poke(publish) })
	// One publisher goroutine: state events are sent in order and the
	// callers (pipe reader, relay connection, timers) never block on the pipe.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-publish:
				if !hub.Connected() {
					continue
				}
				if err := hub.SendEvent(dev.snapshot(time.Now())); err != nil {
					slog.Warn("cannot send state to desktop helper", "err", err)
				}
			}
		}
	}()
	go func() {
		ln := listenWithRetry(ctx)
		if ln == nil {
			return
		}
		go func() {
			if err := hub.Serve(ctx, ln); err != nil && ctx.Err() == nil {
				slog.Error("desktop pipe stopped", "err", err)
			}
		}()
		// Only now: a helper started before the pipe exists would give up.
		(&winsvc.Launcher{Exe: exe, Args: []string{"desktop"}, Quit: hub.Disconnect}).Run(ctx)
	}()
	ops.RegisterDesktop(d, hub)
	return hub.Connected
}

// listenWithRetry creates the service pipe, retrying with backoff until it
// succeeds or ctx is done (nil).
func listenWithRetry(ctx context.Context) net.Listener {
	wait := listenRetryMin
	for {
		ln, err := desktop.Listen(desktop.PipeName, "")
		if err == nil {
			return ln
		}
		slog.Error("cannot create desktop pipe, retrying", "pipe", desktop.PipeName, "err", err, "retry_in", wait.String())
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		if wait *= 2; wait > listenRetryMax {
			wait = listenRetryMax
		}
	}
}

// startUninstaller runs "rh-agent service-uninstall" as a separate SYSTEM
// process: it stops and deletes this service (so it cannot run inside it),
// unpairs the device and removes the files. Its output is discarded: the
// log directory is deleted as part of the uninstall.
func startUninstaller(exe, cfgPath string) {
	args := []string{"service-uninstall"}
	if cfgPath != "" {
		args = append(args, "--config", cfgPath)
	}
	cmd := exec.Command(exe, args...)
	// Not the install dir: a working directory there would keep it from
	// being deleted.
	if sys, err := windows.GetSystemDirectory(); err == nil {
		cmd.Dir = sys
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		slog.Error("cannot start the uninstaller", "err", err)
		return
	}
	slog.Info("uninstall requested from the tray, uninstaller started", "pid", cmd.Process.Pid)
	cmd.Process.Release()
}
