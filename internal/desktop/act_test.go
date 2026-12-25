package desktop

import (
	"context"
	"errors"
	"fmt"
	"image"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// fakeScreen is an actBackend whose controls change as they are used.
type fakeScreen struct {
	fakeBackend
	elems   []*Elem
	hidden  []*Elem // found only when scrolled-out elements are read
	wins    []window
	did     []string
	onPress func(name string)
	noInput bool
	pointer image.Point
	area    image.Rectangle
	front   image.Rectangle
	watched []image.Rectangle // areas Thumb was asked for
	reads   int
	mu      sync.Mutex // elems
	opened  func()
}

func newFakeScreen(elems ...*Elem) *fakeScreen {
	r := image.Rect(0, 0, 1000, 500)
	return &fakeScreen{fakeBackend: fakeBackend{frame: image.NewRGBA(r)}, elems: elems, area: r,
		wins: []window{{id: 1, Title: "Окно", App: "app.exe", Active: true}}}
}

func el(role, name string, x, y int) *Elem {
	return &Elem{ID: fmt.Sprint(role, name, x, y), Role: role, Name: name, Rect: image.Rect(x, y, x+40, y+20)}
}

func (f *fakeScreen) note(format string, a ...any) { f.did = append(f.did, fmt.Sprintf(format, a...)) }

func (f *fakeScreen) ReadUI(ctx context.Context, hidden bool) (*UI, error) {
	f.reads++
	f.mu.Lock()
	es := append([]*Elem{}, f.elems...)
	f.mu.Unlock()
	if hidden {
		es = append(es, f.hidden...)
	}
	return &UI{Elems: es}, nil
}
func (f *fakeScreen) Press(e *Elem) (string, bool, error) {
	if e.Role != roleButton && e.Role != roleMenu {
		return "", false, nil
	}
	f.note("press %s", e.Name)
	if f.onPress != nil {
		f.onPress(e.Name)
	}
	return "invoke", true, nil
}
func (f *fakeScreen) Focus(e *Elem) error { f.note("focus %s", e.Name); return nil }
func (f *fakeScreen) SetValue(e *Elem, s string) error {
	f.note("set %s=%s", e.Name, s)
	return nil
}
func (f *fakeScreen) Refresh(e *Elem) error {
	for _, x := range append(append([]*Elem{}, f.elems...), f.hidden...) {
		if x == e {
			return nil
		}
	}
	return errors.New("gone")
}
func (f *fakeScreen) Reveal(e *Elem) error { f.note("reveal %s", e.Name); return nil }
func (f *fakeScreen) Area(display int) (image.Rectangle, error) {
	return f.area, nil
}
func (f *fakeScreen) CaptureArea(r image.Rectangle) (*image.RGBA, error) {
	return image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy())), nil
}
func (f *fakeScreen) Thumb(r image.Rectangle) (*thumb, error) {
	f.watched = append(f.watched, r)
	return nil, errors.New("no screen")
}
func (f *fakeScreen) FrontRect() image.Rectangle { return f.front }
func (f *fakeScreen) Windows() []window                       { return f.wins }
func (f *fakeScreen) Activate(w window) error                 { f.note("activate %s", w.Title); return nil }
func (f *fakeScreen) Open(target string) error {
	f.note("open %s", target)
	if f.opened != nil {
		f.opened()
	}
	return nil
}
func (f *fakeScreen) Pointer() (image.Point, bool) { return f.pointer, true }
func (f *fakeScreen) Mouse(action string, x, y, dy int, move bool) error {
	if f.noInput {
		return errNoInput
	}
	if move {
		f.pointer = image.Pt(x, y)
	}
	f.note("%s %d,%d", action, x, y)
	return nil
}
func (f *fakeScreen) Keys(vks []uint16) error {
	if f.noInput {
		return errNoInput
	}
	f.note("keys %v", vks)
	return nil
}
func (f *fakeScreen) Text(s string) error {
	if f.noInput {
		return errNoInput
	}
	f.note("text %s", s)
	return nil
}

