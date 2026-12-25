package mcpserver

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

func TestTidy(t *testing.T) {
	table := "\r\n\r\nStatus   Name               DisplayName                           \r\n------   ----               -----------                           \r\nRunning  Appinfo            Сведения о приложении                 \r\n\r\n\r\n"
	if got, want := tidy(table), "Status  Name  DisplayName\n------  ----  -----------\nRunning  Appinfo  Сведения о приложении"; got != want {
		t.Errorf("table:\n%q\n%q", got, want)
	}
	file := "def f():\n        x = 1     # выровнено\n\n\n    y = 2"
	if got := tidy(file + "   \n"); got != file {
		t.Errorf("a file has changed: %q", got)
	}
}

func TestPlainErrors(t *testing.T) {
	in := "до\n#< CLIXML\r\n<Objs Version=\"1.1.0.1\" xmlns=\"http://schemas.microsoft.com/powershell/2004/04\"><Obj S=\"progress\" RefId=\"0\"><MS><PR N=\"Record\"><AV>Подготовка</AV></PR></MS></Obj><S S=\"Error\">нет файла &lt;a&gt;_x000D__x000A_</S></Objs>"
	if got := tidy(plainErrors(in)); got != "до\nнет файла <a>" {
		t.Errorf("%q", got)
	}
	if got := plainErrors("#< CLIXML\n<Objs broken"); got != "#< CLIXML\n<Objs broken" {
		t.Errorf("%q", got)
	}
}

func TestShorten(t *testing.T) {
	if got := shorten("коротко", 7); got != "коротко" {
		t.Errorf("%q", got)
	}
	var b strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&b, "строка %d\n", i)
	}
	got := shorten(b.String(), 3000)
	if n := len([]rune(got)); n > 3200 || !strings.HasPrefix(got, "строка 0\n") || !strings.HasSuffix(got, "строка 4999\n") || !strings.Contains(got, "вырезано") {
		t.Errorf("%d characters: %.60q … %q", n, got, got[len(got)-40:])
	}
}

func TestPickControls(t *testing.T) {
	var cs []proto.Control
	add := func(role, name, state string) {
		cs = append(cs, proto.Control{N: len(cs) + 1, Role: role, Name: name, State: state})
	}
	for i := range 100 {
		add("button", fmt.Sprint("b", i), "")
	}
	for i := range 100 {
		add("text", fmt.Sprint("t", i), "")
	}
	add("item", "результат", "")
	add("button", "OK", "focus")
	add("field", "Имя", "")
	got := pickControls(cs, 40)
	if len(got) != 40 {
		t.Fatalf("%d controls", len(got))
	}
	seen, last := map[string]bool{}, 0
	for _, c := range got {
		if c.N <= last {
			t.Fatal("order changed")
		}
		last = c.N
		seen[c.Name] = true
	}
	for _, n := range []string{"результат", "OK", "Имя", "b0", "t0"} {
		if !seen[n] {
			t.Errorf("%q is left out", n)
		}
	}
	if got := pickControls(cs[:3], 40); len(got) != 3 {
		t.Errorf("short list cut to %d", len(got))
	}
}

func TestBrowserFrameIsLeftOut(t *testing.T) {
	r := proto.ActResult{Controls: []proto.Control{
		{N: 1, Role: "button", Name: "Каталог"}, {N: 2, Role: "tab", Name: "Почта", Frame: true},
		{N: 3, Role: "field", Name: "Адресная строка", Value: "ozon.ru", Frame: true}}}
	var b strings.Builder
	was := writeControls(&b, r, nil, false, false)
	if s := b.String(); strings.Contains(s, "Почта") || !strings.Contains(s, "ozon.ru") || !strings.Contains(s, "1 вкладок") {
		t.Errorf("%s", s)
	}
	// Scrolling moves everything; that is not a change worth telling.
	for i := range r.Controls {
		r.Controls[i].Y += 100
	}
	b.Reset()
	writeControls(&b, r, was, false, false)
	if s := b.String(); !strings.Contains(s, "без изменений") {
		t.Errorf("%s", s)
	}
	b.Reset()
	writeControls(&b, r, was, true, true)
	if s := b.String(); !strings.Contains(s, "Почта") || !strings.Contains(s, "@0,100") {
		t.Errorf("all: %s", s)
	}
}

func TestDeviceList(t *testing.T) {
	seen := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local)
	got := deviceList([]client.Device{
		{ID: "1", Name: "Касса", OS: "windows", Version: "v0.4.0", Online: true}, {ID: "2", Name: "ПК", OS: "windows", Version: "0.4.0", Online: true},
		{ID: "3", Name: "Мак", OS: "darwin", Version: "0.4.0", Online: true, Paused: true},
		{ID: "4", Name: "дубль", OS: "linux", LastSeen: &seen}, {ID: "5", Name: "Дубль"},
	})
	want := "онлайн (windows, агент 0.4.0): Касса; ПК\nонлайн (darwin, агент 0.4.0, НА ПАУЗЕ (пользователь приостановил управление)): Мак\n" +
		"офлайн:\n- дубль (id 4): с 24.12.2026 10:00, linux\n- Дубль (id 5): ещё не подключалось"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
