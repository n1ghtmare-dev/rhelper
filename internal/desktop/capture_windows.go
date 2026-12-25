package desktop

import "image"

// Capture grabs one display or the union of all displays (display < 0) in
// physical pixels, from the current input desktop.
func (b winBackend) Capture(display int) (img *image.RGBA, origin image.Point, err error) {
	r, err := b.Area(display)
	if err != nil {
		return nil, image.Point{}, err
	}
	img, err = b.CaptureArea(r)
	return img, r.Min, err
}
