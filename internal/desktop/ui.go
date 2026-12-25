package desktop

import (
	"context"
	"errors"
	"fmt"
	"image"
	"strings"
	"unicode"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// UI is what the backend read from the active window through the system's
// accessibility interface (UI Automation on Windows): the controls and texts
// in document order, popups (menus, drop-down lists) first.
type UI struct {
	Elems     []*Elem
	Truncated bool
	release   func()
}

// Release frees the live handles of the elements; they must not be used
// after it. It is safe on nil and more than once.
func (u *UI) Release() {
	if u != nil && u.release != nil {
		u.release()
		u.release = nil
	}
}

// Elem is one element as read.
type Elem struct {
	ID       string // the system's identity of the element, "" if it has none
	Role     string // see the role* constants
	Name     string
	AutoID   string // the developer's name of the control
	Value    string
	Disabled bool
	Focused  bool
	Password bool
	Toggle   string // "", on, off
	Selected bool
	Expand   string // "", expanded, collapsed
	Rect     image.Rectangle
	live     any // backend handle, to act on
}

// Roles as the caller reads them.
const (
	roleButton = "button"
	roleField  = "field"
	roleLink   = "link"
	roleTab    = "tab"
	roleMenu   = "menuitem"
	roleCheck  = "checkbox"
	roleRadio  = "radio"
	roleCombo  = "combobox"
	roleItem   = "item"
	roleRow    = "row"
	roleTree   = "treeitem"
	roleSlider = "slider"
	roleHeader = "header"
	roleDoc    = "document"
	roleText   = "text"
	roleCustom = "custom"
)

// isField: roles text can be typed into.
func isField(role string) bool { return role == roleField || role == roleCombo || role == roleDoc }

// isPassive: things one reads rather than presses.
func isPassive(role string) bool { return role == roleText || role == roleDoc || role == roleCustom }

// Center is where a click on the element lands.
func (e *Elem) Center() image.Point {
	return image.Pt((e.Rect.Min.X+e.Rect.Max.X)/2, (e.Rect.Min.Y+e.Rect.Max.Y)/2)
}

func (e *Elem) String() string {
	return fmt.Sprintf("%s %q", e.Role, clip(e.label(), 60))
}

// label is the name shown for e. A nameless control has only the developer's
// name; Qt makes it the path of all its parents, of which the last part says
// what the control is.
func (e *Elem) label() string {
	if e.Name != "" {
		return e.Name
	}
	if strings.Count(e.AutoID, ".") < 2 {
		return e.AutoID
	}
	return strings.TrimPrefix(e.AutoID[strings.LastIndexByte(e.AutoID, '.')+1:], "class ")
}

// Limits of the list the caller gets.
const (
	maxControls  = 220
	maxTexts     = 90 // of them, plain texts
	maxNameLen   = 90
	maxValueLen  = 160
	maxNumbered  = 5000 // forget old numbers after this many
	autoImageMin = 6    // fewer pressable controls than this do not describe a screen
)

// clip collapses white space and shortens s to n characters.
func clip(s string, n int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		// Icon fonts put private-use characters into names; they say nothing.
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Co, r)
	}), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// useful drops what the caller cannot use: nameless non-fields, empty
// rectangles, texts that only repeat the control they sit in, and cells that
// have no place of their own (Qt gives a chat message a "row" for its sender,
// time and so on, each as large as the message).
func useful(elems []*Elem) []*Elem {
	out := make([]*Elem, 0, len(elems))
	for _, e := range elems {
		if e.Rect.Dx() < 1 || e.Rect.Dy() < 1 {
			continue
		}
		e.Name = clip(e.Name, maxNameLen)
		if e.Name == "" && (isPassive(e.Role) || e.AutoID == "") && !isField(e.Role) && e.Role != roleCheck && e.Role != roleRadio {
			continue
		}
		if n := len(out); n > 0 && e.Role == roleRow && out[n-1].Rect == e.Rect && (out[n-1].Role == roleItem || out[n-1].Role == roleRow) {
			continue
		}
		if e.Role == roleText || e.Role == roleCustom {
			repeated := false
			// The owner precedes its text in document order, usually closely.
			for i := len(out) - 1; i >= 0 && i >= len(out)-12; i-- {
				if o := out[i]; o.Name != "" && e.Center().In(o.Rect) && strings.Contains(o.Name, e.Name) {
					repeated = true
					break
				}
			}
			if repeated {
				continue
			}
		}
		// A list item that only wraps a link or a button of the same name.
		if n := len(out); n > 0 && out[n-1].Role == roleItem && (e.Role == roleLink || e.Role == roleButton) && e.Name != "" && e.Name == out[n-1].Name && e.Center().In(out[n-1].Rect) {
			out[n-1] = e
			continue
		}
		out = append(out, e)
	}
	return out
}

