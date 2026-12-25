package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// actBackend is what proto.OpAct needs from the platform besides Backend.
type actBackend interface {
	Backend
	uiReader
	// Area is the place of a monitor (proto.DisplayAll, proto.DisplayActive
	// or its number) on the virtual screen.
	Area(display int) (image.Rectangle, error)
	// FrontRect is the place of the active window, empty if there is none.
	FrontRect() image.Rectangle
	// CaptureArea grabs a rectangle of the virtual screen.
	CaptureArea(r image.Rectangle) (*image.RGBA, error)
	// Thumb takes a small grey copy of r.
	Thumb(r image.Rectangle) (*thumb, error)
	// Windows lists the application windows front to back; the active one,
	// if any, has Active set.
	Windows() []window
	// Activate brings a window to the front.
	Activate(w window) error
	// Open starts an application or opens a file or URL as the logged-on user.
	Open(target string) error
	// Pointer is where the mouse pointer is.
	Pointer() (image.Point, bool)
}

// window is a top-level application window.
type window struct {
	id     uintptr
	Title  string
	App    string // executable name
	Active bool
}

// Timeouts of steps that wait for something longer than a click does.
const (
	openTimeout     = 8 * time.Second
	waitForTimeout  = 15 * time.Second
	waitGoneTimeout = 30 * time.Second
	uiPoll          = 100 * time.Millisecond
	// tookOver: the pointer moved this far (px) on its own between two steps:
	// the user is using the mouse.
	tookOver = 40
)

// errNoInput: the session takes no mouse and keyboard input now.
var errNoInput = errors.New("мышь и клавиатура сейчас не доходят до этого сеанса (окно RDP свёрнуто или закрыто); работают нажатия кнопок и меню по имени или номеру и ввод в поле через into")

var errTookOver = errors.New("пользователь двигает мышь — остальные шаги не выполнены, чтобы не мешать")

// batch is one proto.OpAct call in progress.
type batch struct {
	l    *Local
	be   actBackend
	view *proto.View
	mv   motion
	mark *image.Point // where the pointer was left
}

// Act is the proto.OpAct handler.
func (l *Local) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	be, ok := l.be.(actBackend)
	if !ok {
		return nil, errors.New(proto.ErrUnknownOp)
	}
	var a proto.ActArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if err := proto.ValidateSteps(a.Steps); err != nil {
		return nil, err
	}
	l.opMu.Lock()
	defer l.opMu.Unlock()
	start := time.Now()
	// The final look gets what is left of the service's 60 s.
	sctx, cancel := context.WithTimeout(ctx, proto.ActBudgetMs*time.Millisecond)
	defer cancel()

	b := &batch{l: l, be: be, view: a.View}
	if b.view == nil {
		if m, ok := l.LastMapper(); ok {
			b.view = &proto.View{X: m.OriginX, Y: m.OriginY, W: m.Width, H: m.Height, Scale: m.Scale}
		}
	}
	var res proto.ActResult
	failed := false
	for i, s := range a.Steps {
		t0 := time.Now()
		p := paceStep
		if i == len(a.Steps)-1 {
			p = paceEnd
		} else if a.Steps[i+1].CheckWindow != "" {
			p = pace{} // that step waits for just what it needs
		}
		note, err := b.step(sctx, s, p)
		r := proto.StepResult{Note: note, Ms: time.Since(t0).Milliseconds()}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err() // paused or abandoned: nobody waits for the screen
			}
			if sctx.Err() != nil {
				err = fmt.Errorf("пакет не уложился в %d с: %w", proto.ActBudgetMs/1000, err)
			}
			r.Error, failed = err.Error(), true
		}
		res.Steps = append(res.Steps, r)
		if failed {
			break
		}
	}
	if err := b.look(ctx, a, failed, &res); err != nil {
		return nil, err
	}
	res.TotalMs = time.Since(start).Milliseconds()
	return res, nil
}

