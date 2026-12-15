// Package desktop gives the agent eyes and hands on Windows: a helper process
// in the logged-on user's session takes screenshots and injects mouse and
// keyboard input, and talks to the SYSTEM service over a named pipe.
//
// The coordinate, key and IPC logic is portable (and unit-tested everywhere);
// capture, input and the pipe itself are Windows-only. On other systems the
// desktop operations answer proto.ErrNoDesktop.
package desktop

import "math"

// Mapper converts pixels of a (possibly downscaled) screenshot into virtual
// screen coordinates. OriginX/OriginY is the top-left corner of the captured
// area on the virtual screen (may be negative: a monitor left of the primary),
// Width/Height its size in screen pixels, and Scale = picture px / screen px.
type Mapper struct {
	OriginX, OriginY int
	Width, Height    int
	Scale            float64
}

// ToScreen maps screenshot pixel (x, y) to the virtual screen; points outside
// the picture are clamped to the captured area.
func (m Mapper) ToScreen(x, y int) (sx, sy int) {
	s := m.Scale
	if s <= 0 {
		s = 1
	}
	sx = m.OriginX + clamp(int(math.Round(float64(x)/s)), 0, m.Width-1)
	sy = m.OriginY + clamp(int(math.Round(float64(y)/s)), 0, m.Height-1)
	return sx, sy
}

func clamp(v, lo, hi int) int {
	if hi < lo {
		hi = lo
	}
	return min(max(v, lo), hi)
}

// Fit returns the size of a w×h frame shrunk so that its long side is at most
// maxSide (never enlarged; maxSide <= 0 means no limit) and the scale factor.
func Fit(w, h, maxSide int) (ow, oh int, scale float64) {
	long := max(w, h)
	if maxSide <= 0 || long <= maxSide {
		return w, h, 1
	}
	scale = float64(maxSide) / float64(long)
	ow = max(1, int(math.Round(float64(w)*scale)))
	oh = max(1, int(math.Round(float64(h)*scale)))
	return ow, oh, scale
}

// NormalizeAbs converts screen coordinate s on a virtual-desktop axis that
// starts at v0 and is size pixels long into SendInput's absolute 0..65535
// range (MOUSEEVENTF_ABSOLUTE|MOUSEEVENTF_VIRTUALDESK).
func NormalizeAbs(s, v0, size int) int32 {
	if size <= 1 {
		return 0
	}
	n := int64(s-v0) * 65535 / int64(size-1)
	return int32(min(max(n, 0), 65535))
}
