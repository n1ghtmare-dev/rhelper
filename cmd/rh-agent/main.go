// Command rh-agent runs on a device: it pairs the device with the relay and
// keeps a connection to it, executing operations requested by a controller.
//
//	rh-agent pair [--relay URL] [--config PATH]
//	rh-agent run [--config PATH]
//	rh-agent service-install [--config PATH]    (as administrator / root)
//	rh-agent service-uninstall [--config PATH]  (as administrator / root)
//	rh-agent service [--config PATH]            (started by the Windows SCM, systemd or launchd)
//	rh-agent desktop                            (Windows: started by the service in the user's session)
//	rh-agent version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/agent/ops"
	"github.com/n1ghtmare-dev/rhelper/internal/desktop"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/version"
)

func usage() {
	fmt.Fprintf(os.Stderr, "usage:\n  rh-agent pair [--relay URL] [--config PATH]\n  rh-agent run [--config PATH]\n  rh-agent service-install [--config PATH]\n  rh-agent service-uninstall [--config PATH]\n  rh-agent version\n")
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "pair":
		fs := flag.NewFlagSet("pair", flag.ExitOnError)
		relayURL := fs.String("relay", os.Getenv("RH_RELAY"), "relay URL")
		cfgPath := fs.String("config", agent.ConfigPath(), "config file")
		fs.Parse(os.Args[2:])
		if *relayURL == "" {
			err = errors.New("укажите --relay с адресом вашего сервера RHelper")
			break
		}
		err = pair(ctx, *relayURL, *cfgPath)
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		cfgPath := fs.String("config", agent.ConfigPath(), "config file")
		fs.Parse(os.Args[2:])
		err = run(ctx, *cfgPath, nil)
	case "service":
		fs := flag.NewFlagSet("service", flag.ExitOnError)
		cfgPath := fs.String("config", agent.ConfigPath(), "config file")
		fs.Parse(os.Args[2:])
		err = serviceRun(*cfgPath, func(ctx context.Context) error { return run(ctx, *cfgPath, startDesktop) })
	case "desktop":
		err = desktopRun(ctx)
	case "service-install":
		fs := flag.NewFlagSet("service-install", flag.ExitOnError)
		cfgPath := fs.String("config", agent.ConfigPath(), "config file")
		fs.Parse(os.Args[2:])
		err = report(serviceInstall(*cfgPath), "Служба RHelper установлена и запущена.")
	case "service-uninstall":
		fs := flag.NewFlagSet("service-uninstall", flag.ExitOnError)
		cfgPath := fs.String("config", agent.ConfigPath(), "config file")
		fs.Parse(os.Args[2:])
		err = report(serviceUninstall(*cfgPath), "RHelper удалён с этого устройства.")
	case desktop.ShellOpenCommand: // hidden: the desktop helper runs it as the user
		if len(os.Args) != 3 {
			usage()
		}
		if err := desktop.ShellOpen(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	case "version", "--version", "-v":
		fmt.Println(version.Version)
	default:
		usage()
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "rh-agent:", err)
		os.Exit(1)
	}
}

// backgroundError: service-install/-uninstall relaunched itself in the
// background (see agent.NeedsDetach); msg tells the user, the exit code is 0.
type backgroundError struct{ msg string }

func (e *backgroundError) Error() string { return e.msg }

// report prints ok on success or the background message; other errors are
// returned.
func report(err error, ok string) error {
	var bg *backgroundError
	switch {
	case errors.As(err, &bg):
		fmt.Println(bg.msg)
		return nil
	case err == nil:
		fmt.Println(ok)
	}
	return err
}

func pair(ctx context.Context, relayURL, cfgPath string) error {
	// The relay hands out the device secret once: make sure it can be saved.
	if err := agent.CheckConfigWritable(cfgPath); err != nil {
		return fmt.Errorf("не могу сохранить настройки (запустите от администратора?): %w", err)
	}
	fmt.Println("Подключаюсь к", relayURL, "...")
	cfg, err := agent.Pair(ctx, relayURL, func(code string) {
		fmt.Println()
		fmt.Println("  ==========================================")
		fmt.Println()
		fmt.Printf("     Код для кабинета RHelper:   %s\n", code)
		fmt.Println()
		fmt.Println("  ==========================================")
		fmt.Println()
		fmt.Println("  Код действует 10 минут. Жду подтверждения...")
	})
	if err != nil {
		return err
	}
	if err := agent.SaveConfig(cfgPath, cfg); err != nil {
		return err
	}
	fmt.Println()
	fmt.Println("  Готово! Устройство привязано.")
	fmt.Println("  Настройки сохранены:", cfgPath)
	return nil
}