func act(t *testing.T, l *Local, a proto.ActArgs) proto.ActResult {
	t.Helper()
	r, err := l.Act(context.Background(), mustJSON(a))
	if err != nil {
		t.Fatal(err)
	}
	return r.(proto.ActResult)
}

func lastError(r proto.ActResult) string {
	if len(r.Steps) == 0 {
		return ""
	}
	return r.Steps[len(r.Steps)-1].Error
}

func TestActBatchWaitsForWhatEarlierStepsBringUp(t *testing.T) {
	f := newFakeScreen(el(roleMenu, "&Файл", 0, 0), el(roleText, "Имя", 0, 40), el(roleField, "Имя", 60, 40))
	f.onPress = func(name string) {
		if strings.HasSuffix(name, "Файл") {
			f.elems = append(f.elems, el(roleButton, "Сохранить…\tCtrl+S", 0, 80))
		}
	}
	r := act(t, NewLocal(f), proto.ActArgs{Steps: []proto.Step{
		{Click: "файл"}, {Click: "Сохранить"}, {Type: "отчёт", Into: "Имя", Clear: true}, {Keys: "ctrl+a delete"}, {DoubleClick: "@10,20"},
	}, View: &proto.View{X: 100, Y: 0, W: 1000, H: 500, Scale: 0.5}})
	if e := lastError(r); e != "" || len(r.Steps) != 5 {
		t.Fatalf("steps %+v", r.Steps)
	}
	want := []string{"press &Файл", "press Сохранить… Ctrl+S", "focus Имя", "keys [17 65]", "keys [46]", "text отчёт",
		"keys [17 65]", "keys [46]", "double 120,40"}
	if !reflect.DeepEqual(f.did, want) {
		t.Fatalf("did\n%q\nwant\n%q", f.did, want)
	}
	if r.Window != "Окно" || len(r.Controls) != 4 {
		t.Fatalf("window %q controls %+v", r.Window, r.Controls)
	}
}

func TestActStopsAtTheFirstFailure(t *testing.T) {
	f := newFakeScreen(el(roleButton, "Да", 0, 0))
	r := act(t, NewLocal(f), proto.ActArgs{Steps: []proto.Step{{Click: "Да"}, {Click: "Нет", TimeoutMs: 50}, {Click: "Да"}}})
	if len(r.Steps) != 2 || !strings.Contains(r.Steps[1].Error, "не найдено") {
		t.Fatalf("steps %+v", r.Steps)
	}
	if len(f.did) != 1 {
		t.Fatalf("did %q", f.did)
	}
	if r.Image == nil {
		t.Fatal("a failure must come with a picture")
	}
}

func TestActNumbers(t *testing.T) {
	ok, off := el(roleButton, "OK", 0, 0), el(roleButton, "Далее", 0, 40)
	off.Disabled = true
	f := newFakeScreen(ok, off)
	l := NewLocal(f)
	r := act(t, l, proto.ActArgs{})
	if len(r.Controls) != 2 || r.Controls[1].State != "disabled" {
		t.Fatalf("controls %+v", r.Controls)
	}
	n := r.Controls[0].N
	f.elems = append([]*Elem{el(roleText, "Новый текст", 0, 80)}, f.elems...)
	r = act(t, l, proto.ActArgs{Steps: []proto.Step{{Click: fmt.Sprintf("#%d", n)}}})
	if e := lastError(r); e != "" || f.did[0] != "press OK" {
		t.Fatalf("%q did %q", e, f.did)
	}
	if r.Controls[1].N != n || r.Controls[1].Name != "OK" {
		t.Fatalf("the number of OK changed: %+v", r.Controls)
	}
	for step, want := range map[string]string{"#999": "нет элемента", fmt.Sprintf("#%d", n+1): "недоступен"} {
		if e := lastError(act(t, l, proto.ActArgs{Steps: []proto.Step{{Click: step}}})); !strings.Contains(e, want) {
			t.Fatalf("%s: %q", step, e)
		}
	}
	f.elems = nil
	if e := lastError(act(t, l, proto.ActArgs{Steps: []proto.Step{{Click: fmt.Sprintf("#%d", n)}}})); !strings.Contains(e, "исчез") {
		t.Fatalf("gone element: %q", e)
	}
}

