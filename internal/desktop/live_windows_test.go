package desktop

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// TestLiveDesktop drives a real window (testdata/form.cs). It takes over the
// mouse and the keyboard, so it runs only if asked to:
//
//	RH_LIVE_DESKTOP=1 go test ./internal/desktop -run Live -v
//
// In a session without a screen (closed or minimised RDP) it checks what
// must work there too: everything that does not need the mouse or the keyboard.
func TestLiveDesktop(t *testing.T) {
	if os.Getenv("RH_LIVE_DESKTOP") == "" {
		t.Skip("set RH_LIVE_DESKTOP=1 to let the test use the mouse and the keyboard")
	}
	win, err := windows.GetWindowsDirectory()
	if err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(t.TempDir(), "rh-test-form.exe")
	out, err := exec.Command(filepath.Join(win, `Microsoft.NET\Framework64\v4.0.30319\csc.exe`), "-nologo", "-target:winexe", "-out:"+exe, `testdata\form.cs`).CombinedOutput()
	if err != nil {
		t.Fatalf("csc: %v\n%s", err, out)
	}
	form := exec.Command(exe)
	if err := form.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		form.Process.Kill()
		form.Wait()
	}()

	setDPIAware()
	raisePriority()
	l := NewLocal(winBackend{})
	do := func(steps ...proto.Step) proto.ActResult {
		t.Helper()
		for i := range steps {
			if steps[i].TimeoutMs == 0 && steps[i].WaitMs == 0 {
				steps[i].TimeoutMs = 20_000 // machines that build are busy
			}
		}
		r := act(t, l, proto.ActArgs{Steps: steps, Image: proto.ImageNever})
		t.Logf("%d ms, %d controls, steps %+v", r.TotalMs, len(r.Controls), r.Steps)
		return r
	}
	ok := func(r proto.ActResult) proto.ActResult {
		t.Helper()
		if e := lastError(r); e != "" {
			t.Fatal(e)
		}
		return r
	}
	get := func(r proto.ActResult, role, name string) proto.Control {
		t.Helper()
		for _, c := range r.Controls {
			if c.Role == role && c.Name == name {
				return c
			}
		}
		t.Fatalf("no %s %q in %+v", role, name, r.Controls)
		return proto.Control{}
	}

	r := ok(do(proto.Step{Window: "RHelper test form"}, proto.Step{WaitFor: "Согласен"}))
	if c := get(r, roleField, "Пароль"); c.Value != "" || !strings.Contains(c.State, "password") {
		t.Errorf("password field: %+v", c)
	}
	if c := get(r, roleButton, "Выключена"); !strings.Contains(c.State, "disabled") {
		t.Errorf("disabled button: %+v", c)
	}

	// The third button appears a second after the second one is pressed.
	r = ok(do(proto.Step{Type: "Олег Ivanov 1", Into: "Имя"}, proto.Step{Click: "Согласен"}, proto.Step{Click: "Показать через секунду"},
		proto.Step{Click: "Готово позже"}, proto.Step{WaitFor: "позже, имя=Олег Ivanov 1"}))
	if c := get(r, roleField, "Имя"); c.Value != "Олег Ivanov 1" {
		t.Errorf("name: %+v", c)
	}
	if c := get(r, roleCheck, "Согласен"); !strings.Contains(c.State, "on") {
		t.Errorf("checkbox: %+v", c)
	}
	// A modal dialog keeps the button that opened it busy.
	ok(do(proto.Step{Click: "Диалог"}, proto.Step{Click: "Закрыть вопрос"}, proto.Step{WaitFor: "диалог закрыт, всего 1"}))
	r = ok(do(proto.Step{Click: "Файл"}, proto.Step{Click: "Очистить имя"}, proto.Step{WaitFor: "имя очищено"}))
	if c := get(r, roleField, "Имя"); c.Value != "" {
		t.Errorf("name after the menu: %+v", c)
	}
	if e := lastError(do(proto.Step{Click: "Дубль"})); !strings.Contains(e, "несколько") {
		t.Errorf("ambiguous name: %q", e)
	}

	r = do(proto.Step{RightClick: "Мышь"})
	if lastError(r) == errNoInput.Error() {
		t.Log("no input in this session: the mouse and the keyboard are not checked")
		return
	}
	ok(r)
	ok(do(proto.Step{WaitFor: "мышь Right"}, proto.Step{Type: "abc", Into: "Имя"}, proto.Step{Keys: "ctrl+a delete"},
		proto.Step{Type: "Ёлка"}, proto.Step{WaitFor: "Ёлка"}, proto.Step{Keys: "ctrl+l"}, proto.Step{WaitFor: "имя очищено"}))
	start := time.Now()
	if _, err := (winBackend{}).Thumb(windowRect(frontWindow())); err != nil {
		t.Errorf("thumb: %v", err)
	}
	t.Logf("one look at the screen: %s", time.Since(start))
}
