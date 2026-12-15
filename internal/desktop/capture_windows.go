package desktop

import (
	"errors"
	"fmt"
	"image"

	"github.com/kbinani/screenshot"
)

// Capture grabs one display or the union of all displays (display < 0) in
// physical pixels, from the current input desktop.
func (winBackend) Capture(display int) (img *image.RGBA, origin image.Point, err error) {
	err = onInputDesktop(func() error {
		n := screenshot.NumActiveDisplays()
		if n == 0 {
			return errors.New("нет активных мониторов")
		}
		var r image.Rectangle
		switch {
		case display < 0:
			for i := range n {
				r = r.Union(screenshot.GetDisplayBounds(i))
			}
		case display >= n:
			return fmt.Errorf("монитор %d не найден: мониторов %d (номера с 0, -1 — все)", display, n)
		default:
			r = screenshot.GetDisplayBounds(display)
		}
		if r.Empty() {
			return errors.New("пустая область экрана")
		}
		var cerr error
		img, cerr = screenshot.CaptureRect(r)
		origin = r.Min
		return cerr
	})
	return img, origin, err
}