func TestActRevealsWhatIsScrolledOut(t *testing.T) {
	f := newFakeScreen(el(roleButton, "OK", 0, 0))
	f.hidden = []*Elem{el(roleButton, "Внизу", 0, 900)}
	r := act(t, NewLocal(f), proto.ActArgs{Steps: []proto.Step{{Click: "Внизу"}}})
	if lastError(r) != "" || !reflect.DeepEqual(f.did, []string{"reveal Внизу", "press Внизу"}) {
		t.Fatalf("%q did %q", lastError(r), f.did)
	}
}

func TestActWithoutInputSetsTheValue(t *testing.T) {
	field := el(roleField, "Имя", 0, 0)
	field.Value = "Оле"
	f := newFakeScreen(field)
	f.noInput = true
	l := NewLocal(f)
	r := act(t, l, proto.ActArgs{Steps: []proto.Step{{Type: "г", Into: "Имя"}, {Type: "Ира", Into: "Имя", Clear: true}, {Keys: "enter"}}})
	if want := []string{"focus Имя", "set Имя=Олег", "focus Имя", "set Имя=Ира"}; !reflect.DeepEqual(f.did, want) {
		t.Fatalf("did %q", f.did)
	}
	if lastError(r) != errNoInput.Error() {
		t.Fatalf("keys: %q", lastError(r))
	}
}

func TestActStopsWhenTheUserTakesTheMouse(t *testing.T) {
	f := newFakeScreen(el(roleButton, "Раз", 0, 0), el(roleButton, "Два", 0, 40))
	b := &batch{l: NewLocal(f), be: f, mark: &image.Point{X: 10, Y: 10}}
	f.pointer = image.Pt(300, 10)
	if _, err := b.step(context.Background(), proto.Step{Click: "Раз"}, paceStep); !errors.Is(err, errTookOver) {
		t.Fatalf("err %v", err)
	}
	f.pointer = image.Pt(12, 12)
	if _, err := b.step(context.Background(), proto.Step{Click: "Раз"}, paceStep); err != nil {
		t.Fatal(err)
	}
}

func TestActCancelled(t *testing.T) {
	f := newFakeScreen(el(roleButton, "OK", 0, 0))
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	_, err := NewLocal(f).Act(ctx, mustJSON(proto.ActArgs{Steps: []proto.Step{{WaitFor: "никогда"}, {Click: "OK"}}}))
	if !errors.Is(err, context.Canceled) || time.Since(start) > 3*time.Second || len(f.did) != 0 {
		t.Fatalf("err %v after %s, did %q", err, time.Since(start), f.did)
	}
}

func TestActOpenAndWindow(t *testing.T) {
	f := newFakeScreen(el(roleButton, "OK", 0, 0))
	f.opened = func() { f.wins = append(f.wins, window{id: 2, Title: "Блокнот", App: "notepad.exe"}) }
	r := act(t, NewLocal(f), proto.ActArgs{Steps: []proto.Step{{Open: "notepad"}, {Window: "app"}, {Window: "нет такого", TimeoutMs: 10}}})
	if want := []string{"open notepad", "activate Блокнот"}; !reflect.DeepEqual(f.did, want) {
		t.Fatalf("did %q", f.did)
	}
	if !strings.Contains(r.Steps[0].Note, "Блокнот") || !strings.Contains(lastError(r), "Блокнот") {
		t.Fatalf("steps %+v", r.Steps)
	}
}

// A browser in front opens a site in a new tab of the same window.
func TestActOpenInANewTab(t *testing.T) {
	open := func(f *fakeScreen, target string) (string, time.Duration) {
		start := time.Now()
		r := act(t, NewLocal(f), proto.ActArgs{Steps: []proto.Step{{Open: target}}, Image: proto.ImageNever})
		return r.Steps[0].Note, time.Since(start)
	}
	f := newFakeScreen()
	f.wins[0].App = "chrome.exe"
	f.opened = func() { f.wins[0].Title = "Ozon - Google Chrome" }
	if note, d := open(f, "https://ozon.ru"); !strings.Contains(note, "Ozon") || d > time.Second {
		t.Errorf("new tab: %q after %s", note, d)
	}
	f.opened = nil
	if note, d := open(f, "https://ozon.ru"); !strings.Contains(note, "Ozon") || d > 4*time.Second {
		t.Errorf("same site: %q after %s", note, d)
	}
	if note, d := open(f, "chrome"); !strings.Contains(note, "Ozon") || d > 3*time.Second {
		t.Errorf("program in front: %q after %s", note, d)
	}
	// A title that changes by itself in another program is not the site.
	g := newFakeScreen()
	g.opened = func() { g.wins[0].Title = "Чат (5)" }
	if note, _ := open(g, "https://ozon.ru"); !strings.Contains(note, "не появилось") {
		t.Errorf("%q", note)
	}
}