// run connects the agent to the relay. withDesktop, if set (the Windows
// service), sets up the desktop helper and its tray and routes
// screenshot/mouse/keyboard to it; it returns whether a helper is connected
// now (nil: never).
func run(ctx context.Context, cfgPath string, withDesktop func(ctx context.Context, d *agent.Dispatcher, dev *device) func() bool) error {
	cfg, err := agent.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	// After a self-update ctx is cancelled with errUpdated: run returns it,
	// so the process exits with code 1 and the service manager (SCM
	// recovery, systemd/launchd Restart=always) starts the new binary.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	d := agent.NewDispatcher()
	upd := newUpdater(cfg.RelayURL, func(from, to string) {
		cancel(fmt.Errorf("%w: %s → %s", errUpdated, from, to))
	})
	// R12: automatic update checks wait until no call is running.
	upd.Busy = func() bool { return d.InFlight() > 0 }
	if upd.Exe != "" {
		go agent.CleanupOld(ctx, upd.Exe, cleanupOldRetry, cleanupOldTries)
		go upd.Loop(ctx)
	}
	dev := newDevice(cfgPath, cfg)
	// R11: the pause is the user's stop button — it also stops the calls
	// already running (exec trees are killed, desktop ops aborted).
	dev.st.OnChange(func(paused bool) {
		if paused {
			if n := d.CancelInFlight(); n > 0 {
				slog.Info("pause: cancelled calls in flight", "count", n)
			}
		}
	})
	d.Register(proto.OpPing, agent.PingHandler)
	ops.Register(d) // exec, file_read, file_write, download, sysinfo; desktop ops → no_interactive_session
	// On pause every call is refused (the relay refuses them too once told).
	d.SetGate(func(string) error {
		if dev.st.Paused(time.Now()) {
			return errors.New(proto.ErrPaused)
		}
		return nil
	})
	d.SetObserver(dev.act.Begin, dev.act.End)
	var hasDesktop func() bool
	if withDesktop != nil {
		hasDesktop = withDesktop(ctx, d, dev)
	}
	d.Register(proto.OpSysInfo, ops.SysInfoHandler(version.Version, hasDesktop))
	d.Register(proto.OpUpdate, upd.Handler)
	// Hello.Desktop is fixed per connection and the helper usually connects
	// a few seconds after the service, so it is reported at startup only;
	// sysinfo shows the live state.
	hello := agent.NewHello(version.Version, hasDesktop != nil && hasDesktop())
	pausedChanged := make(chan struct{}, 1)
	dev.st.OnChange(func(bool) { poke(pausedChanged) })
	err = agent.Run(ctx, cfg, d, hello, agent.Options{
		OnEvent: func(ev proto.Event) {
			slog.Info("event from relay", "event", ev.Event, "name", ev.Name)
			if ev.Event == proto.EventRenamed {
				dev.setName(ev.Name)
			}
		},
		OnOnline: func(on bool) {
			dev.setOnline(on)
			if on && upd.Exe != "" {
				go upd.CheckLogged(ctx) // a check at every connect
			}
		},
		Paused:        func() bool { return dev.st.Paused(time.Now()) },
		PausedChanged: pausedChanged,
	})
	if cause := context.Cause(ctx); errors.Is(cause, errUpdated) {
		slog.Info("restarting on the new binary", "reason", cause)
		return cause
	}
	return err
}

// errUpdated ends run after a self-update (exit code 1 → restart).
var errUpdated = errors.New("агент обновлён, перезапуск")

// Retries of removing the previous binary after an update: the old desktop
// helper may hold it for a while (until the new service relaunches it).
const (
	cleanupOldRetry = 30 * time.Second
	cleanupOldTries = 40
)

// newUpdater sets up the self-update of this binary (Exe is "" if its path
// is unknown: then only the update op runs, and fails).
func newUpdater(relayURL string, onUpdated func(from, to string)) *agent.Updater {
	u := &agent.Updater{RelayURL: relayURL, Current: version.Version, OnUpdated: onUpdated}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		slog.Error("self-update disabled: executable path", "err", err)
		return u
	}
	u.Exe = exe
	return u
}

// poke does a non-blocking send on a 1-buffered "something changed" channel.
func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// device is the live state the tray shows: connected to the relay, paused,
// busy (a call runs or ran < 10 s ago) and the device name from the relay.
type device struct {
	st  *agent.State
	act *agent.Activity

	mu        sync.Mutex
	online    bool
	name      string
	listeners []func()
}

func newDevice(cfgPath string, cfg agent.Config) *device {
	dev := &device{st: agent.NewState(cfgPath, cfg, time.Now()), act: agent.NewActivity()}
	dev.st.OnChange(func(on bool) {
		slog.Info("pause changed", "paused", on)
		dev.changed()
	})
	dev.act.OnChange(func(bool) { dev.changed() })
	return dev
}

// onChange registers f, called after any change of the state.
func (dev *device) onChange(f func()) {
	dev.mu.Lock()
	dev.listeners = append(dev.listeners, f)
	dev.mu.Unlock()
}

func (dev *device) changed() {
	dev.mu.Lock()
	ls := dev.listeners
	dev.mu.Unlock()
	for _, f := range ls {
		f()
	}
}

func (dev *device) setOnline(on bool) {
	dev.mu.Lock()
	same := dev.online == on
	dev.online = on
	dev.mu.Unlock()
	if !same {
		dev.changed()
	}
}

func (dev *device) setName(name string) {
	dev.mu.Lock()
	same := dev.name == name
	dev.name = name
	dev.mu.Unlock()
	if !same {
		dev.changed()
	}
}

// snapshot is the state event for the desktop helper.
func (dev *device) snapshot(now time.Time) proto.Event {
	dev.mu.Lock()
	ev := proto.Event{Event: proto.EventState, Online: dev.online, Name: dev.name}
	dev.mu.Unlock()
	ev.Paused = dev.st.Paused(now)
	ev.Busy = dev.act.Busy(now)
	return ev
}

// maxTrayPause bounds a pause deadline asked for by the tray.
const maxTrayPause = 25 * time.Hour

// applyPause carries out a pause request from the tray (proto.EventPaused):
// Value false — «снять паузу»; true with Until — «на 1 час» (saved); true
// without Until — «до перезагрузки» (memory only).
func (dev *device) applyPause(ev proto.Event, now time.Time) error {
	if ev.Value == nil {
		return errors.New("paused event without value")
	}
	if !*ev.Value {
		return dev.st.Resume()
	}
	if ev.Until == 0 {
		return dev.st.PauseUntilRestart()
	}
	until := time.Unix(ev.Until, 0)
	if !until.After(now) || until.Sub(now) > maxTrayPause {
		return fmt.Errorf("bad pause deadline %s", until.Format(time.RFC3339))
	}
	return dev.st.Pause(until)
}
