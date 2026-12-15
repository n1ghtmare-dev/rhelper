package desktop

import "testing"

// RF5: three 1920x2160-ish monitors, the left one at negative x, frame shrunk
// to 1600 px on the long side.
func TestMapperScale(t *testing.T) {
	m := Mapper{OriginX: -1920, OriginY: 0, Width: 5760, Height: 2160, Scale: 1600.0 / 5760.0}
	if x, y := m.ToScreen(800, 300); x != 960 || y != 1080 {
		t.Fatalf("ToScreen(800,300) = (%d,%d), want (960,1080)", x, y)
	}
	if x, y := m.ToScreen(0, 0); x != -1920 || y != 0 {
		t.Fatalf("ToScreen(0,0) = (%d,%d), want (-1920,0)", x, y)
	}
	// Beyond the picture: clamped to the captured area.
	if x, y := m.ToScreen(5000, -7); x != -1920+5760-1 || y != 0 {
		t.Fatalf("ToScreen(5000,-7) = (%d,%d), want clamped (%d,0)", x, y, -1920+5760-1)
	}
	// Unscaled (150% DPI laptop, process is DPI-aware so pixels are physical).
	u := Mapper{OriginX: 0, OriginY: 0, Width: 1500, Height: 1000, Scale: 1}
	if x, y := u.ToScreen(1499, 999); x != 1499 || y != 999 {
		t.Fatalf("unscaled ToScreen = (%d,%d)", x, y)
	}
}

func TestFit(t *testing.T) {
	for _, c := range []struct {
		w, h, max int
		ow, oh    int
		scale     float64
	}{
		{5760, 2160, 1600, 1600, 600, 1600.0 / 5760.0},
		{1280, 720, 1600, 1280, 720, 1},
		{2160, 3840, 1600, 900, 1600, 1600.0 / 3840.0},
		{1000, 1000, 0, 1000, 1000, 1},
	} {
		ow, oh, s := Fit(c.w, c.h, c.max)
		if ow != c.ow || oh != c.oh || s != c.scale {
			t.Errorf("Fit(%d,%d,%d) = %d,%d,%v want %d,%d,%v", c.w, c.h, c.max, ow, oh, s, c.ow, c.oh, c.scale)
		}
	}
}

func TestNormalizeAbs(t *testing.T) {
	// Virtual desktop from -1920, 5760 wide.
	if n := NormalizeAbs(-1920, -1920, 5760); n != 0 {
		t.Fatalf("left edge -> %d", n)
	}
	if n := NormalizeAbs(-1920+5759, -1920, 5760); n != 65535 {
		t.Fatalf("right edge -> %d", n)
	}
	if n := NormalizeAbs(960, -1920, 5760); n != (960+1920)*65535/5759 {
		t.Fatalf("middle -> %d", n)
	}
	if n := NormalizeAbs(5, 0, 1); n != 0 {
		t.Fatalf("degenerate width -> %d", n)
	}
}