// thumb looks at the active window only: whatever moves in the others must not
// hold up the steps. Another window coming to the front is a change too.
func (b *batch) thumb() (*thumb, error) {
	r := b.be.FrontRect()
	if r.Empty() {
		var err error
		if r, err = b.be.Area(proto.DisplayActive); err != nil {
			return nil, err
		}
	}
	return b.be.Thumb(r)
}

// step runs one step and waits for the screen to react to it.
func (b *batch) step(ctx context.Context, s proto.Step, p pace) (note string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if at, ok := b.be.Pointer(); ok && b.mark != nil {
		if d := at.Sub(*b.mark); d.X*d.X+d.Y*d.Y > tookOver*tookOver {
			return "", errTookOver
		}
	}
	defer func() {
		if at, ok := b.be.Pointer(); ok {
			b.mark = &at
		}
	}()
	name, arg, err := s.Action()
	if err != nil {
		return "", err
	}
	limit := func(d time.Duration) time.Duration {
		if s.TimeoutMs > 0 {
			return time.Duration(s.TimeoutMs) * time.Millisecond
		}
		return d
	}
	const normal = proto.StepDefaultTimeoutMs * time.Millisecond

	// Steps that only wait.
	switch name {
	case "wait_ms":
		if !sleep(ctx, time.Duration(s.WaitMs)*time.Millisecond) {
			return "", ctx.Err()
		}
		return "", nil
	case "wait_for":
		return b.waitFor(ctx, arg, limit(waitForTimeout), s.TimeoutMs == 0)
	case "wait_gone":
		return "", b.waitGone(ctx, arg, limit(waitGoneTimeout))
	case "check_window":
		return b.checkWindow(ctx, arg, limit(normal))
	}

	// Targets are found before the look that later looks are compared with.
	var to, from spot
	switch name {
	case "click", "double_click", "right_click", "hover", "drag":
		if from, err = b.resolve(ctx, arg, toPress, limit(normal)); err == nil && name == "drag" {
			to, err = b.resolve(ctx, s.To, toPress, limit(normal))
		}
	case "scroll":
		if s.At != "" {
			from, err = b.resolve(ctx, s.At, toSee, limit(normal))
		}
	case "type":
		if s.Into != "" {
			from, err = b.resolve(ctx, s.Into, toType, limit(normal))
		}
	}
	if err != nil {
		return "", err
	}
	b.mv = motion{}
	if t, terr := b.thumb(); terr == nil {
		b.mv.see(t)
	}

	note = from.what
	switch name {
	case "click":
		err = b.click(from)
	case "double_click":
		err = b.be.Mouse("double", from.X, from.Y, 0, true)
	case "right_click":
		err = b.be.Mouse("right", from.X, from.Y, 0, true)
	case "hover":
		err = b.be.Mouse("move", from.X, from.Y, 0, true)
	case "drag":
		note += " → " + to.what
		err = b.drag(ctx, from.Point, to.Point)
	case "scroll":
		err = b.be.Mouse("scroll", from.X, from.Y, s.Scroll, s.At != "")
	case "type":
		err = b.typeText(ctx, s, from)
	case "keys":
		err = b.keys(ctx, arg)
	case "open":
		note, err = b.open(ctx, arg, limit(openTimeout))
	case "window":
		if w, ok := active(b.be.Windows()); ok {
			if m, found := matchWindow([]window{w}, arg); found && strings.EqualFold(strings.TrimSuffix(m.App, ".exe"), strings.TrimSuffix(arg, ".exe")) {
				return fmt.Sprintf("окно %q", w.Title), nil // nothing to do, nothing to wait for
			}
		}
		note, err = b.window(ctx, arg, limit(normal))
	}
	if err != nil {
		return note, err
	}
	if p.longest > 0 {
		settle(ctx, &b.mv, b.thumb, p)
	}
	return note, ctx.Err()
}

// spot is a resolved target: a point on the screen and the element there, if
// the target was one.
type spot struct {
	image.Point
	el   *Elem
	what string
}

