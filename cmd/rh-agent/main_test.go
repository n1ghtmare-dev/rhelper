package main

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

func TestApplyPauseFromTray(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := agent.Config{RelayURL: "https://r.example", DeviceID: "d", Secret: "s"}
	if err := agent.SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	dev := newDevice(path, cfg)
	changes := make(chan struct{}, 16)
	dev.onChange(func() { changes <- struct{}{} })
	now := time.Now()
	on, off := true, false

	if err := dev.applyPause(proto.Event{Event: proto.EventPaused, Value: &on, Until: now.Add(time.Hour).Unix()}, now); err != nil {
		t.Fatal(err)
	}
	if ev := dev.snapshot(now); !ev.Paused || ev.Event != proto.EventState {
		t.Fatalf("after 1 hour pause: %+v", ev)
	}
	if c, _ := agent.LoadConfig(path); !c.Paused {
		t.Fatal("1 hour pause not saved")
	}
	if err := dev.applyPause(proto.Event{Event: proto.EventPaused, Value: &off}, now); err != nil || dev.snapshot(now).Paused {
		t.Fatalf("resume: %v", err)
	}
	if err := dev.applyPause(proto.Event{Event: proto.EventPaused, Value: &on}, now); err != nil || !dev.snapshot(now).Paused {
		t.Fatalf("until restart: %v", err)
	}
	if c, _ := agent.LoadConfig(path); c.Paused {
		t.Fatal("pause until restart was saved")
	}
	for _, bad := range []proto.Event{
		{Event: proto.EventPaused},
		{Event: proto.EventPaused, Value: &on, Until: now.Add(-time.Minute).Unix()},
		{Event: proto.EventPaused, Value: &on, Until: now.Add(48 * time.Hour).Unix()},
	} {
		if err := dev.applyPause(bad, now); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	select {
	case <-changes:
	default:
		t.Fatal("no change notification")
	}

	dev.setOnline(true)
	dev.setName("ноут")
	if ev := dev.snapshot(now); !ev.Online || ev.Name != "ноут" {
		t.Fatalf("snapshot: %+v", ev)
	}
}
