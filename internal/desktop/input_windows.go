package desktop

import (
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                            = windows.NewLazySystemDLL("user32.dll")
	procSendInput                     = user32.NewProc("SendInput")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procMapVirtualKeyW                = user32.NewProc("MapVirtualKeyW")
	procOpenInputDesktop              = user32.NewProc("OpenInputDesktop")
	procSetThreadDesktop              = user32.NewProc("SetThreadDesktop")
	procGetThreadDesktop              = user32.NewProc("GetThreadDesktop")
	procCloseDesktop                  = user32.NewProc("CloseDesktop")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	shcore                            = windows.NewLazySystemDLL("shcore.dll")
	procSetProcessDpiAwareness        = shcore.NewProc("SetProcessDpiAwareness")
	sas                               = windows.NewLazySystemDLL("sas.dll")
	procSendSAS                       = sas.NewProc("SendSAS")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseeventfMove        = 0x0001
	mouseeventfLeftDown    = 0x0002
	mouseeventfLeftUp      = 0x0004
	mouseeventfRightDown   = 0x0008
	mouseeventfRightUp     = 0x0010
	mouseeventfMiddleDown  = 0x0020
	mouseeventfMiddleUp    = 0x0040
	mouseeventfWheel       = 0x0800
	mouseeventfVirtualDesk = 0x4000
	mouseeventfAbsolute    = 0x8000
	wheelDelta             = 120

	keyeventfExtendedKey = 0x0001
	keyeventfKeyUp       = 0x0002
	keyeventfUnicode     = 0x0004

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79

	desktopMaximumAllowed = 0x02000000
)

// mouseInput / keybdInput mirror MOUSEINPUT / KEYBDINPUT; input mirrors INPUT
// (the union is as large as MOUSEINPUT, its biggest member; Go adds the same
// padding after typ as C does: 40 bytes on 64-bit, 28 on 32-bit).
type mouseInput struct {
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	extraInfo uintptr
}

type keybdInput struct {
	vk        uint16
	scan      uint16
	flags     uint32
	time      uint32
	extraInfo uintptr
}

type input struct {
	typ uint32
	mi  mouseInput
}

func mouseEvent(dx, dy int32, data, flags uint32) input {
	return input{typ: inputMouse, mi: mouseInput{dx: dx, dy: dy, mouseData: data, flags: flags}}
}

func keyEvent(vk, scan uint16, flags uint32) input {
	in := input{typ: inputKeyboard}
	*(*keybdInput)(unsafe.Pointer(&in.mi)) = keybdInput{vk: vk, scan: scan, flags: flags}
	return in
}

// setDPIAware makes the process per-monitor DPI aware so that capture and
// input use physical pixels; it must run before any capture.
func setDPIAware() {
	if procSetProcessDpiAwarenessContext.Find() == nil {
		// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (HANDLE)-4 (Windows 10 1703+).
		if r, _, _ := procSetProcessDpiAwarenessContext.Call(^uintptr(3)); r != 0 {
			return
		}
	}
	if procSetProcessDpiAwareness.Find() == nil {
		// PROCESS_PER_MONITOR_DPI_AWARE = 2 (Windows 8.1+, Server 2016).
		if r, _, _ := procSetProcessDpiAwareness.Call(2); r == 0 {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		procSetProcessDPIAware.Call()
	}
}

// onInputDesktop runs fn on a locked OS thread attached to the current input
// desktop (Default, Winlogon for the lock screen / secure UAC, ...), so that
// capture and input reach whatever the user sees.
func onInputDesktop(fn func() error) error {
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		restored := true
		defer func() {
			// A thread that could not be put back on its desktop stays locked
			// and is discarded with this goroutine.
			if restored {
				runtime.UnlockOSThread()
			}
		}()
		hdesk, _, oerr := procOpenInputDesktop.Call(0, 0, desktopMaximumAllowed)
		if hdesk != 0 {
			orig, _, _ := procGetThreadDesktop.Call(uintptr(windows.GetCurrentThreadId()))
			if r, _, serr := procSetThreadDesktop.Call(hdesk); r != 0 {
				lastDesktopErr.Store("") // log the next failure again
				defer func() {
					if r, _, rerr := procSetThreadDesktop.Call(orig); r != 0 {
						procCloseDesktop.Call(hdesk)
					} else {
						restored = false
						desktopWarn("SetThreadDesktop(restore)", rerr)
					}
				}()
			} else {
				procCloseDesktop.Call(hdesk)
				desktopWarn("SetThreadDesktop", serr)
			}
		} else {
			desktopWarn("OpenInputDesktop", oerr)
		}
		done <- fn()
	}()
	return <-done
}

// lastDesktopErr dedups desktopWarn: a lasting failure (e.g. on every call
// while the secure desktop is up) is logged once, not per operation.
var lastDesktopErr atomic.Value

// desktopWarn logs a failure to switch to the input desktop: capture and
// input then go to the helper's own desktop, which may not be the one the
// user sees.
func desktopWarn(call string, err error) {
	msg := call + ": " + fmt.Sprint(err)
	if prev, _ := lastDesktopErr.Swap(msg).(string); prev == msg {
		return
	}
	slog.Warn("cannot switch to the input desktop", "call", call, "err", err)
}