// resolve finds a step's target, waiting up to limit for a named one.
func (b *batch) resolve(ctx context.Context, target string, why purpose, limit time.Duration) (spot, error) {
	t, err := proto.ParseTarget(target)
	if err != nil {
		return spot{}, err
	}
	switch {
	case t.Point:
		if b.view == nil {
			return spot{}, ErrNoScreenshot
		}
		x, y := viewMapper(*b.view).ToScreen(t.X, t.Y)
		return spot{Point: image.Pt(x, y), what: target}, nil
	case t.Number > 0:
		e := b.l.nums.cur[t.Number]
		if e == nil {
			return spot{}, fmt.Errorf("в последнем списке нет элемента #%d — возьми номер из свежего списка (rh_look) или назови элемент по имени", t.Number)
		}
		if err := b.be.Refresh(e); err != nil {
			return spot{}, fmt.Errorf("элемент #%d (%s) исчез или изменился — нужен свежий список", t.Number, e)
		}
		if e.Disabled && why != toSee {
			return spot{}, fmt.Errorf("элемент #%d (%s) недоступен (disabled)", t.Number, e)
		}
		return spot{Point: e.Center(), el: e, what: e.String()}, nil
	}

	deadline := time.Now().Add(limit)
	var last error
	for try := 0; ; try++ {
		// What is in sight comes first; from the second look on also what has
		// to be scrolled to.
		hidden := try%3 == 1 && why != toSee
		e, err := b.findNow(ctx, t.Name, why, hidden)
		var amb *ambiguousError
		switch {
		case err == nil && e.Disabled && why != toSee:
			last = fmt.Errorf("%s недоступен (disabled)", e)
		case err == nil:
			if hidden {
				if err := b.be.Reveal(e); err == nil {
					sleep(ctx, 150*time.Millisecond)
				}
				if err := b.be.Refresh(e); err != nil {
					last = err
					break
				}
			}
			return spot{Point: e.Center(), el: e, what: e.String()}, nil
		case errors.As(err, &amb):
			return spot{}, b.explain(amb)
		default:
			last = err
		}
		if time.Now().After(deadline) && try > 0 { // a slow window gets a second look
			return spot{}, fmt.Errorf("%q: %w (ждал %s)", t.Name, last, limit)
		}
		if !sleep(ctx, uiPoll) {
			return spot{}, fmt.Errorf("%q: %w", t.Name, last)
		}
	}
}

// findNow reads the active window once and looks for name in it. The read
// becomes the current list.
func (b *batch) findNow(ctx context.Context, name string, why purpose, hidden bool) (*Elem, error) {
	ui, err := b.be.ReadUI(ctx, hidden)
	if err != nil {
		return nil, err
	}
	ui.Elems = useful(ui.Elems)
	b.l.nums.assign(ui)
	return find(ui.Elems, name, why)
}

// explain lists the candidates of an ambiguous name with their numbers.
func (b *batch) explain(e *ambiguousError) error {
	nums := map[*Elem]int{}
	for n, el := range b.l.nums.cur {
		nums[el] = n
	}
	var s strings.Builder
	s.WriteString(e.Error())
	for i, h := range e.hits {
		if i == 8 {
			fmt.Fprintf(&s, "; и ещё %d", len(e.hits)-i)
			break
		}
		fmt.Fprintf(&s, "; #%d %s", nums[h], h)
		if b.view != nil {
			x, y := toView(*b.view, h.Center())
			fmt.Fprintf(&s, " @%d,%d", x, y)
		}
	}
	return errors.New(s.String())
}

// click presses the element directly if it can be, else with the mouse. A
// field is always clicked, which also puts the caret there.
func (b *batch) click(at spot) error {
	if at.el != nil && !isField(at.el.Role) {
		if _, ok, err := b.be.Press(at.el); ok && err == nil {
			return nil
		}
	}
	return b.be.Mouse("click", at.X, at.Y, 0, true)
}

