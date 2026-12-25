package proto

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// OpAct is the fast path of desktop control: one call runs a batch of steps,
// waits until the screen settles and answers with what is on it now (the
// controls of the active window as text and, if needed, a picture). A caller
// therefore needs one round trip where screenshot + mouse + keyboard +
// screenshot took four. With no steps it just looks.
const OpAct = "act"

// EventCancel (service → desktop helper) stops the request whose ID is in
// Name: the pause was switched on or the caller has gone.
const EventCancel = "cancel"

// Limits of OpAct.
const (
	ActMaxSteps    = 40
	ActDefaultSide = 1280
	// ActBudgetMs bounds a whole batch; it is below the 60 s the service
	// waits for the desktop helper.
	ActBudgetMs = 50_000
	// StepDefaultTimeoutMs: how long a step waits for its target to appear.
	StepDefaultTimeoutMs = 5_000
	StepMaxTimeoutMs     = 40_000
)

// Image modes of ActArgs.Image.
const (
	ImageAuto   = "auto"   // only if the controls do not describe the screen, or a step failed
	ImageAlways = "always" // always
	ImageNever  = "never"  // never
)

// Displays of ActArgs.Display besides a monitor number.
const (
	DisplayAll    = -1
	DisplayActive = -2 // the monitor with the active window
)

// Step is one action. Exactly one of the action fields is set; To, Into,
// Clear, At and TimeoutMs refine it.
//
// A target (Click, DoubleClick, RightClick, Hover, Drag, To, Into, At,
// WaitFor, WaitGone) is a string:
//   - "#12"     control number 12 of the last list;
//   - "@640,80" a point, in pixels of the last picture (ActArgs.View);
//   - anything else: the name of a control or text on the screen. The step
//     waits for it to appear, so later steps may name things that earlier
//     steps bring up.
type Step struct {
	Click       string `json:"click,omitempty" jsonschema:"нажать: имя, #номер или @x,y"`
	DoubleClick string `json:"double_click,omitempty" jsonschema:"двойной клик по цели"`
	RightClick  string `json:"right_click,omitempty" jsonschema:"клик правой кнопкой по цели"`
	Hover       string `json:"hover,omitempty" jsonschema:"навести мышь на цель"`
	Drag        string `json:"drag,omitempty" jsonschema:"перетащить эту цель (вместе с to)"`
	To          string `json:"to,omitempty" jsonschema:"куда перетащить"`
	Type        string `json:"type,omitempty" jsonschema:"напечатать текст (в поле into или туда, где фокус)"`
	Into        string `json:"into,omitempty" jsonschema:"поле для type: имя, #номер или @x,y"`
	Clear       bool   `json:"clear,omitempty" jsonschema:"с type: сначала очистить поле"`
	Keys        string `json:"keys,omitempty" jsonschema:"сочетание клавиш, например ctrl+s; несколько — через пробел: ctrl+a delete"`
	Scroll      int    `json:"scroll,omitempty" jsonschema:"прокрутить колёсиком: щелчки, минус — вниз (около 5 на страницу)"`
	At          string `json:"at,omitempty" jsonschema:"с scroll: над чем крутить"`
	Open        string `json:"open,omitempty" jsonschema:"открыть программу (notepad, chrome, excel или имя из меню Пуск), файл, папку или URL от имени пользователя"`
	Window      string `json:"window,omitempty" jsonschema:"вывести вперёд окно с таким заголовком или программой"`
	WaitFor     string `json:"wait_for,omitempty" jsonschema:"ждать появления элемента, текста или заголовка окна (до 15 с, но если окно 3 с не меняется — меньше; дольше — timeout_ms)"`
	WaitGone    string `json:"wait_gone,omitempty" jsonschema:"ждать исчезновения (до 30 с)"`
	CheckWindow string `json:"check_window,omitempty" jsonschema:"убедиться, что в заголовке активного окна есть этот текст (или что это программа имя.exe), до 5 с, иначе цепочка останавливается; ставь перед отправкой и другим необратимым"`
	WaitMs      int    `json:"wait_ms,omitempty" jsonschema:"просто подождать, мс; обычно не нужно"`
	TimeoutMs   int    `json:"timeout_ms,omitempty" jsonschema:"сколько этот шаг ждёт свою цель, мс (до 40000)"`
}

// Action returns the name and the argument of the step's action, or an error
// if the step has none, several, or misplaced modifiers.
func (s Step) Action() (name, arg string, err error) {
	var set []string
	add := func(n, v string) {
		if v != "" {
			set = append(set, n)
			name, arg = n, v
		}
	}
	add("click", s.Click)
	add("double_click", s.DoubleClick)
	add("right_click", s.RightClick)
	add("hover", s.Hover)
	add("drag", s.Drag)
	add("type", s.Type)
	add("keys", s.Keys)
	if s.Scroll != 0 {
		add("scroll", strconv.Itoa(s.Scroll))
	}
	add("open", s.Open)
	add("window", s.Window)
	add("wait_for", s.WaitFor)
	add("wait_gone", s.WaitGone)
	add("check_window", s.CheckWindow)
	if s.WaitMs != 0 {
		add("wait_ms", strconv.Itoa(s.WaitMs))
	}
	if len(set) == 0 && s.Clear && s.Into != "" { // just empty the field
		set, name = append(set, "type"), "type"
	}
	switch {
	case len(set) == 0:
		return "", "", errors.New("нет действия (click, double_click, right_click, hover, drag, type, keys, scroll, open, window, wait_for, wait_gone, check_window, wait_ms)")
	case len(set) > 1:
		return "", "", fmt.Errorf("несколько действий сразу (%s): раздели на шаги", strings.Join(set, ", "))
	case (s.Drag != "") != (s.To != ""):
		return "", "", errors.New("drag и to задаются вместе")
	case (s.Into != "" || s.Clear) && name != "type":
		return "", "", errors.New("into и clear — только вместе с type")
	case s.At != "" && name != "scroll":
		return "", "", errors.New("at — только вместе с scroll")
	case s.WaitMs < 0 || s.WaitMs > StepMaxTimeoutMs:
		return "", "", fmt.Errorf("wait_ms: от 1 до %d", StepMaxTimeoutMs)
	case s.TimeoutMs < 0 || s.TimeoutMs > StepMaxTimeoutMs:
		return "", "", fmt.Errorf("timeout_ms: от 1 до %d", StepMaxTimeoutMs)
	}
	return name, arg, nil
}

