package desktop

import (
	"regexp"
	"strconv"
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
)

// HelperLog, the helper's log next to the service's one, also remembers the
// tray windows of earlier helpers: trayReady is logged with the window's hwnd.
const (
	HelperLog = "desktop.log"
	trayReady = "tray ready"
)

var trayReadyLine = regexp.MustCompile(`msg="` + trayReady + `" hwnd=(\d+)`)

// trayWindows returns the tray windows recorded in a helper log.
func trayWindows(log string) []uintptr {
	var out []uintptr
	for _, m := range trayReadyLine.FindAllStringSubmatch(log, -1) {
		if h, err := strconv.ParseUint(m[1], 10, strconv.IntSize); err == nil && h != 0 {
			out = append(out, uintptr(h))
		}
	}
	return out
}

// TrayView is what the tray shows for a service state.
type TrayView struct {
	Title  string // disabled first menu line: «RHelper — <имя устройства>»
	Status string // «В сети» / «Нет связи» / «На паузе» / «ИИ работает…»
	Busy   bool   // busy icon
	Paused bool   // «снять паузу» enabled
}

// trayView is what the tray shows for ev (proto.EventState from the service).
// The icon and the status are the only sign of a working AI: there are no
// pop-up notifications.
func trayView(ev proto.Event) TrayView {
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
	return v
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