func TestActView(t *testing.T) {
	f := newFakeScreen(el(roleButton, "OK", 0, 0))
	l := NewLocal(f)
	old := proto.View{X: -1000, Y: 0, W: 2000, H: 500, Scale: 0.8}
	if r := act(t, l, proto.ActArgs{View: &old}); r.View != old {
		t.Fatalf("the view changed: %+v", r.View)
	}
	if r := act(t, l, proto.ActArgs{View: &old, Image: proto.ImageAlways}); r.View != old || r.Image.Width != 1600 || r.Image.Mime != mimeJPEG {
		t.Fatalf("view %+v image %d", r.View, r.Image.Width)
	}
	// The active window is on a monitor the picture does not show.
	f.area = image.Rect(5000, 0, 6000, 500)
	r := act(t, l, proto.ActArgs{View: &old})
	if r.View.X != 5000 || r.Image == nil {
		t.Fatalf("view %+v image %v", r.View, r.Image != nil)
	}
	z := act(t, l, proto.ActArgs{View: &r.View, NoUI: true, Zoom: &proto.Area{X: 100, Y: 100, W: 200, H: 100}})
	if z.View != r.View || z.Image == nil || z.Image.Width != 200 {
		t.Fatalf("zoom %+v", z)
	}
}

// Other windows (a video, a chat being written) must not hold up the steps.
func TestActWatchesOnlyTheActiveWindow(t *testing.T) {
	f := newFakeScreen(el(roleButton, "OK", 10, 10))
	f.front = image.Rect(100, 100, 300, 200)
	act(t, NewLocal(f), proto.ActArgs{Steps: []proto.Step{{Click: "OK"}}, Image: proto.ImageNever})
	for _, r := range f.watched {
		if r != f.front {
			t.Fatalf("watched %v, want the active window %v", r, f.front)
		}
	}
	f.front, f.watched = image.Rectangle{}, nil // no active window
	act(t, NewLocal(f), proto.ActArgs{Steps: []proto.Step{{Click: "OK"}}, Image: proto.ImageNever})
	if len(f.watched) == 0 || f.watched[0] != f.area {
		t.Fatalf("watched %v, want the monitor %v", f.watched, f.area)
	}
}

func TestActWaitForGivesUpOnAStillWindow(t *testing.T) {
	defer func(d time.Duration) { stillFor = d }(stillFor)
	stillFor = 250 * time.Millisecond
	f := newFakeScreen(el(roleButton, "OK", 10, 10))
	l := NewLocal(f)
	wait := func(ms int) (string, time.Duration) {
		start := time.Now()
		e := lastError(act(t, l, proto.ActArgs{Steps: []proto.Step{{WaitFor: "Готово", TimeoutMs: ms}}, Image: proto.ImageNever}))
		return e, time.Since(start)
	}
	if e, d := wait(0); !strings.Contains(e, "не меняется") || d > 3*time.Second {
		t.Fatalf("%q after %s", e, d)
	}
	// Whoever names a time gets it.
	if e, d := wait(700); strings.Contains(e, "не меняется") || d < 700*time.Millisecond {
		t.Fatalf("%q after %s", e, d)
	}
}