// Target is a parsed step target.
type Target struct {
	Number int  // "#12" (> 0)
	Point  bool // "@x,y"
	X, Y   int
	Name   string // anything else
}

// ParseTarget parses a step target (see Step).
func ParseTarget(s string) (Target, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Target{}, errors.New("пустая цель")
	}
	switch s[0] {
	case '#':
		if n, err := strconv.Atoi(s[1:]); err == nil && n > 0 {
			return Target{Number: n}, nil
		}
	case '@':
		if xs, ys, ok := strings.Cut(s[1:], ","); ok {
			x, err1 := strconv.Atoi(strings.TrimSpace(xs))
			y, err2 := strconv.Atoi(strings.TrimSpace(ys))
			if err1 == nil && err2 == nil {
				return Target{Point: true, X: x, Y: y}, nil
			}
		}
	}
	return Target{Name: s}, nil
}

// ValidateSteps checks a batch before anything is done.
func ValidateSteps(steps []Step) error {
	if len(steps) > ActMaxSteps {
		return fmt.Errorf("слишком много шагов: %d (не больше %d за вызов)", len(steps), ActMaxSteps)
	}
	for i, s := range steps {
		if _, _, err := s.Action(); err != nil {
			return fmt.Errorf("шаг %d: %w", i+1, err)
		}
	}
	return nil
}

// View is an area of the screen as a picture of it: the area's place on the
// virtual screen and Scale = picture px / screen px. Points in steps and
// Control.X, Y are pixels of that picture. The caller sends back the View it
// got last, so two controllers never mix up each other's coordinates.
type View struct {
	X     int     `json:"x"`
	Y     int     `json:"y"`
	W     int     `json:"w"`
	H     int     `json:"h"`
	Scale float64 `json:"scale"`
}

// Area is a rectangle in pixels of the View.
type Area struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

// ActArgs are the arguments of OpAct.
type ActArgs struct {
	Steps   []Step `json:"steps,omitempty"`
	View    *View  `json:"view,omitempty"`     // what "@x,y" refers to; nil → the last picture
	Display *int   `json:"display,omitempty"`  // monitor to look at afterwards; nil → DisplayActive
	MaxSide int    `json:"max_side,omitempty"` // 0 → ActDefaultSide
	Image   string `json:"image,omitempty"`    // "" → ImageAuto
	NoUI    bool   `json:"no_ui,omitempty"`    // do not read the controls
	// Zoom asks for that area of View in full resolution instead of the whole
	// picture; the View (and so the coordinates) stays as it was.
	Zoom *Area `json:"zoom,omitempty"`
}

// StepResult tells how one executed step went.
type StepResult struct {
	Note  string `json:"note,omitempty"`  // what was done, e.g. `button "OK"`
	Error string `json:"error,omitempty"` // set only on the last one: the batch stops there
	Ms    int64  `json:"ms"`
}

// Control is one control or text of the active window.
type Control struct {
	N     int    `json:"n"` // the same control keeps its number between calls
	Role  string `json:"role"`
	Name  string `json:"name,omitempty"`
	Value string `json:"value,omitempty"` // content of a field (never of a password field)
	State string `json:"state,omitempty"` // space-separated: disabled focus on off selected expanded collapsed password
	X     int    `json:"x"`               // centre, in pixels of the View
	Y     int    `json:"y"`
	Out   bool   `json:"out,omitempty"`   // the centre is outside the View (X, Y unset)
	Frame bool   `json:"frame,omitempty"` // belongs to the browser, not to the page in it
}

// Picture is an encoded image.
type Picture struct {
	Mime   string `json:"mime"`
	B64    string `json:"b64"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// ActResult is the result of OpAct: the steps that ran and the screen after them.
type ActResult struct {
	Steps      []StepResult `json:"steps,omitempty"`
	Window     string       `json:"window,omitempty"`  // title of the active window
	App        string       `json:"app,omitempty"`     // its executable
	Windows    []string     `json:"windows,omitempty"` // titles of the other windows, front to back
	Controls   []Control    `json:"controls,omitempty"`
	Truncated  bool         `json:"truncated,omitempty"` // there are more controls than listed
	UIError    string       `json:"ui_error,omitempty"`
	View       View         `json:"view"`
	Image      *Picture     `json:"image,omitempty"`
	ImageError string       `json:"image_error,omitempty"`
	TotalMs    int64        `json:"total_ms"`
}
