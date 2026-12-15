package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"reflect"
	"strings"
	"testing"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

type fakeBackend struct {
	frame  *image.RGBA
	origin image.Point
	mouse  []string
	keys   [][]uint16
	text   []string
	sas    int
}

func (f *fakeBackend) Capture(display int) (*image.RGBA, image.Point, error) {
	return f.frame, f.origin, nil
}

func (f *fakeBackend) Mouse(action string, x, y, dy int, move bool) error {
	f.mouse = append(f.mouse, fmt.Sprintf("%s,%d,%d,%d,%v", action, x, y, dy, move))
	return nil
}

func (f *fakeBackend) Keys(vks []uint16) error { f.keys = append(f.keys, vks); return nil }
func (f *fakeBackend) Text(s string) error     { f.text = append(f.text, s); return nil }
func (f *fakeBackend) SAS() error              { f.sas++; return nil }

func mustJSON(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func TestLocalScreenshotThenClick(t *testing.T) {
	ctx := context.Background()
	frame := image.NewRGBA(image.Rect(0, 0, 3200, 1200))
	frame.Set(10, 10, color.RGBA{255, 0, 0, 255})
	fb := &fakeBackend{frame: frame, origin: image.Pt(-1600, 0)}
	l := NewLocal(fb)

	if _, err := l.Mouse(ctx, mustJSON(proto.MouseArgs{Action: "click", X: 1, Y: 1})); err == nil || !strings.Contains(err.Error(), "скриншот") {
		t.Fatalf("click before screenshot: %v", err)
	}

	res, err := l.Screenshot(ctx, mustJSON(proto.ScreenshotArgs{Display: -1}))
	if err != nil {
		t.Fatal(err)
	}
	shot := res.(proto.Screenshot)
	if shot.Width != 1600 || shot.Height != 600 || shot.Scale != 0.5 || shot.OriginX != -1600 || shot.OriginY != 0 {
		t.Fatalf("shot %+v", shot)
	}
	data, err := base64.StdEncoding.DecodeString(shot.PNGB64)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 1600 || b.Dy() != 600 {
		t.Fatalf("png %v", b)
	}

	if _, err := l.Mouse(ctx, mustJSON(proto.MouseArgs{Action: "click", X: 800, Y: 300})); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Mouse(ctx, mustJSON(proto.MouseArgs{Action: "scroll", Dy: -3})); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Mouse(ctx, mustJSON(proto.MouseArgs{Action: "jump"})); err == nil {
		t.Fatal("unknown mouse action accepted")
	}
	want := []string{"click,0,600,0,true", "scroll,0,0,-3,false"}
	if !reflect.DeepEqual(fb.mouse, want) {
		t.Fatalf("mouse calls %v, want %v", fb.mouse, want)
	}
}

// Without scaling a small frame keeps its size and Scale 1.
func TestLocalScreenshotUnscaled(t *testing.T) {
	fb := &fakeBackend{frame: image.NewRGBA(image.Rect(0, 0, 800, 500))}
	res, err := NewLocal(fb).Screenshot(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if s := res.(proto.Screenshot); s.Width != 800 || s.Height != 500 || s.Scale != 1 {
		t.Fatalf("shot %+v", s)
	}
}

func TestLocalKeyboard(t *testing.T) {
	ctx := context.Background()
	fb := &fakeBackend{}
	l := NewLocal(fb)
	if _, err := l.Keyboard(ctx, mustJSON(proto.KeyboardArgs{Keys: "win+r", Text: "Привет"})); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Keyboard(ctx, mustJSON(proto.KeyboardArgs{Keys: "ctrl+alt+del"})); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Keyboard(ctx, mustJSON(proto.KeyboardArgs{Keys: "foo"})); err == nil {
		t.Fatal("bad keys accepted")
	}
	if _, err := l.Keyboard(ctx, mustJSON(proto.KeyboardArgs{})); err == nil {
		t.Fatal("empty keyboard accepted")
	}
	if !reflect.DeepEqual(fb.keys, [][]uint16{{VK_LWIN, 'R'}}) || !reflect.DeepEqual(fb.text, []string{"Привет"}) || fb.sas != 1 {
		t.Fatalf("keys %v text %v sas %d", fb.keys, fb.text, fb.sas)
	}
}

func TestScreenshotArgsNormalized(t *testing.T) {
	if a := (proto.ScreenshotArgs{Display: -1}).Normalized(); a.MaxSide != proto.ScreenshotDefaultSide {
		t.Fatalf("MaxSide 0 -> %d", a.MaxSide)
	}
	if a := (proto.ScreenshotArgs{MaxSide: 800}).Normalized(); a.MaxSide != 800 {
		t.Fatalf("MaxSide 800 -> %d", a.MaxSide)
	}
}