func (b *batch) drag(ctx context.Context, from, to image.Point) error {
	if err := b.be.Mouse("move", from.X, from.Y, 0, true); err != nil {
		return err
	}
	if err := b.be.Mouse("down", from.X, from.Y, 0, true); err != nil {
		return err
	}
	// Targets notice a drag by the moves in between; the button is released
	// whatever happens.
	const moves = 10
	var err error
	for i := 1; i <= moves && err == nil; i++ {
		p := from.Add(to.Sub(from).Mul(i).Div(moves))
		err = b.be.Mouse("move", p.X, p.Y, 0, true)
		sleep(ctx, 15*time.Millisecond)
	}
	return errors.Join(err, b.be.Mouse("up", to.X, to.Y, 0, true))
}

func (b *batch) typeText(ctx context.Context, s proto.Step, field spot) error {
	err := func() error {
		if s.Into != "" {
			if field.el == nil || b.be.Focus(field.el) != nil {
				if err := b.be.Mouse("click", field.X, field.Y, 0, true); err != nil {
					return err
				}
			}
			sleep(ctx, 30*time.Millisecond)
		}
		if s.Clear {
			if err := b.be.Keys([]uint16{VK_CONTROL, 'A'}); err != nil {
				return err
			}
			if err := b.be.Keys([]uint16{VK_DELETE}); err != nil {
				return err
			}
		}
		if s.Type == "" {
			return nil
		}
		return b.be.Text(s.Type)
	}()
	if errors.Is(err, errNoInput) && field.el != nil {
		// The field may still take a value directly; that replaces what is
		// in it, so without clear the old text is kept in front.
		text := s.Type
		if !s.Clear {
			text = field.el.Value + text
		}
		if b.be.SetValue(field.el, text) == nil {
			return nil
		}
	}
	return err
}

