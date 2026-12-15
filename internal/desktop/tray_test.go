package desktop

import (
	"testing"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

func TestTrayViewStatus(t *testing.T) {
	cases := []struct {
		ev     proto.Event
		status string
		busy   bool
	}{
		{proto.Event{Event: proto.EventState, Online: true}, "В сети", false},
		{proto.Event{Event: proto.EventState}, "Нет связи", false},
		{proto.Event{Event: proto.EventState, Online: true, Paused: true}, "На паузе", false},
		{proto.Event{Event: proto.EventState, Paused: true}, "На паузе", false},
		{proto.Event{Event: proto.EventState, Online: true, Busy: true}, "ИИ работает…", true},
		{proto.Event{Event: proto.EventState, Busy: true}, "Нет связи", false},
	}
	for _, c := range cases {
		var m trayModel
		v, _ := m.apply(c.ev, time.Now())
		if v.Status != c.status || v.Busy != c.busy {
			t.Errorf("%+v: status %q busy %v, want %q %v", c.ev, v.Status, v.Busy, c.status, c.busy)
		}
	}
	var m trayModel
	if v, _ := m.apply(proto.Event{Event: proto.EventState, Name: "Ноут мамы"}, time.Now()); v.Title != "RHelper — Ноут мамы" {
		t.Errorf("title %q", v.Title)
	}
	if v, _ := m.apply(proto.Event{Event: proto.EventState}, time.Now()); v.Title != "RHelper" {
		t.Errorf("title without a name %q", v.Title)
	}
}

func TestTrayToastAfterFiveMinutesIdle(t *testing.T) {
	t0 := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	busy := proto.Event{Event: proto.EventState, Online: true, Busy: true}
	idle := proto.Event{Event: proto.EventState, Online: true}
	var m trayModel
	if _, toast := m.apply(idle, t0); toast {
		t.Fatal("toast while idle")
	}
	if _, toast := m.apply(busy, t0.Add(time.Second)); !toast {
		t.Fatal("no toast on the first call")
	}
	if _, toast := m.apply(busy, t0.Add(2*time.Second)); toast {
		t.Fatal("toast again while still busy")
	}
	m.apply(idle, t0.Add(time.Minute)) // idle from here
	if _, toast := m.apply(busy, t0.Add(5*time.Minute)); toast {
		t.Fatal("toast after only 4 min idle")
	}
	m.apply(idle, t0.Add(6*time.Minute))
	if _, toast := m.apply(busy, t0.Add(11*time.Minute+time.Second)); !toast {
		t.Fatal("no toast after 5 min idle")
	}
	if IdleBeforeToast != 5*time.Minute || ToastText != "ИИ подключился к компьютеру" {
		t.Fatal("constants changed")
	}
}

func TestPauseRequests(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	ev := pauseHourEvent(now)
	if ev.Event != proto.EventPaused || ev.Value == nil || !*ev.Value || ev.Until != now.Add(time.Hour).Unix() {
		t.Fatalf("1 hour: %+v", ev)
	}
	ev = pauseUntilRestartEvent()
	if ev.Value == nil || !*ev.Value || ev.Until != 0 {
		t.Fatalf("until restart: %+v", ev)
	}
	ev = resumeEvent()
	if ev.Value == nil || *ev.Value {
		t.Fatalf("resume: %+v", ev)
	}
}

func TestAdminFromGroups(t *testing.T) {
	const enabled, denyOnly = seGroupEnabled, seGroupUseForDenyOnly
	cases := []struct {
		name string
		gs   []tokenGroup
		want bool
	}{
		{"no groups", nil, false},
		{"users only", []tokenGroup{{Admins: false, Attributes: enabled}}, false},
		{"elevated admin", []tokenGroup{{Admins: true, Attributes: enabled}}, true},
		{"UAC-filtered admin", []tokenGroup{{Admins: true, Attributes: denyOnly}}, true},
		{"admins group present but neither enabled nor deny-only", []tokenGroup{{Admins: true, Attributes: 0}}, false},
	}
	for _, c := range cases {
		if got := adminFromGroups(c.gs); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
