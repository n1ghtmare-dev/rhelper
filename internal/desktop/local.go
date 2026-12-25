package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"sync"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Backend is the platform part of the desktop operations. Coordinates are
// virtual-screen pixels.
type Backend interface {
	// Capture grabs display n (or the whole virtual screen for n < 0) and
	// returns the frame and its top-left corner on the virtual screen.
	Capture(display int) (*image.RGBA, image.Point, error)
	// Mouse performs action (see proto.MouseArgs) at (x, y); with move false
	// the pointer stays where it is (scroll without coordinates).
	Mouse(action string, x, y, dy int, move bool) error
	// Keys presses vks in order and releases them in reverse order.
	Keys(vks []uint16) error
	// Text types s as Unicode characters.
	Text(s string) error
	// SAS sends Ctrl+Alt+Del (secure attention sequence).
	SAS() error
}

// ErrNoScreenshot: mouse coordinates are pixels of the last screenshot, so a
// screenshot must come first.
var ErrNoScreenshot = errors.New("сначала сделайте скриншот (screenshot): координаты мыши задаются в пикселях последнего скриншота")

var mouseActions = map[string]bool{"move": true, "click": true, "double": true, "right": true, "middle": true, "down": true, "up": true, "scroll": true}

// Local serves screenshot, mouse, keyboard and act on this machine through a
// Backend. It remembers the Mapper of the last screenshot.
type Local struct {
	be   Backend
	opMu sync.Mutex // one desktop operation at a time: input must not interleave
	mu   sync.Mutex
	last *Mapper
	nums numberer // the controls the callers know by number; guarded by opMu
}

// NewLocal returns desktop operations over be.
func NewLocal(be Backend) *Local { return &Local{be: be} }

// Register adds the screenshot, mouse, keyboard and act handlers to d.
func (l *Local) Register(d *agent.Dispatcher) {
	d.Register(proto.OpScreenshot, l.Screenshot)
	d.Register(proto.OpMouse, l.Mouse)
	d.Register(proto.OpKeyboard, l.Keyboard)
	d.Register(proto.OpAct, l.Act)
}

func decode(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("bad args: %w", err)
	}
	return nil
}

// LastMapper returns the mapper of the last screenshot, if any.
func (l *Local) LastMapper() (Mapper, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last == nil {
		return Mapper{}, false
	}
	return *l.last, true
}

func (l *Local) setLast(m Mapper) {
	l.mu.Lock()
	l.last = &m
	l.mu.Unlock()
}

// Screenshot is the proto.OpScreenshot handler (missing args: display 0).
func (l *Local) Screenshot(ctx context.Context, raw json.RawMessage) (any, error) {
	var a proto.ScreenshotArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	a = a.Normalized()
	l.opMu.Lock()
	frame, origin, err := l.be.Capture(a.Display)
	l.opMu.Unlock()
	if err != nil {
		return nil, err
	}
	mime := mimePNG
	if a.Format == "jpeg" {
		mime = mimeJPEG
	}
	pic, scale, err := encodePicture(frame, a.MaxSide, mime)
	if err != nil {
		return nil, err
	}
	fb := frame.Bounds()
	l.setLast(Mapper{OriginX: origin.X, OriginY: origin.Y, Width: fb.Dx(), Height: fb.Dy(), Scale: scale})
	return proto.Screenshot{PNGB64: pic.B64, Mime: pic.Mime, Width: pic.Width, Height: pic.Height, Scale: scale, OriginX: origin.X, OriginY: origin.Y}, nil
}

// Mouse is the proto.OpMouse handler; X, Y are pixels of the last screenshot.
func (l *Local) Mouse(ctx context.Context, raw json.RawMessage) (any, error) {
	var a proto.MouseArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !mouseActions[a.Action] {
		return nil, fmt.Errorf("неизвестное действие мыши %q (move, click, double, right, middle, down, up, scroll)", a.Action)
	}
	// Scroll without coordinates scrolls wherever the pointer is.
	move := !(a.Action == "scroll" && a.X == 0 && a.Y == 0)
	var sx, sy int
	if move {
		m, ok := l.LastMapper()
		if !ok {
			return nil, ErrNoScreenshot
		}
		sx, sy = m.ToScreen(a.X, a.Y)
	}
	l.opMu.Lock()
	defer l.opMu.Unlock()
	if err := l.be.Mouse(a.Action, sx, sy, a.Dy, move); err != nil {
		return nil, err
	}
	return nil, nil
}

// Keyboard is the proto.OpKeyboard handler: Keys (a combination) first, then
// Text. Ctrl+Alt+Del goes through SAS.
func (l *Local) Keyboard(ctx context.Context, raw json.RawMessage) (any, error) {
	var a proto.KeyboardArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.Keys == "" && a.Text == "" {
		return nil, errors.New("укажите keys или text")
	}
	var vks []uint16
	if a.Keys != "" {
		var err error
		if vks, err = ParseKeys(a.Keys); err != nil {
			return nil, err
		}
	}
	l.opMu.Lock()
	defer l.opMu.Unlock()
	if vks != nil {
		var err error
		if IsSAS(vks) {
			err = l.be.SAS()
		} else {
			err = l.be.Keys(vks)
		}
		if err != nil {
			return nil, err
		}
	}
	if a.Text != "" {
		if err := l.be.Text(a.Text); err != nil {
			return nil, err
		}
	}
	return nil, nil
}
