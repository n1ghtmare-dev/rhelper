package desktop

import (
	"errors"
	"fmt"
	"image"
	"path/filepath"
	"unsafe"

	"github.com/kbinani/screenshot"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"golang.org/x/sys/windows"
)

var (
	gdi32                      = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi                     = windows.NewLazySystemDLL("dwmapi.dll")
	kernel32                   = windows.NewLazySystemDLL("kernel32.dll")
	procGetDC                  = user32.NewProc("GetDC")
	procReleaseDC              = user32.NewProc("ReleaseDC")
	procPrintWindow            = user32.NewProc("PrintWindow")
	procGetWindow              = user32.NewProc("GetWindow")
	procGetTopWindow           = user32.NewProc("GetTopWindow")
	procGetWindowTextW         = user32.NewProc("GetWindowTextW")
	procIsIconic               = user32.NewProc("IsIconic")
	procShowWindow             = user32.NewProc("ShowWindow")
	procBringWindowToTop       = user32.NewProc("BringWindowToTop")
	procSetForegroundWindow    = user32.NewProc("SetForegroundWindow")
	procAttachThreadInput      = user32.NewProc("AttachThreadInput")
	procGetWindowLongW         = user32.NewProc("GetWindowLongW")
	procGetWindowRect          = user32.NewProc("GetWindowRect")
	procGetCursorPos           = user32.NewProc("GetCursorPos")
	procMonitorFromWindow      = user32.NewProc("MonitorFromWindow")
	procGetMonitorInfoW        = user32.NewProc("GetMonitorInfoW")
	procCreateCompatibleDC     = gdi32.NewProc("CreateCompatibleDC")
	procDeleteDC               = gdi32.NewProc("DeleteDC")
	procCreateDIBSection       = gdi32.NewProc("CreateDIBSection")
	procSelectObject           = gdi32.NewProc("SelectObject")
	procDeleteObject           = gdi32.NewProc("DeleteObject")
	procStretchBlt             = gdi32.NewProc("StretchBlt")
	procSetStretchBltMode      = gdi32.NewProc("SetStretchBltMode")
	procGdiFlush               = gdi32.NewProc("GdiFlush")
	procDwmGetWindowAttribute  = dwmapi.NewProc("DwmGetWindowAttribute")
	procQueryFullProcessImageW = kernel32.NewProc("QueryFullProcessImageNameW")
)

const (
	gwHwndNext       = 2
	gwOwner          = 4
	gwlExStyle       = ^uintptr(19) // -20
	wsExToolWindow   = 0x00000080
	wsExNoActivate   = 0x08000000
	swRestore        = 9
	dwmwaCloaked     = 14
	monitorNearest   = 2
	srcCopy          = 0x00CC0020
	colorOnColor     = 3
	pwRenderFull     = 2
	maxWindowsWalked = 3000
)

// Area implements actBackend.
func (winBackend) Area(display int) (r image.Rectangle, err error) {
	err = onInputDesktop(func() error {
		n := screenshot.NumActiveDisplays()
		if n == 0 {
			return errors.New("нет активных мониторов")
		}
		switch {
		case display == proto.DisplayActive:
			type monitorInfo struct {
				size          uint32
				monitor, work windows.Rect
				flags         uint32
			}
			mi := monitorInfo{}
			mi.size = uint32(unsafe.Sizeof(mi))
			mon, _, _ := procMonitorFromWindow.Call(uintptr(frontWindow()), monitorNearest)
			if ok, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); ok != 0 {
				m := mi.monitor
				r = image.Rect(int(m.Left), int(m.Top), int(m.Right), int(m.Bottom))
				return nil
			}
			r = screenshot.GetDisplayBounds(0)
		case display < 0:
			for i := range n {
				r = r.Union(screenshot.GetDisplayBounds(i))
			}
		case display >= n:
			return fmt.Errorf("монитор %d не найден: мониторов %d (номера с 0, -1 — все)", display, n)
		default:
			r = screenshot.GetDisplayBounds(display)
		}
		return nil
	})
	if err == nil && r.Empty() {
		err = errors.New("пустая область экрана")
	}
	return r, err
}

// FrontRect implements actBackend.
func (winBackend) FrontRect() (r image.Rectangle) {
	_ = onInputDesktop(func() error {
		if w := frontWindow(); w != 0 {
			r = windowRect(w)
		}
		return nil
	})
	return r
}

// CaptureArea implements actBackend. A session whose screen is not drawn (a
// minimised RDP window) cannot be copied; its windows can still draw
// themselves, so then the active window alone is shown on black.
func (winBackend) CaptureArea(r image.Rectangle) (img *image.RGBA, err error) {
	err = onInputDesktop(func() error {
		var cerr error
		if img, cerr = screenshot.CaptureRect(r); cerr == nil {
			return nil
		}
		if img = printWindows(r); img != nil {
			return nil
		}
		return fmt.Errorf("экран сейчас не отрисовывается (свёрнутое окно RDP?): %w", cerr)
	})
	return img, err
}

