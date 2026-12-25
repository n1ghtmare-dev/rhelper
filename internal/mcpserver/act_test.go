package mcpserver_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/relaytest"
)

func TestMCPDo(t *testing.T) {
	env := relaytest.Start(t)
	view := proto.View{X: 10, Y: 20, W: 1280, H: 720, Scale: 1}
	first := []proto.Control{{N: 1, Role: "button", Name: "OK", X: 5, Y: 6}, {N: 2, Role: "field", Name: "Имя", Value: "Олег", State: "focus", X: 7, Y: 8},
		{N: 3, Role: "text", Name: "a", X: 1, Y: 1}, {N: 4, Role: "text", Name: "b", X: 1, Y: 2}, {N: 5, Role: "text", Name: "c", X: 1, Y: 3}}
	second := append(append([]proto.Control{}, first[:2]...), proto.Control{N: 5, Role: "text", Name: "c", X: 1, Y: 3}, proto.Control{N: 9, Role: "button", Name: "Новая", Out: true})
	second[1].Value = "Ира"
	answers := []proto.ActResult{
		{Window: "Окно", App: "a.exe", Windows: []string{"Другое"}, Controls: first, View: view},
		{Window: "Окно", App: "a.exe", Controls: second, View: view, TotalMs: 1234, Steps: []proto.StepResult{{Note: `button "OK"`}, {}}},
		{Window: "Окно", App: "a.exe", Controls: second, View: view, Steps: []proto.StepResult{{}, {Error: "не найдено"}},
			Image: &proto.Picture{Mime: "image/jpeg", B64: base64.StdEncoding.EncodeToString([]byte("jpg")), Width: 1280, Height: 720}},
	}
	var mu sync.Mutex
	var got []proto.ActArgs
	env.Connect(t, "pc", "windows", func(req proto.Request) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		if req.Op != proto.OpAct {
			return nil, errors.New("unexpected " + req.Op)
		}
		var a proto.ActArgs
		if err := json.Unmarshal(req.Args, &a); err != nil {
			return nil, err
		}
		got = append(got, a)
		return answers[len(got)-1], nil
	})
	cs := connect(t, client.New(env.URL, env.Token))
	check := func(res *mcp.CallToolResult, want ...string) string {
		t.Helper()
		out := text(res)
		if res.IsError {
			t.Fatal(out)
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("no %q in\n%s", w, out)
			}
		}
		return out
	}

	check(callTool(t, cs, "rh_look", map[string]any{"device": "pc"}),
		`Окно: "Окно" (a.exe)`, "Другие окна: Другое", "Элементы (5):", `#1 button "OK" @5,6`, `#2 field "Имя" = "Олег" [focus] @7,8`)
	steps := []map[string]any{{"click": "OK"}, {"type": "Ира", "into": "Имя", "clear": true}}
	out := check(callTool(t, cs, "rh_do", map[string]any{"device": "pc", "steps": steps}),
		"Готово: 2 из 2 (1.23s): 1) button \"OK\"", `+ #9 button "Новая"`, `~ #2 field "Имя" = "Ира"`, "− исчезли: #3–4")
	if strings.Contains(out, "#1 button") {
		t.Errorf("unchanged control repeated:\n%s", out)
	}
	res := callTool(t, cs, "rh_click", map[string]any{"device": "pc", "x": 3, "y": 4, "double": true})
	check(res, "СБОЙ на шаге 2", "без изменений", "Снимок 1280×720")
	if img, ok := res.Content[1].(*mcp.ImageContent); !ok || string(img.Data) != "jpg" || img.MIMEType != "image/jpeg" {
		t.Errorf("content %+v", res.Content)
	}

	if got[0].View != nil || got[1].View == nil || *got[1].View != view {
		t.Errorf("views sent: %+v, %+v", got[0].View, got[1].View)
	}
	if s := got[1].Steps; len(s) != 2 || s[1] != (proto.Step{Type: "Ира", Into: "Имя", Clear: true}) {
		t.Errorf("steps %+v", s)
	}
	if s := got[2].Steps; len(s) != 1 || s[0].DoubleClick != "@3,4" {
		t.Errorf("steps %+v", s)
	}
	for _, bad := range []map[string]any{{}, {"click": "a", "keys": "enter"}, {"drag": "a"}, {"click": "a", "clear": true}} {
		if res := callTool(t, cs, "rh_do", map[string]any{"device": "pc", "steps": []any{bad}}); !res.IsError {
			t.Errorf("step %v accepted", bad)
		}
	}
}

// An agent that does not know OpAct is driven the old way.
func TestMCPOldAgent(t *testing.T) {
	env := relaytest.Start(t)
	var mu sync.Mutex
	var ops []string
	env.Connect(t, "pc", "windows", func(req proto.Request) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		ops = append(ops, req.Op)
		if req.Op == proto.OpAct {
			return nil, errors.New(proto.ErrUnknownOp)
		}
		return nil, nil
	})
	cs := connect(t, client.New(env.URL, env.Token))
	for name, args := range map[string]map[string]any{
		"rh_click": {"device": "pc", "x": 1, "y": 2}, "rh_type": {"device": "pc", "text": "a"}, "rh_keys": {"device": "pc", "keys": "enter"},
	} {
		if res := callTool(t, cs, name, args); res.IsError {
			t.Errorf("%s: %s", name, text(res))
		}
	}
	if s := strings.Join(ops, " "); strings.Count(s, "act") != 3 || strings.Count(s, "keyboard") != 2 || strings.Count(s, "mouse") != 1 {
		t.Errorf("ops %s", s)
	}
	if res := callTool(t, cs, "rh_do", map[string]any{"device": "pc", "steps": []any{map[string]any{"click": "OK"}}}); !res.IsError || !strings.Contains(text(res), "rh_update") {
		t.Errorf("rh_do: %s", text(res))
	}
}

func TestMCPExecOnSeveralDevices(t *testing.T) {
	env := relaytest.Start(t)
	for name, os := range map[string]string{"win": "windows", "nix": "linux"} {
		env.Connect(t, name, os, func(req proto.Request) (any, error) {
			var a proto.ExecArgs
			_ = json.Unmarshal(req.Args, &a)
			return proto.ExecResult{Stdout: name + " " + a.Shell}, nil
		})
	}
	cs := connect(t, client.New(env.URL, env.Token))
	out := text(callTool(t, cs, "rh_exec", map[string]any{"devices": []string{"nix", "win", "нет"}, "command": "x"}))
	a, b, c := strings.Index(out, "nix bash"), strings.Index(out, "win powershell"), strings.Index(out, "=== нет ===\nОШИБКА")
	if a < 0 || b < a || c < b {
		t.Fatalf("%d %d %d\n%s", a, b, c, out)
	}
	if res := callTool(t, cs, "rh_exec", map[string]any{"command": "x"}); !res.IsError {
		t.Error("exec without a device accepted")
	}
}
