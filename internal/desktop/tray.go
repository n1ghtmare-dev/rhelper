package desktop

import (
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Tray texts (the user sees them; Russian per the spec).
const (
	trayApp           = "RHelper"
	statusOnline      = "В сети"
	statusOffline     = "Нет связи"
	statusPaused      = "На паузе"
	statusBusy        = "ИИ работает…"
	menuPause         = "Пауза"
	menuPauseHour     = "на 1 час"
	menuPauseRestart  = "до перезагрузки"
	menuResume        = "снять паузу"
	menuOpenLog       = "Открыть журнал"
	menuExit          = "Выход"
	menuUninstall     = "Удалить RHelper…"
	uninstallQuestion = "Удалить RHelper и отключить удалённый доступ?"
	uninstallAdmin    = "Удаление доступно только администратору."
	// ToastText is shown on the first call after IdleBeforeToast of quiet.
	ToastText = "ИИ подключился к компьютеру"
)

// IdleBeforeToast: a call after this much idle time pops up ToastText.
const IdleBeforeToast = 5 * time.Minute

// TrayView is what the tray shows for a service state.
type TrayView struct {
	Title  string // disabled first menu line: «RHelper — <имя устройства>»
	Status string // «В сети» / «Нет связи» / «На паузе» / «ИИ работает…»
	Busy   bool   // busy icon
	Paused bool   // «снять паузу» enabled
}

// trayModel turns proto.EventState from the service into a TrayView and
// decides when to show the toast. Not safe for concurrent use.
type trayModel struct {
	busy      bool
	idleSince time.Time // when busy last ended; zero: never busy yet
}

// apply returns the view for ev at now and whether to show ToastText: busy
// turned on after at least IdleBeforeToast of idleness (or for the first
// time since the helper started).
func (m *trayModel) apply(ev proto.Event, now time.Time) (TrayView, bool) {
	v := TrayView{Title: trayApp, Paused: ev.Paused}
	if ev.Name != "" {
		v.Title = trayApp + " — " + ev.Name
	}
	switch {
	case ev.Paused:
		v.Status = statusPaused
	case !ev.Online:
		v.Status = statusOffline
	case ev.Busy:
		v.Status, v.Busy = statusBusy, true
	default:
		v.Status = statusOnline
	}
	toast := false
	switch {
	case v.Busy && !m.busy:
		toast = m.idleSince.IsZero() || now.Sub(m.idleSince) >= IdleBeforeToast
		m.busy = true
	case !v.Busy && m.busy:
		m.busy, m.idleSince = false, now
	}
	return v, toast
}

// Pause requests the tray sends to the service.

func pauseHourEvent(now time.Time) proto.Event {
	on := true
	return proto.Event{Event: proto.EventPaused, Value: &on, Until: now.Add(time.Hour).Unix()}
}

func pauseUntilRestartEvent() proto.Event {
	on := true
	return proto.Event{Event: proto.EventPaused, Value: &on}
}

func resumeEvent() proto.Event {
	off := false
	return proto.Event{Event: proto.EventPaused, Value: &off}
}

// Token group attributes (winnt.h).
const (
	seGroupEnabled        = 0x00000004 // SE_GROUP_ENABLED
	seGroupUseForDenyOnly = 0x00000010 // SE_GROUP_USE_FOR_DENY_ONLY
)

// tokenGroup is one group of a user token: whether it is BUILTIN\Administrators
// and its attributes.
type tokenGroup struct {
	Admins     bool
	Attributes uint32
}

// adminFromGroups reports whether the token belongs to an administrator:
// BUILTIN\Administrators is enabled (elevated token) or deny-only (the
// UAC-filtered token of an admin's normal session). Uninstalling from the
// tray is allowed only then — the same people UAC would let through.
func adminFromGroups(gs []tokenGroup) bool {
	for _, g := range gs {
		if g.Admins && g.Attributes&(seGroupEnabled|seGroupUseForDenyOnly) != 0 {
			return true
		}
	}
	return false
}