func TestActWaitsForABrowserToShowItsPage(t *testing.T) {
	defer func(d time.Duration) { stillFor = d }(stillFor)
	stillFor = 100 * time.Millisecond
	f := newFakeScreen(el(roleTab, "Почта", 10, 0))
	f.wins[0].App = "chrome.exe"
	page := &Elem{ID: "doc", Role: roleDoc, Name: "Страница", Rect: image.Rect(0, 40, 900, 400)}
	go func() {
		time.Sleep(700 * time.Millisecond)
		f.mu.Lock()
		f.elems = append(f.elems, page, el(roleButton, "Каталог", 10, 50))
		f.mu.Unlock()
	}()
	r := act(t, NewLocal(f), proto.ActArgs{Steps: []proto.Step{{WaitFor: "Каталог"}}, Image: proto.ImageNever})
	if e := lastError(r); e != "" {
		t.Fatal(e)
	}
	for _, c := range r.Controls {
		if c.Frame != (c.Name == "Почта") {
			t.Errorf("%+v", c)
		}
	}
}

func TestActCheckWindow(t *testing.T) {
	f := newFakeScreen(el(roleField, "Сообщение", 10, 10), el(roleItem, "Иван, привет", 10, 40))
	f.wins[0].Title = "\u200eПётр – (5)"
	l := NewLocal(f)
	send := func(who string) string {
		return lastError(act(t, l, proto.ActArgs{Steps: []proto.Step{{CheckWindow: who, TimeoutMs: 20}, {Keys: "enter"}}, Image: proto.ImageNever}))
	}
	if e := send("петр"); e != "" {
		t.Fatal(e)
	}
	if e := send("APP.exe"); e != "" {
		t.Fatal(e)
	}
	f.wins[0].Title = "Пётр app2.exe"
	if e := send("app2.exe"); e == "" {
		t.Fatal("a title passed for a program")
	}
	n := len(f.did)
	// The name is on the screen, but not in the title: that is not enough.
	if e := send("Иван"); !strings.Contains(e, "Пётр") {
		t.Fatalf("wrong window: %q", e)
	}
	if len(f.did) != n {
		t.Fatalf("went on in the wrong window: %v", f.did[n:])
	}
}

func TestUsefulDropsCellsOfOneItem(t *testing.T) {
	item := el(roleItem, "Seen Me Привет Sent at 10:58", 0, 0)
	cell := func(name string) *Elem { return &Elem{Role: roleRow, Name: name, Rect: item.Rect} }
	table := el(roleRow, "Иванов", 0, 40)
	got := useful([]*Elem{item, cell("Sender"), cell("Message"), cell("Time"), table, el(roleRow, "Петров", 0, 60)})
	if len(got) != 3 || got[0] != item || got[1] != table {
		t.Fatalf("%v", got)
	}
}

func TestLabelOfNamelessControl(t *testing.T) {
	for id, want := range map[string]string{
		"class Core::Sandbox.class MainWindow.class Ui::RoundButton": "Ui::RoundButton",
		"QApplication.MainWindow.centralwidget.okButton":             "okButton",
		"num1Button": "num1Button",
		"file.ext":   "file.ext",
	} {
		if got := (&Elem{AutoID: id}).label(); got != want {
			t.Errorf("%q: %q, want %q", id, got, want)
		}
	}
}

func TestFind(t *testing.T) {
	inRow, row := el(roleLink, "Отчёт", 5, 105), el(roleItem, "Отчёт", 0, 100)
	row.Rect = image.Rect(0, 100, 400, 130)
	elems := []*Elem{el(roleText, "Имя:", 0, 0), el(roleField, "Имя", 60, 0), el(roleButton, "Сохранить", 0, 40), el(roleButton, "Сохранить как…", 0, 60),
		row, inRow, el(roleButton, "Дубль", 0, 200), el(roleButton, "Дубль", 100, 200), el(roleButton, "+", 0, 300)}
	for _, c := range []struct {
		name string
		why  purpose
		want *Elem
	}{
		{"сохранить", toPress, elems[2]}, {"Сохранить как", toPress, elems[3]}, {"сохранить к", toPress, elems[3]},
		{"Имя", toType, elems[1]}, {"отчет", toPress, inRow}, {"+", toPress, elems[8]}, {"Дубль", toSee, elems[6]},
	} {
		if e, err := find(elems, c.name, c.why); err != nil || e != c.want {
			t.Errorf("find(%q) = %v, %v", c.name, e, err)
		}
	}
	var amb *ambiguousError
	if _, err := find(elems, "Дубль", toPress); !errors.As(err, &amb) || len(amb.hits) != 2 {
		t.Errorf("Дубль: %v", err)
	}
	if _, err := find(elems, "Удалить", toPress); !errors.Is(err, errNotFound) {
		t.Errorf("Удалить: %v", err)
	}
}