// numberer gives every element a number that stays with it between reads, so
// a caller may use a number from an earlier list, and compare lists.
type numberer struct {
	next int
	ids  map[string]int
	cur  map[int]*Elem // the elements of the last list
	ui   *UI           // owns the handles in cur
}

// key identifies an element: the same control under another name (a recycled
// row of a virtual list) is another element.
func (n *numberer) key(e *Elem) string {
	id := e.ID
	if id == "" {
		id = fmt.Sprintf("%s@%v", e.AutoID, e.Rect)
	}
	return id + "|" + e.Role + "|" + e.Name
}

// assign makes ui the current list: it numbers its elements and releases the
// previous one.
func (n *numberer) assign(ui *UI) []int {
	if n.ids == nil || len(n.ids) > maxNumbered {
		// Numbers go on, so an old number never means a new element.
		n.ids = map[string]int{}
	}
	if n.ui != ui {
		n.ui.Release()
	}
	n.ui, n.cur = ui, make(map[int]*Elem, len(ui.Elems))
	nums := make([]int, len(ui.Elems))
	seen := map[string]int{}
	for i, e := range ui.Elems {
		k := n.key(e)
		// Twins (no identity of their own) are told apart by their order.
		if seen[k]++; seen[k] > 1 {
			k = fmt.Sprintf("%s|%d", k, seen[k])
		}
		num, ok := n.ids[k]
		if !ok {
			n.next++
			num = n.next
			n.ids[k] = num
		}
		n.cur[num], nums[i] = e, num
	}
	return nums
}

// print is a cheap fingerprint of the current list.
func (n *numberer) print() (p [4]int) {
	for num, e := range n.cur {
		p[0]++
		p[1] += num
		p[2] += num * num
		p[3] += len(e.Value) + len(e.state())
	}
	return p
}

// controls renders the numbered list for the caller.
func controls(ui *UI, nums []int, v proto.View) (list []proto.Control, truncated bool) {
	truncated = ui.Truncated
	texts := 0
	area := image.Rect(v.X, v.Y, v.X+v.W, v.Y+v.H)
	for i, e := range ui.Elems {
		if len(list) >= maxControls {
			return list, true
		}
		if e.Role == roleText {
			if texts >= maxTexts {
				truncated = true
				continue
			}
			texts++
		}
		c := proto.Control{N: nums[i], Role: e.Role, Name: e.Name, State: e.state()}
		if c.Name == "" {
			c.Name = clip(e.label(), maxNameLen)
		}
		if !e.Password && (isField(e.Role) || e.Role == roleSlider) {
			if c.Value = clip(e.Value, maxValueLen); c.Value == c.Name {
				c.Value = ""
			}
		}
		if p := e.Center(); p.In(area) {
			c.X, c.Y = toView(v, p)
		} else {
			c.Out = true
		}
		list = append(list, c)
	}
	return list, truncated
}

func isBrowser(app string) bool {
	switch strings.ToLower(app) {
	case "chrome.exe", "msedge.exe", "firefox.exe", "browser.exe", "opera.exe", "brave.exe", "vivaldi.exe":
		return true
	}
	return false
}

// pageOf is the place of the web page if app is a browser: what lies outside
// are its tabs, bookmarks and buttons. It is empty while the browser does not
// give the page's content away, which takes it seconds the first time.
func pageOf(elems []*Elem, app string) (page image.Rectangle, browser bool) {
	if !isBrowser(app) {
		return page, false
	}
	for _, e := range elems {
		if e.Role == roleDoc && e.Rect.Dx()*e.Rect.Dy() > page.Dx()*page.Dy() {
			page = e.Rect
		}
	}
	return page, true
}

func (e *Elem) state() string {
	var s []string
	add := func(on bool, name string) {
		if on && name != "" {
			s = append(s, name)
		}
	}
	add(e.Disabled, "disabled")
	add(e.Focused, "focus")
	add(true, e.Toggle)
	add(e.Selected, "selected")
	add(true, e.Expand)
	add(e.Password, "password")
	return strings.Join(s, " ")
}