func (b *batch) keys(ctx context.Context, arg string) error {
	var combos [][]uint16
	for _, k := range strings.Fields(strings.NewReplacer(" +", "+", "+ ", "+").Replace(arg)) {
		vks, err := ParseKeys(k)
		if err != nil {
			return err
		}
		combos = append(combos, vks)
	}
	for i, vks := range combos {
		if i > 0 && !sleep(ctx, 40*time.Millisecond) {
			return ctx.Err()
		}
		var err error
		if IsSAS(vks) {
			err = b.be.SAS()
		} else {
			err = b.be.Keys(vks)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func active(ws []window) (window, bool) {
	for _, w := range ws {
		if w.Active {
			return w, true
		}
	}
	return window{}, false
}

// alreadyOpen: a program that is in front when it is opened again has this
// long to bring up something new.
const alreadyOpen = time.Second

// open starts target and waits for its window, new or an old one coming to
// the front, or for a new tab if a browser is in front. No window is not an
// error: not everything has one.
func (b *batch) open(ctx context.Context, target string, limit time.Duration) (string, error) {
	before := b.be.Windows()
	was, _ := active(before)
	known := map[uintptr]bool{}
	for _, w := range before {
		known[w.id] = true
	}
	if err := b.be.Open(target); err != nil {
		return "", err
	}
	start := time.Now()
	deadline := start.Add(limit)
	url := strings.Contains(target, "://")
	for {
		if !sleep(ctx, 40*time.Millisecond) {
			return "", ctx.Err()
		}
		ws := b.be.Windows()
		if w, ok := active(ws); ok {
			same := strings.EqualFold(strings.TrimSuffix(strings.ToLower(w.App), ".exe"), strings.TrimSpace(target))
			// The site may be the one already shown: then its title stays.
			tab := url && isBrowser(w.App) && (w.Title != was.Title || time.Since(start) > 2*alreadyOpen)
			if w.id != was.id || tab || same && time.Since(start) > alreadyOpen {
				return fmt.Sprintf("окно %q", w.Title), nil
			}
		}
		for _, w := range ws {
			if known[w.id] {
				continue
			}
			// Windows started from the background may stay behind.
			if err := b.be.Activate(w); err != nil {
				return fmt.Sprintf("окно %q открылось на заднем плане", w.Title), nil
			}
			return fmt.Sprintf("окно %q", w.Title), nil
		}
		if time.Now().After(deadline) {
			return "запущено, но новое окно не появилось", nil
		}
	}
}

// matchWindow picks the window whose title (or executable) is or contains name.
func matchWindow(ws []window, name string) (window, bool) {
	want := strings.ToLower(strings.TrimSpace(name))
	var best window
	rank := 0
	for _, w := range ws {
		title, app := strings.ToLower(w.Title), strings.ToLower(w.App)
		r := 0
		switch {
		case title == want:
			r = 4
		case app == want || strings.TrimSuffix(app, ".exe") == want:
			r = 3
		case strings.HasPrefix(title, want):
			r = 2
		case strings.Contains(title, want):
			r = 1
		}
		if r > rank {
			best, rank = w, r
		}
	}
	return best, rank > 0
}

func (b *batch) window(ctx context.Context, name string, limit time.Duration) (string, error) {
	deadline := time.Now().Add(limit)
	for {
		ws := b.be.Windows()
		if w, ok := matchWindow(ws, name); ok {
			if w.Active {
				return fmt.Sprintf("окно %q", w.Title), nil
			}
			return fmt.Sprintf("окно %q", w.Title), b.be.Activate(w)
		}
		if time.Now().After(deadline) {
			var titles []string
			for _, w := range ws {
				titles = append(titles, w.Title)
			}
			return "", fmt.Errorf("нет окна %q; открыты: %s", name, strings.Join(titles, " | "))
		}
		if !sleep(ctx, uiPoll) {
			return "", ctx.Err()
		}
	}
}

// stillFor: a window in which nothing has changed for this long is taken as
// finished: what waitFor waits for is most likely called something else.
var stillFor = 3 * time.Second

// waitFor waits for a control, a text or the active window's title. With
// giveUp it stops early if the window has become still.
func (b *batch) waitFor(ctx context.Context, name string, limit time.Duration, giveUp bool) (string, error) {
	deadline := time.Now().Add(limit)
	var last [4]int
	changed := time.Now()
	for {
		if w, ok := active(b.be.Windows()); ok && strings.Contains(plain(w.Title), plain(name)) && plain(name) != "" {
			return fmt.Sprintf("окно %q", w.Title), nil
		}
		e, err := b.findNow(ctx, name, toSee, false)
		if err == nil {
			return e.String(), nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("%q: %w (ждал %s)", name, err, limit)
		}
		blank := false // a browser that does not show its page yet
		if w, ok := active(b.be.Windows()); ok && b.l.nums.ui != nil {
			page, browser := pageOf(b.l.nums.ui.Elems, w.App)
			blank = browser && page.Empty()
		}
		if now := b.l.nums.print(); now != last || blank {
			last, changed = now, time.Now()
		} else if giveUp && errors.Is(err, errNotFound) && time.Since(changed) >= stillFor {
			return "", fmt.Errorf("%q: %w, а окно уже %s не меняется; если нужно ждать дольше, задай timeout_ms", name, err, stillFor)
		}
		if !sleep(ctx, uiPoll) {
			return "", ctx.Err()
		}
	}
}

// checkWindow waits until the active window's title contains name, or, if name
// is "something.exe", until the window belongs to that program. Unlike
// waitFor it is not satisfied with the name being somewhere on the screen.
func (b *batch) checkWindow(ctx context.Context, name string, limit time.Duration) (string, error) {
	want := plain(name)
	if want == "" {
		return "", errors.New("check_window: пустой заголовок")
	}
	deadline := time.Now().Add(limit)
	for {
		w, ok := active(b.be.Windows())
		match := strings.Contains(plain(w.Title), want)
		if strings.HasSuffix(want, ".exe") {
			match = strings.EqualFold(w.App, strings.TrimSpace(name))
		}
		if ok && match {
			return fmt.Sprintf("окно %q", w.Title), nil
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("активно окно %q (%s), а не %q", w.Title, w.App, name)
		}
		if !sleep(ctx, uiPoll) {
			return "", ctx.Err()
		}
	}
}

func (b *batch) waitGone(ctx context.Context, name string, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		_, err := b.findNow(ctx, name, toSee, false)
		if errors.Is(err, errNotFound) {
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return err // the window could not be read at all
			}
			return fmt.Errorf("%q всё ещё на экране (ждал %s)", name, limit)
		}
		if !sleep(ctx, uiPoll) {
			return ctx.Err()
		}
	}
}

// look fills res with what is on the screen now.
func (b *batch) look(ctx context.Context, a proto.ActArgs, failed bool, res *proto.ActResult) error {
	for _, w := range b.be.Windows() {
		if w.Active {
			res.Window, res.App = w.Title, w.App
		} else if len(res.Windows) < 15 {
			res.Windows = append(res.Windows, clip(w.Title, maxNameLen))
		}
	}
	display := proto.DisplayActive
	if a.Display != nil {
		display = *a.Display
	}
	side := a.MaxSide
	if side <= 0 {
		side = proto.ActDefaultSide
	}
	var shot image.Rectangle // what the picture shows
	moved := false           // the coordinates the caller knows are no longer valid
	if a.Zoom != nil {
		if b.view == nil {
			return ErrNoScreenshot
		}
		res.View = *b.view
		m := viewMapper(*b.view)
		x0, y0 := m.ToScreen(a.Zoom.X, a.Zoom.Y)
		x1, y1 := m.ToScreen(a.Zoom.X+a.Zoom.W, a.Zoom.Y+a.Zoom.H)
		if shot = image.Rect(x0, y0, x1, y1); shot.Dx() < 8 || shot.Dy() < 8 {
			return errors.New("zoom: область слишком мала")
		}
	} else {
		area, err := b.be.Area(display)
		if err != nil {
			return err
		}
		// The caller may still use points of the picture it has, so the view
		// changes only if asked for or if the active window has left it.
		if v := a.View; v != nil && a.Display == nil && a.MaxSide <= 0 && v.Scale > 0 {
			old := image.Rect(v.X, v.Y, v.X+v.W, v.Y+v.H)
			if area.In(old) {
				area, side = old, int(math.Round(float64(max(v.W, v.H))*v.Scale))
			} else {
				moved = true
			}
		}
		_, _, scale := Fit(area.Dx(), area.Dy(), side)
		res.View = proto.View{X: area.Min.X, Y: area.Min.Y, W: area.Dx(), H: area.Dy(), Scale: scale}
		shot = area
		b.l.setLast(viewMapper(res.View))
	}

	pressable := 0
	if !a.NoUI {
		ui, err := b.be.ReadUI(ctx, false)
		if err != nil {
			res.UIError = err.Error()
		} else {
			ui.Elems = useful(ui.Elems)
			nums := b.l.nums.assign(ui)
			res.Controls, res.Truncated = controls(ui, nums, res.View)
			if page, browser := pageOf(ui.Elems, res.App); browser {
				byNum := b.l.nums.cur
				for i := range res.Controls {
					c := &res.Controls[i]
					c.Frame = !byNum[c.N].Center().In(page)
				}
			}
			for _, c := range res.Controls {
				if !isPassive(c.Role) {
					pressable++
				}
			}
		}
	}
	want := a.Zoom != nil || a.Image == proto.ImageAlways
	if a.Image == "" || a.Image == proto.ImageAuto {
		want = want || failed || moved || pressable < autoImageMin
	}
	if !want || ctx.Err() != nil {
		return ctx.Err()
	}
	frame, err := b.be.CaptureArea(shot)
	if err == nil {
		res.Image, _, err = encodePicture(frame, side, mimeJPEG)
	}
	if err != nil {
		res.ImageError = err.Error()
	}
	return nil
}