func TestPasswordIsNeverShown(t *testing.T) {
	p := el(roleField, "Пароль", 0, 0)
	p.Password, p.Value = true, "hunter2"
	r := act(t, NewLocal(newFakeScreen(p)), proto.ActArgs{})
	if s := string(mustJSON(r)); strings.Contains(s, "hunter2") || !strings.Contains(s, "password") {
		t.Fatal(s)
	}
	if _, err := find([]*Elem{p}, "hunter2", toSee); err == nil {
		t.Fatal("found by the password")
	}
}

func TestUsefulDropsRepeatedTexts(t *testing.T) {
	b, inner := el(roleButton, "Сохранить", 0, 0), el(roleText, "Сохранить", 5, 5)
	other := el(roleText, "Сохранить", 500, 5)
	got := useful([]*Elem{b, inner, other, el(roleButton, "", 0, 50), el(roleField, "", 0, 80)})
	if len(got) != 3 || got[1] != other || got[2].Role != roleField {
		t.Fatalf("%v", got)
	}
}

func TestMotion(t *testing.T) {
	shot := func(f func(p []byte)) *thumb {
		th := &thumb{w: 100, h: 50, pix: make([]byte, 5000)}
		if f != nil {
			f(th.pix)
		}
		return th
	}
	block := func(v byte) func([]byte) {
		return func(p []byte) {
			for y := range 6 {
				for x := range 6 {
					p[y*100+x] = v
				}
			}
		}
	}
	var m motion
	if m.see(shot(nil)) || m.see(shot(nil)) {
		t.Fatal("nothing changed")
	}
	if !m.see(shot(block(200))) || m.see(shot(block(200))) || m.see(shot(block(210))) {
		t.Fatal("one change, then only a slight one")
	}
	// A video stops counting, a change elsewhere does not.
	n := 0
	for i := range 20 {
		if m.see(shot(block(byte(100 * (i % 2))))) {
			n++
		}
	}
	if n >= restless {
		t.Fatalf("restless tile counted %d times", n)
	}
	if !m.see(shot(func(p []byte) {
		block(100)(p)
		for i := range 8 {
			p[3000+50+i] = 255
		}
	})) {
		t.Fatal("a change outside the video was missed")
	}
}

func TestSettleWaitsForQuiet(t *testing.T) {
	start := time.Now()
	look := func() (*thumb, error) {
		th := &thumb{w: 40, h: 20, pix: make([]byte, 800)}
		if d := time.Since(start); d > 50*time.Millisecond {
			for i := range min(int(d/(25*time.Millisecond)), 8) * 100 {
				th.pix[i] = 255 // a page being drawn until 200 ms
			}
		}
		return th, nil
	}
	var m motion
	first, _ := look()
	m.see(first)
	settle(context.Background(), &m, look, pace{react: 150 * time.Millisecond, quiet: 100 * time.Millisecond, longest: 5 * time.Second})
	if d := time.Since(start); d < 250*time.Millisecond || d > 3*time.Second {
		t.Fatalf("settled after %s", d)
	}
}

func TestHubCancelsTheHelper(t *testing.T) {
	stopped := make(chan struct{})
	h := &Helper{Handle: func(ctx context.Context, req proto.Request) proto.Response {
		<-ctx.Done()
		close(stopped)
		return proto.Response{Error: "stopped"}
	}}
	hub := &Hub{}
	a, b := net.Pipe()
	go hub.serveConn(a)
	go h.Serve(context.Background(), b)
	defer b.Close()
	for !hub.Connected() {
		time.Sleep(5 * time.Millisecond)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	if _, err := hub.Call(ctx, proto.OpAct, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the helper went on after the call was cancelled")
	}
}
