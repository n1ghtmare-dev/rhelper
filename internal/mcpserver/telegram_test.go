package mcpserver_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/relaytest"
)

// fakeTelegram answers OpAct the way Telegram Desktop looked in a real run.
type fakeTelegram struct {
	mu      sync.Mutex
	title   string
	results []proto.Control
	opens   string // title after a click on a result
	draft   string
	stuck   bool // enter does not send
	redraw  int  // times the message field is replaced after it was read
	slow    int  // times the window does not come to the front
	auto    bool // the caret is in the field as soon as the chat is open
	caret   bool
	sent    []string
	typed   string
	keys    []string
}

func item(n, y int, name string) proto.Control {
	return proto.Control{N: n, Role: "item", Name: name, X: 226, Y: y}
}

func (f *fakeTelegram) handle(req proto.Request) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var a proto.ActArgs
	if err := json.Unmarshal(req.Args, &a); err != nil {
		return nil, err
	}
	r := proto.ActResult{App: "Telegram.exe"}
	searched := false
	for _, s := range a.Steps {
		sr := proto.StepResult{}
		switch {
		case s.Into == "#1":
			searched = true
		case s.Click == "#2":
			if f.redraw--; f.redraw >= 0 {
				sr.Error = "элемент #2 исчез"
			} else {
				f.caret = true
			}
		case s.Click != "":
			f.caret = f.auto
			f.title = f.opens
		case s.Type != "" && !f.caret:
			sr.Error = "typed without a caret"
		case s.Type != "":
			f.typed += s.Type
		case s.CheckWindow == "telegram.exe":
			if f.slow--; f.slow >= 0 {
				sr.Error = "активно окно Chrome"
			}
		case s.CheckWindow != "" && !strings.Contains(strings.ToLower(f.title), strings.ToLower(s.CheckWindow)):
			sr.Error = "активно окно " + f.title
		case s.Keys == "ctrl+0":
			f.title = "\u200eSaved Messages – (102)"
		case s.Keys == "shift+enter":
			f.typed += "\n"
		case s.Keys == "enter" && !f.stuck:
			f.sent, f.typed = append(f.sent, f.typed), ""
		}
		if s.Keys != "" {
			f.keys = append(f.keys, s.Keys)
		}
		if r.Steps = append(r.Steps, sr); sr.Error != "" {
			break
		}
	}
	r.Window = f.title
	if a.NoUI {
		return r, nil
	}
	r.Controls = []proto.Control{{N: 1, Role: "field", Name: "Search", X: 226, Y: 126}, {N: 2, Role: "field", Name: "Write a message...", Value: f.draft + f.typed, X: 446, Y: 552}}
	if searched {
		r.Controls = append(r.Controls, f.results...)
	}
	if f.caret {
		r.Controls[1].State = "focus"
	}
	for i, s := range f.sent {
		r.Controls = append(r.Controls, proto.Control{N: 100 + i, Role: "item", Name: "Not seen Me " + strings.Join(strings.Fields(s), " ") + " Sent at 10:58", X: 457, Y: 500})
	}
	return r, nil
}

func TestMCPTelegram(t *testing.T) {
	const petr = "Пётр Петров"
	found := []proto.Control{item(10, 172, petr+", 2 photos, Seen, at 10:29"),
		item(11, 217, "Channel, Анна Петрова"), item(12, 248, "Иван Петров"), item(13, 279, "Мария, Premium"),
		item(14, 324, petr+", Отчёт.docx, Received, 11.11.2026 at 17:05"), item(15, 355, petr+", Seen, привет, 07.07.2026 at 18:50"),
		{N: 16, Role: "item", Name: petr + ", x, y, z", X: 457, Y: 180}}
	twins := []proto.Control{item(10, 172, "Дима А, привет, Seen, at 10:29"), item(11, 203, "Дима Б, пока, Seen, at 10:20")}
	open := "(2) \u200e" + petr + " – (101)"
	cases := []struct {
		name, to, text string
		f              *fakeTelegram
		sent, want     string // want: part of the error
	}{
		{"full name", petr, "Привет", &fakeTelegram{results: found, opens: open}, "Привет", ""},
		{"part of the name", "петров", "Привет", &fakeTelegram{results: found, opens: open}, "Привет", ""},
		{"saved", "Избранное", "раз\nдва", &fakeTelegram{title: "Другой чат"}, "раз\nдва", ""},
		{"several", "Дима", "x", &fakeTelegram{results: twins}, "", "Дима А; Дима Б"},
		{"one of several", "дима б", "x", &fakeTelegram{results: twins, opens: "Дима Б"}, "x", ""},
		{"a stranger from the global search", "Иван Петров", "x", &fakeTelegram{results: found[1:4]}, "", "среди чатов нет"},
		{"wrong chat opened", petr, "x", &fakeTelegram{results: found, opens: "Рабочий чат – (1)"}, "", "ничего не отправлено"},
		{"similar chat opened", "Дима", "x", &fakeTelegram{results: twins[:1], opens: "Дима Аист"}, "", "ничего не отправлено"},
		{"draft", petr, "x", &fakeTelegram{results: found, opens: open, draft: "недописал"}, "", "черновик"},
		{"caret already there", petr, "Привет", &fakeTelegram{results: found, opens: open, auto: true, redraw: 99}, "Привет", ""},
		{"field redrawn", petr, "Привет", &fakeTelegram{results: found, opens: open, redraw: 1}, "Привет", ""},
		{"slow window", "Избранное", "x", &fakeTelegram{slow: 1}, "x", ""},
		{"another window in front", "Избранное", "x", &fakeTelegram{slow: 9}, "", "ничего не отправлено"},
		{"not sent", petr, "x", &fakeTelegram{results: found, opens: open, stuck: true}, "", "не подтверждено"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := relaytest.Start(t)
			f := c.f
			env.Connect(t, "pc", "windows", f.handle)
			cs := connect(t, client.New(env.URL, env.Token))
			res := callTool(t, cs, "rh_telegram", map[string]any{"device": "pc", "to": c.to, "text": c.text})
			out := text(res)
			if res.IsError != (c.want != "") || !strings.Contains(out, c.want) {
				t.Fatalf("error %v: %s", res.IsError, out)
			}
			if got := strings.Join(f.sent, "|"); got != c.sent {
				t.Fatalf("sent %q, want %q", got, c.sent)
			}
			if c.want != "" && c.want != "не подтверждено" && strings.Contains(strings.Join(f.keys, " "), "enter") {
				t.Fatalf("enter pressed: %v", f.keys)
			}
			if strings.Contains(out, "Согласие") {
				t.Errorf("other chats are told to the model: %s", out)
			}
		})
	}
}