func metric(i int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(i))
	return int(int32(r))
}

func sendInputs(ins []input) error {
	if len(ins) == 0 {
		return nil
	}
	n, _, err := procSendInput.Call(uintptr(len(ins)), uintptr(unsafe.Pointer(&ins[0])), unsafe.Sizeof(ins[0]))
	if n == 0 && err == windows.ERROR_ACCESS_DENIED {
		return errNoInput
	}
	if int(n) != len(ins) {
		return fmt.Errorf("SendInput: отправлено %d из %d событий: %v", n, len(ins), err)
	}
	return nil
}

// winBackend is the Windows Backend: GDI capture, SendInput, SendSAS.
type winBackend struct{}

func (winBackend) Mouse(action string, x, y, dy int, move bool) error {
	var buttons []input
	click := func(down, up uint32) { buttons = append(buttons, mouseEvent(0, 0, 0, down), mouseEvent(0, 0, 0, up)) }
	switch action {
	case "move":
	case "click":
		click(mouseeventfLeftDown, mouseeventfLeftUp)
	case "double":
		click(mouseeventfLeftDown, mouseeventfLeftUp)
		click(mouseeventfLeftDown, mouseeventfLeftUp)
	case "right":
		click(mouseeventfRightDown, mouseeventfRightUp)
	case "middle":
		click(mouseeventfMiddleDown, mouseeventfMiddleUp)
	case "down":
		buttons = append(buttons, mouseEvent(0, 0, 0, mouseeventfLeftDown))
	case "up":
		buttons = append(buttons, mouseEvent(0, 0, 0, mouseeventfLeftUp))
	case "scroll":
		if dy != 0 {
			// Positive dy scrolls up (away from the user), as WHEEL_DELTA does.
			buttons = append(buttons, mouseEvent(0, 0, uint32(int32(dy*wheelDelta)), mouseeventfWheel))
		}
	default:
		return fmt.Errorf("неизвестное действие мыши %q", action)
	}
	return onInputDesktop(func() error {
		if move {
			vx, vy := metric(smXVirtualScreen), metric(smYVirtualScreen)
			vw, vh := metric(smCXVirtualScreen), metric(smCYVirtualScreen)
			nx, ny := NormalizeAbs(x, vx, vw), NormalizeAbs(y, vy, vh)
			if err := sendInputs([]input{mouseEvent(nx, ny, 0, mouseeventfMove|mouseeventfAbsolute|mouseeventfVirtualDesk)}); err != nil {
				return err
			}
			if len(buttons) > 0 {
				time.Sleep(30 * time.Millisecond) // let the target see the hover first
			}
		}
		return sendInputs(buttons)
	})
}

func scanCode(vk uint16) uint16 {
	r, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0) // MAPVK_VK_TO_VSC
	return uint16(r)
}

func (winBackend) Keys(vks []uint16) error {
	ins := make([]input, 0, 2*len(vks))
	flags := func(vk uint16) uint32 {
		if isExtendedKey(vk) {
			return keyeventfExtendedKey
		}
		return 0
	}
	for _, vk := range vks {
		ins = append(ins, keyEvent(vk, scanCode(vk), flags(vk)))
	}
	for i := len(vks) - 1; i >= 0; i-- {
		vk := vks[i]
		ins = append(ins, keyEvent(vk, scanCode(vk), flags(vk)|keyeventfKeyUp))
	}
	return onInputDesktop(func() error { return sendInputs(ins) })
}

// textChunk: characters per SendInput call, so long texts are not dropped by
// slow targets.
const textChunk = 64

func (winBackend) Text(s string) error {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var ins []input
	for _, u := range utf16.Encode([]rune(s)) {
		switch u {
		case '\n', '\r':
			ins = append(ins, keyEvent(VK_RETURN, scanCode(VK_RETURN), 0), keyEvent(VK_RETURN, scanCode(VK_RETURN), keyeventfKeyUp))
		case '\t':
			ins = append(ins, keyEvent(VK_TAB, scanCode(VK_TAB), 0), keyEvent(VK_TAB, scanCode(VK_TAB), keyeventfKeyUp))
		default:
			ins = append(ins, keyEvent(0, u, keyeventfUnicode), keyEvent(0, u, keyeventfUnicode|keyeventfKeyUp))
		}
	}
	return onInputDesktop(func() error {
		for len(ins) > 0 {
			k := min(len(ins), 2*textChunk)
			if err := sendInputs(ins[:k]); err != nil {
				return err
			}
			ins = ins[k:]
			if len(ins) > 0 {
				time.Sleep(10 * time.Millisecond)
			}
		}
		return nil
	})
}

func (winBackend) SAS() error {
	if err := procSendSAS.Find(); err != nil {
		return fmt.Errorf("Ctrl+Alt+Del недоступен (sas.dll): %w", err)
	}
	// AsUser = FALSE: the helper runs as LocalSystem. Needs the policy
	// SoftwareSASGeneration (set by the installer).
	procSendSAS.Call(0)
	return nil
}