// plain is the form names are compared in: lower case, no "&" mnemonics, no
// shortcut ("Сохранить\tCtrl+S", "Назад (Alt+←)"), no trailing "…" or ":".
func plain(s string) string {
	s, _, _ = strings.Cut(s, "\t")
	s = strings.ToLower(strings.ReplaceAll(s, "&", ""))
	s = strings.ReplaceAll(s, "ё", "е")
	if i := strings.LastIndexByte(s, '('); i > 0 && strings.HasSuffix(strings.TrimSpace(s), ")") && strings.Contains(s[i:], "+") {
		s = s[:i]
	}
	return strings.TrimRight(clip(s, 500), " .…:*")
}

// purpose tells what a named target is needed for, which decides between
// elements of the same name (the label "Имя" and the field "Имя").
type purpose int

const (
	toPress purpose = iota
	toType
	toSee
)

// errNotFound: nothing on the screen has that name (yet).
var errNotFound = errors.New("не найдено на экране")

// ambiguousError: several elements fit equally well.
type ambiguousError struct {
	name string
	hits []*Elem
}

func (e *ambiguousError) Error() string {
	return fmt.Sprintf("%q — подходит несколько элементов (%d); укажи номер из списка", e.name, len(e.hits))
}

// find returns the element called name. A full match beats a match of the
// beginning, that one beats a match inside; within the best kind the
// elements that suit the purpose win. Elements lying inside each other (a
// link in a list row) are one target: the innermost is taken.
func find(elems []*Elem, name string, why purpose) (*Elem, error) {
	want := plain(name)
	if want == "" {
		want = strings.ToLower(strings.TrimSpace(name)) // a button called "…" or "+"
	}
	var best []*Elem
	bestRank := 0
	for _, e := range elems {
		rank := 0
		for _, have := range []string{plain(e.Name), strings.ToLower(strings.TrimSpace(e.Name)), strings.ToLower(e.AutoID)} {
			switch {
			case have == "":
			case have == want:
				rank = max(rank, 30)
			case len([]rune(want)) < 2: // one character only matches a whole name
			case strings.HasPrefix(have, want):
				rank = max(rank, 20)
			case strings.Contains(have, want):
				rank = max(rank, 10)
			}
		}
		if rank == 0 && why == toSee && !e.Password && want != "" && strings.Contains(plain(e.Value), want) {
			rank = 5
		}
		if rank == 0 {
			continue
		}
		switch why {
		case toPress:
			if !isPassive(e.Role) {
				rank += 2
			}
			if !e.Disabled {
				rank++
			}
		case toType:
			if e.Role == roleField || e.Role == roleCombo {
				rank += 5
			} else if e.Role == roleDoc {
				rank += 3
			}
		}
		if rank > bestRank {
			best, bestRank = best[:0], rank
		}
		if rank == bestRank {
			best = append(best, e)
		}
	}
	if len(best) == 0 {
		return nil, errNotFound
	}
	pick := best[0]
	for _, e := range best[1:] {
		if e.Rect.Dx()*e.Rect.Dy() < pick.Rect.Dx()*pick.Rect.Dy() {
			pick = e
		}
	}
	if why == toSee {
		return pick, nil
	}
	for _, e := range best {
		if !pick.Center().In(e.Rect) {
			return nil, &ambiguousError{name: name, hits: best}
		}
	}
	return pick, nil
}

// uiReader reads and operates controls (UI Automation on Windows).
type uiReader interface {
	// ReadUI reads the active window; with hidden also what is scrolled out
	// of sight. Reading may fail for a window that does not answer.
	ReadUI(ctx context.Context, hidden bool) (*UI, error)
	// Press operates e the way it is meant to be (invoke, toggle, select,
	// expand) without the mouse. ok is false if e has no such way: click it.
	Press(e *Elem) (how string, ok bool, err error)
	// Focus gives e the keyboard focus.
	Focus(e *Elem) error
	// SetValue replaces the content of a field without the keyboard.
	SetValue(e *Elem, text string) error
	// Refresh re-reads e's rectangle and state; an error means it is gone or
	// is not what it was.
	Refresh(e *Elem) error
	// Reveal scrolls e into sight.
	Reveal(e *Elem) error
}

// toView maps a screen point to pixels of the view.
func toView(v proto.View, p image.Point) (x, y int) {
	s := v.Scale
	if s <= 0 {
		s = 1
	}
	return int(float64(p.X-v.X)*s + 0.5), int(float64(p.Y-v.Y)*s + 0.5)
}

func viewMapper(v proto.View) Mapper {
	return Mapper{OriginX: v.X, OriginY: v.Y, Width: v.W, Height: v.H, Scale: v.Scale}
}