// bitmap is a 32-bit top-down picture GDI can draw on.
type bitmap struct {
	w, h     int
	dc, hbmp uintptr
	old      uintptr
	pix      []byte // BGRx
}

func newBitmap(w, h int) (*bitmap, error) {
	type header struct {
		size                 uint32
		width, height        int32
		planes, bits         uint16
		compression, imgSize uint32
		xppm, yppm           int32
		used, important      uint32
		_                    [4]byte
	}
	hd := header{size: 40, width: int32(w), height: int32(-h), planes: 1, bits: 32}
	b := &bitmap{w: w, h: h}
	b.dc, _, _ = procCreateCompatibleDC.Call(0)
	if b.dc == 0 {
		return nil, errors.New("CreateCompatibleDC failed")
	}
	var bits *byte
	b.hbmp, _, _ = procCreateDIBSection.Call(b.dc, uintptr(unsafe.Pointer(&hd)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if b.hbmp == 0 || bits == nil {
		procDeleteDC.Call(b.dc)
		return nil, errors.New("CreateDIBSection failed")
	}
	b.old, _, _ = procSelectObject.Call(b.dc, b.hbmp)
	b.pix = unsafe.Slice(bits, w*h*4)
	return b, nil
}

func (b *bitmap) free() {
	procSelectObject.Call(b.dc, b.old)
	procDeleteObject.Call(b.hbmp)
	procDeleteDC.Call(b.dc)
}

// Thumb implements actBackend.
func (winBackend) Thumb(r image.Rectangle) (t *thumb, err error) {
	w, h, _ := Fit(r.Dx(), r.Dy(), thumbSide)
	err = onInputDesktop(func() error {
		b, err := newBitmap(w, h)
		if err != nil {
			return err
		}
		defer b.free()
		screen, _, _ := procGetDC.Call(0)
		if screen == 0 {
			return errors.New("GetDC failed")
		}
		defer procReleaseDC.Call(0, screen)
		procSetStretchBltMode.Call(b.dc, colorOnColor)
		if ok, _, _ := procStretchBlt.Call(b.dc, 0, 0, uintptr(w), uintptr(h), screen, uintptr(r.Min.X), uintptr(r.Min.Y), uintptr(r.Dx()), uintptr(r.Dy()), srcCopy); ok == 0 {
			return errors.New("StretchBlt failed")
		}
		procGdiFlush.Call()
		t = &thumb{w: w, h: h, pix: make([]byte, w*h)}
		for i := range t.pix {
			p := b.pix[i*4 : i*4+3]
			t.pix[i] = byte((int(p[0]) + 2*int(p[1]) + int(p[2])) / 4)
		}
		return nil
	})
	return t, err
}

// printWindows draws the active window and its popups into a picture of r.
func printWindows(r image.Rectangle) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, r.Dx(), r.Dy()))
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	drawn := false
	wins := frontWindows()
	for i := len(wins) - 1; i >= 0; i-- { // back to front
		wr := windowRect(wins[i])
		if wr.Empty() || wr.Dx() > 16384 || wr.Dy() > 16384 {
			continue
		}
		b, err := newBitmap(wr.Dx(), wr.Dy())
		if err != nil {
			continue
		}
		if ok, _, _ := procPrintWindow.Call(uintptr(wins[i]), b.dc, pwRenderFull); ok != 0 {
			procGdiFlush.Call()
			drawn = true
			vis := wr.Intersect(r)
			for y := vis.Min.Y; y < vis.Max.Y; y++ {
				src := b.pix[((y-wr.Min.Y)*b.w+vis.Min.X-wr.Min.X)*4:]
				dst := img.Pix[img.PixOffset(vis.Min.X-r.Min.X, y-r.Min.Y):]
				for x := range vis.Dx() {
					dst[x*4], dst[x*4+1], dst[x*4+2] = src[x*4+2], src[x*4+1], src[x*4]
				}
			}
		}
		b.free()
	}
	if !drawn {
		return nil
	}
	return img
}

func windowRect(w windows.HWND) image.Rectangle {
	var r windows.Rect
	if ok, _, _ := procGetWindowRect.Call(uintptr(w), uintptr(unsafe.Pointer(&r))); ok == 0 {
		return image.Rectangle{}
	}
	return image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom))
}

// shown: visible, not minimised and not cloaked (suspended store apps and
// windows on other virtual desktops are "visible" but cloaked).
func shown(w windows.HWND) bool {
	if !windows.IsWindowVisible(w) {
		return false
	}
	var cloaked uint32
	procDwmGetWindowAttribute.Call(uintptr(w), dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), 4)
	return cloaked == 0
}

