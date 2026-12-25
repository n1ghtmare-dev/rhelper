package desktop

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestAutomationClient creates the UI Automation client with its conditions
// and cache request. It touches no window. On x86 a VARIANT is passed by
// value, unlike on 64-bit Windows, and a mistake there shows up here.
func TestAutomationClient(t *testing.T) {
	a, err := uiAutomation()
	if err != nil {
		t.Fatal(err)
	}
	if a.uia == nil || a.any == nil || a.visible == nil || a.cache == nil {
		t.Fatalf("incomplete client: %+v", a)
	}
}

func TestReadTimesPicksTheQuickerWay(t *testing.T) {
	const w windows.HWND = 0 // no such window: not Qt
	var r readTimes
	step := func(want bool, what string) {
		t.Helper()
		if got := r.walk(w); got != want {
			t.Fatalf("%s: walk = %v", what, got)
		}
	}
	step(false, "unknown window")
	r.note(w, false, true, 100*time.Millisecond)
	step(false, "quick enough")
	r.note(w, false, true, time.Second)
	step(true, "slow, the other way not tried")
	r.note(w, true, true, 200*time.Millisecond)
	step(true, "walk is quicker")
	r.note(w, true, false, time.Second)
	step(false, "walk gave up")
}
