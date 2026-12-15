package winsvc

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"time"

	"golang.org/x/sys/windows/svc"
)

// stopWait bounds how long Stop/Shutdown waits for the agent to finish; the
// whole stop must take < 5 s.
const stopWait = 4 * time.Second

// ErrStopRequested is the cause of the run context's cancellation after
// RequestStop.
var ErrStopRequested = errors.New("остановка по запросу пользователя («Выход» в трее)")

type stopKey struct{}

// RequestStop asks the service whose run function got ctx to stop cleanly:
// ctx is cancelled and, once run returns, the service reports Stopped with
// exit code 0, so the recovery actions do not restart it (it keeps its
// automatic start and comes back after a reboot or Start-Service). Outside
// the service it does nothing.
func RequestStop(ctx context.Context) {
	if cancel, ok := ctx.Value(stopKey{}).(context.CancelCauseFunc); ok {
		cancel(ErrStopRequested)
	}
}

// Run is the SCM entry point ("rh-agent service"): it logs to logPath and
// runs run(ctx) until the service is stopped (ctx cancelled on Stop and
// Shutdown). If run ends on its own the service stops with exit code 1, a
// failure, so the SCM recovery actions restart it — unless RequestStop was
// called (tray «Выход»): then it stops with exit code 0 and stays stopped.
func Run(name, logPath string, run func(ctx context.Context) error) error {
	inService, err := svc.IsWindowsService()
	if err != nil {
		return err
	}
	if !inService {
		return errors.New("«rh-agent service» запускает только диспетчер служб Windows; для запуска в консоли используйте «rh-agent run»")
	}
	if lw, err := OpenLog(logPath, MaxLogSize); err == nil {
		defer lw.Close()
		slog.SetDefault(slog.New(slog.NewTextHandler(lw, nil)))
		log.SetOutput(lw)
	}
	slog.Info("service starting", "name", name)
	err = svc.Run(name, &handler{run: run, stopWait: stopWait})
	if err != nil {
		slog.Error("service failed", "err", err)
		return fmt.Errorf("service: %w", err)
	}
	slog.Info("service stopped")
	return nil
}

type handler struct {
	run      func(ctx context.Context) error
	stopWait time.Duration
}

// Execute implements svc.Handler.
func (h *handler) Execute(_ []string, r <-chan svc.ChangeRequest, s chan<- svc.Status) (bool, uint32) {
	s <- svc.Status{State: svc.StartPending}
	base, cancelCause := context.WithCancelCause(context.Background())
	defer cancelCause(nil)
	cancel := func() { cancelCause(context.Canceled) }
	ctx := context.WithValue(base, stopKey{}, cancelCause)
	done := make(chan error, 1)
	go func() { done <- h.run(ctx) }()
	s <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange}

	for {
		select {
		case <-ctx.Done(): // only RequestStop cancels ctx outside the Stop case below
			s <- svc.Status{State: svc.StopPending, WaitHint: uint32((h.stopWait + time.Second) / time.Millisecond)}
			select {
			case <-done:
			case <-time.After(h.stopWait):
				slog.Warn("agent did not stop in time, exiting anyway")
			}
			slog.Info("service stopped by the user (tray «Выход»), exit code 0: no restart until reboot")
			return false, 0
		case err := <-done:
			if errors.Is(context.Cause(ctx), ErrStopRequested) { // raced with the case above
				slog.Info("service stopped by the user (tray «Выход»), exit code 0: no restart until reboot")
				return false, 0
			}
			// The agent never ends by itself; treat it as a failure so that
			// the recovery actions (restart in 5 s) bring it back.
			slog.Error("agent stopped unexpectedly, exiting with code 1", "err", err)
			return false, 1
		case c := <-r:
			switch c.Cmd {
			case svc.Interrogate:
				s <- c.CurrentStatus
			case svc.SessionChange:
				nudgeSession() // logon/logoff/console switch: re-place the desktop helper
			case svc.Stop, svc.Shutdown:
				s <- svc.Status{State: svc.StopPending, WaitHint: uint32((h.stopWait + time.Second) / time.Millisecond)}
				cancel()
				select {
				case <-done:
				case <-time.After(h.stopWait):
					slog.Warn("agent did not stop in time, exiting anyway")
				}
				return false, 0
			}
		}
	}
}
