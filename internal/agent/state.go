package agent

import (
	"log/slog"
	"sync"
	"time"
)

// State is the device's pause («Пауза» in the tray). While paused every call
// is refused with proto.ErrPaused and the relay is told so.
//
//   - Pause(until) — «на 1 час»: saved in the config (Paused, PausedUntil), so
//     it survives a service restart or a reboot until the deadline;
//   - PauseUntilRestart — «до перезагрузки»: memory only, the saved pause is
//     cleared, so the next start of the service is not paused;
//   - Resume — «снять паузу».
//
// A config with Paused=true and no PausedUntil (written by hand or by an
// older version) means paused without a deadline.
type State struct {
	mu        sync.Mutex
	path      string // config file; "" = nothing is persisted
	cfg       Config
	paused    bool
	until     time.Time // zero: no deadline
	timer     *time.Timer
	listeners []func(paused bool)
}

// NewState restores the pause from cfg (loaded from path) as of now.
func NewState(path string, cfg Config, now time.Time) *State {
	s := &State{path: path, cfg: cfg}
	if cfg.Paused && (cfg.PausedUntil.IsZero() || now.Before(cfg.PausedUntil)) {
		s.paused, s.until = true, cfg.PausedUntil
		s.armLocked(now)
	}
	return s
}

// OnChange registers f, called (outside the lock) whenever the pause turns
// on or off, including when its deadline passes.
func (s *State) OnChange(f func(paused bool)) {
	s.mu.Lock()
	s.listeners = append(s.listeners, f)
	s.mu.Unlock()
}

// Paused reports whether calls are refused at now.
func (s *State) Paused(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pausedLocked(now)
}

func (s *State) pausedLocked(now time.Time) bool {
	return s.paused && (s.until.IsZero() || now.Before(s.until))
}

// Pause pauses the device until the deadline and saves it in the config. The
// pause applies even if saving fails (the error is returned for the log).
func (s *State) Pause(until time.Time) error {
	return s.set(true, until, true)
}

// PauseUntilRestart pauses the device until the agent restarts; the config is
// cleared of any saved pause.
func (s *State) PauseUntilRestart() error {
	return s.set(true, time.Time{}, false)
}

// Resume lifts the pause.
func (s *State) Resume() error {
	return s.set(false, time.Time{}, false)
}

func (s *State) set(paused bool, until time.Time, persist bool) error {
	now := time.Now()
	s.mu.Lock()
	was := s.pausedLocked(now)
	s.paused, s.until = paused, until
	s.armLocked(now)
	err := s.saveLocked(persist)
	is := s.pausedLocked(now)
	ls := s.listeners
	s.mu.Unlock()
	if was != is {
		notify(ls, is)
	}
	return err
}

// armLocked (re)starts the expiry timer for the current deadline.
func (s *State) armLocked(now time.Time) {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if !s.paused || s.until.IsZero() {
		return
	}
	until := s.until
	s.timer = time.AfterFunc(until.Sub(now), func() { s.expire(until) })
}

// expire ends the pause whose deadline was until (if it is still that one).
func (s *State) expire(until time.Time) {
	s.mu.Lock()
	if !s.paused || !s.until.Equal(until) {
		s.mu.Unlock()
		return
	}
	if d := time.Until(until); d > 0 { // timer fired early (clock change)
		s.timer = time.AfterFunc(d, func() { s.expire(until) })
		s.mu.Unlock()
		return
	}
	s.paused, s.until, s.timer = false, time.Time{}, nil
	err := s.saveLocked(false)
	ls := s.listeners
	s.mu.Unlock()
	if err != nil {
		slog.Warn("cannot clear the expired pause in the config", "err", err)
	}
	slog.Info("pause expired")
	notify(ls, false)
}

// saveLocked writes the pause to the config: the deadline if persist, else
// "not paused". Nothing is written if the config already says so.
func (s *State) saveLocked(persist bool) error {
	if s.path == "" {
		return nil
	}
	want := s.cfg
	want.Paused, want.PausedUntil = false, time.Time{}
	if persist && s.paused {
		want.Paused, want.PausedUntil = true, s.until
	}
	if want.Paused == s.cfg.Paused && want.PausedUntil.Equal(s.cfg.PausedUntil) {
		return nil
	}
	if err := SaveConfig(s.path, want); err != nil {
		return err
	}
	s.cfg = want
	return nil
}

func notify(ls []func(bool), v bool) {
	for _, f := range ls {
		f(v)
	}
}

// BusyHold: the tray shows «ИИ работает…» while a call runs and this long
// after the last one ends.
const BusyHold = 10 * time.Second

// Activity tracks calls in flight for the tray's busy icon: busy while any
// call runs and BusyHold after the last one.
type Activity struct {
	mu        sync.Mutex
	now       func() time.Time
	hold      time.Duration
	inflight  int
	lastEnd   time.Time
	busy      bool // last value reported to listeners
	timer     *time.Timer
	listeners []func(busy bool)
}

// NewActivity returns an idle Activity.
func NewActivity() *Activity { return &Activity{now: time.Now, hold: BusyHold} }

// OnChange registers f, called (outside the lock) when busy flips.
func (a *Activity) OnChange(f func(busy bool)) {
	a.mu.Lock()
	a.listeners = append(a.listeners, f)
	a.mu.Unlock()
}

// Busy reports whether a call runs at now or ended less than BusyHold ago.
func (a *Activity) Busy(now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.busyLocked(now)
}

func (a *Activity) busyLocked(now time.Time) bool {
	return a.inflight > 0 || (!a.lastEnd.IsZero() && now.Sub(a.lastEnd) < a.hold)
}

// Begin marks the start of a call.
func (a *Activity) Begin() {
	a.mu.Lock()
	a.inflight++
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	a.updateLocked() // unlocks
}

// End marks the end of a call started with Begin.
func (a *Activity) End() {
	a.mu.Lock()
	if a.inflight > 0 {
		a.inflight--
	}
	if a.inflight == 0 {
		a.lastEnd = a.now()
		if a.timer != nil {
			a.timer.Stop()
		}
		a.timer = time.AfterFunc(a.hold, a.recheck)
	}
	a.updateLocked()
}

func (a *Activity) recheck() {
	a.mu.Lock()
	a.updateLocked()
}

// updateLocked reports a flip of busy to the listeners and unlocks a.mu.
func (a *Activity) updateLocked() {
	b := a.busyLocked(a.now())
	if b == a.busy {
		a.mu.Unlock()
		return
	}
	a.busy = b
	ls := a.listeners
	a.mu.Unlock()
	notify(ls, b)
}