// eachWindow walks the top-level windows front to back until f says stop.
func eachWindow(f func(w windows.HWND) bool) {
	w, _, _ := procGetTopWindow.Call(0)
	for i := 0; w != 0 && i < maxWindowsWalked; i++ {
		if !f(windows.HWND(w)) {
			return
		}
		w, _, _ = procGetWindow.Call(w, gwHwndNext)
	}
}

func windowPID(w windows.HWND) uint32 {
	var pid uint32
	_, _ = windows.GetWindowThreadProcessId(w, &pid)
	return pid
}

// frontWindows returns the popups above the active window that belong to it
// (menus, drop-down lists, tooltips are windows of their own) and then the
// window itself. Call it on the input desktop.
func frontWindows() []windows.HWND {
	fg := frontWindow()
	if fg == 0 {
		return nil
	}
	pid := windowPID(fg)
	var out []windows.HWND
	eachWindow(func(w windows.HWND) bool {
		if w == fg {
			return false // the rest is behind it
		}
		if windowPID(w) == pid && shown(w) && len(out) < 4 {
			if r := windowRect(w); r.Dx() > 8 && r.Dy() > 8 {
				out = append(out, w)
			}
		}
		return true
	})
	return append(out, fg)
}

// frontWindow is the active window. A session nobody is connected to (closed
// or minimised RDP) has none, but its windows still work: then it is the
// topmost application window.
func frontWindow() windows.HWND {
	if fg := windows.GetForegroundWindow(); fg != 0 {
		return fg
	}
	var top windows.HWND
	eachWindow(func(w windows.HWND) bool {
		if appWindow(w) && windowTitle(w) != "" {
			top = w
		}
		return top == 0
	})
	return top
}

// appWindow: w is a window the taskbar would show.
func appWindow(w windows.HWND) bool {
	ex, _, _ := procGetWindowLongW.Call(uintptr(w), gwlExStyle)
	owner, _, _ := procGetWindow.Call(uintptr(w), gwOwner)
	return ex&(wsExToolWindow|wsExNoActivate) == 0 && owner == 0 && shown(w)
}

func windowTitle(w windows.HWND) string {
	buf := make([]uint16, 512)
	n, _, _ := procGetWindowTextW.Call(uintptr(w), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf[:n])
}

func processName(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if ok, _, _ := procQueryFullProcessImageW.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); ok == 0 {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:n]))
}

// Windows implements actBackend: what the taskbar would show.
func (winBackend) Windows() []window {
	var out []window
	_ = onInputDesktop(func() error {
		fg := frontWindow()
		eachWindow(func(w windows.HWND) bool {
			if w != fg && !appWindow(w) {
				return true
			}
			title := windowTitle(w)
			if title == "" && w != fg {
				return true
			}
			out = append(out, window{id: uintptr(w), Title: title, App: processName(windowPID(w)), Active: w == fg})
			return true
		})
		return nil
	})
	return out
}

// Activate implements actBackend. Windows lets only the process with the
// last input change the active window, hence joining the input queue of the
// window that has it.
func (winBackend) Activate(w window) error {
	return onInputDesktop(func() error {
		if ic, _, _ := procIsIconic.Call(w.id); ic != 0 {
			procShowWindow.Call(w.id, swRestore)
		}
		is := func() bool { return uintptr(frontWindow()) == w.id }
		if is() {
			return nil
		}
		me := uintptr(windows.GetCurrentThreadId())
		var pid uint32
		fg, _ := windows.GetWindowThreadProcessId(windows.GetForegroundWindow(), &pid)
		joined := uintptr(0)
		if fg != 0 && uintptr(fg) != me {
			joined, _, _ = procAttachThreadInput.Call(me, uintptr(fg), 1)
		}
		procBringWindowToTop.Call(w.id)
		procSetForegroundWindow.Call(w.id)
		if joined != 0 {
			procAttachThreadInput.Call(me, uintptr(fg), 0)
		}
		if is() {
			return nil
		}
		// An input event of our own gives the right as well. A lone Ctrl does
		// nothing in any application, unlike the usual Alt, which opens menus.
		_ = sendInputs([]input{keyEvent(VK_CONTROL, scanCode(VK_CONTROL), 0), keyEvent(VK_CONTROL, scanCode(VK_CONTROL), keyeventfKeyUp)})
		procSetForegroundWindow.Call(w.id)
		if !is() {
			return fmt.Errorf("Windows не дала вывести окно %q вперёд", w.Title)
		}
		return nil
	})
}

// Pointer implements actBackend.
func (winBackend) Pointer() (p image.Point, ok bool) {
	_ = onInputDesktop(func() error {
		var pt struct{ x, y int32 }
		r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
		p, ok = image.Pt(int(pt.x), int(pt.y)), r != 0
		return nil
	})
	return p, ok
}
