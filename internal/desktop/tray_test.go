package desktop

import (
	"slices"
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
		v := trayView(c.ev)
		if v.Status != c.status || v.Busy != c.busy {
			t.Errorf("%+v: status %q busy %v, want %q %v", c.ev, v.Status, v.Busy, c.status, c.busy)
		}
	}
	if v := trayView(proto.Event{Event: proto.EventState, Name: "Ноут мамы"}); v.Title != "RHelper — Ноут мамы" {
		t.Errorf("title %q", v.Title)
	}
	if v := trayView(proto.Event{Event: proto.EventState}); v.Title != "RHelper" {
		t.Errorf("title without a name %q", v.Title)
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

func TestTrayWindows(t *testing.T) {
	log := "time=x level=INFO msg=\"desktop helper starting\" pid=5900\n" +
		"time=x level=INFO msg=\"tray ready\" hwnd=27526132\r\n" +
		"time=x level=INFO msg=\"tray ready\" hwnd=0\n" +
		"time=x level=INFO msg=\"tray ready\" hwnd=99999999999999999999999\n" +
		"time=x level=INFO msg=\"tray ready\" hwnd=27591668\n"
	if got := trayWindows(log); !slices.Equal(got, []uintptr{27526132, 27591668}) {
		t.Fatalf("trayWindows = %v", got)
	}
}
