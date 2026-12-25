package desktop

import (
	"context"
	"time"
)

// thumb is a small grey copy of the screen, cheap enough to take many times
// a second, used only to see whether the screen is still changing.
type thumb struct {
	w, h int
	pix  []byte
}

const (
	thumbSide  = 320 // long side of a thumb
	tileSide   = 10  // changes are looked at in tiles of this many thumb pixels
	pixelDelta = 24  // a pixel this much brighter or darker has changed
	tilePixels = 3   // changed pixels that make a tile changed
	// restless: a tile that changed in this many looks in a row is a video, a
	// spinner or a clock: it never settles and is not waited for.
	restless = 6
	// settlePoll: pause between looks.
	settlePoll = 20 * time.Millisecond
)

// motion compares successive thumbs of the screen.
type motion struct {
	prev   *thumb
	streak []int
}

// see takes the next thumb and reports whether anything but restless tiles
// changed since the previous one.
func (m *motion) see(t *thumb) bool {
	p := m.prev
	m.prev = t
	if p == nil {
		return false
	}
	if p.w != t.w || p.h != t.h || len(p.pix) != len(t.pix) {
		m.streak = nil
		return true
	}
	tw, th := (t.w+tileSide-1)/tileSide, (t.h+tileSide-1)/tileSide
	if len(m.streak) != tw*th {
		m.streak = make([]int, tw*th)
	}
	changed := false
	for ty := range th {
		for tx := range tw {
			n := 0
			for y := ty * tileSide; y < min((ty+1)*tileSide, t.h); y++ {
				a := p.pix[y*t.w+tx*tileSide : y*t.w+min((tx+1)*tileSide, t.w)]
				b := t.pix[y*t.w+tx*tileSide:]
				for i, v := range a {
					if d := int(v) - int(b[i]); d > pixelDelta || d < -pixelDelta {
						n++
					}
				}
			}
			s := &m.streak[ty*tw+tx]
			if n < tilePixels {
				*s = 0
				continue
			}
			if *s++; *s < restless {
				changed = true
			}
		}
	}
	return changed
}

// pace says how long to watch the screen after an action.
type pace struct {
	react   time.Duration // nothing changed for this long: the action changed nothing visible
	quiet   time.Duration // after a change, the screen is ready once it holds this long
	longest time.Duration // never wait longer
}

var (
	// between steps of a batch: the next step waits for its own target anyway.
	paceStep = pace{react: 120 * time.Millisecond, quiet: 60 * time.Millisecond, longest: 1500 * time.Millisecond}
	// after the last step: the caller should see a finished screen.
	paceEnd = pace{react: 350 * time.Millisecond, quiet: 150 * time.Millisecond, longest: 3 * time.Second}
)

// settle waits until the screen has reacted to an action and stopped
// changing. m holds the look taken before the action.
func settle(ctx context.Context, m *motion, look func() (*thumb, error), p pace) {
	start := time.Now()
	var changed time.Time
	for {
		t, err := look()
		if err != nil { // the screen cannot be captured now: just give it time
			sleep(ctx, p.react)
			return
		}
		now := time.Now()
		if m.see(t) {
			changed = now
		}
		switch {
		case now.Sub(start) >= p.longest,
			changed.IsZero() && now.Sub(start) >= p.react,
			!changed.IsZero() && now.Sub(changed) >= p.quiet:
			return
		}
		if !sleep(ctx, settlePoll) {
			return
		}
	}
}

// sleep waits for d; false means ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
