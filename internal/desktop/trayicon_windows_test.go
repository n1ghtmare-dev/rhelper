package desktop

import (
	"bufio"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestTrayIconChild is a helper with a tray for TestTrayIconsDoNotPileUp:
// it logs like the real one and closes the tray when its stdin closes.
func TestTrayIconChild(t *testing.T) {
	dir := os.Getenv("RH_TRAY_CHILD")
	if dir == "" {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, HelperLog), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(f, nil)))
	tr := newTray(filepath.Join(dir, "agent.log"))
	gone := make(chan error, 1)
	go func() {
		os.Stdin.Read(make([]byte, 1))
		gone <- nil
	}()
	go func() {
		for !tr.ready.Load() {
			time.Sleep(20 * time.Millisecond)
		}
		fmt.Println("ready")
	}()
	runtime.LockOSThread() // the tray's window belongs to this thread
	tr.run(gone)
	f.Close()
	os.Exit(0)
}

// iconShown asks Explorer whether hwnd has a tray icon.
func iconShown(hwnd uintptr) bool {
	id := struct {
		Size uint32
		Wnd  uintptr
		ID   uint32
		GUID windows.GUID
	}{Wnd: hwnd, ID: systrayIconID}
	id.Size = uint32(unsafe.Sizeof(id))
	var r [4]int32
	hr, _, _ := windows.NewLazySystemDLL("shell32.dll").NewProc("Shell_NotifyIconGetRect").Call(uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&r)))
	return int32(hr) >= 0 // S_FALSE: in the overflow area
}

// A helper that is told to go takes its icon along; the icon of a killed one
// goes when the next helper starts.
func TestTrayIconsDoNotPileUp(t *testing.T) {
	if os.Getenv("RH_LIVE_TRAY") == "" && os.Getenv("RH_LIVE_DESKTOP") == "" {
		t.Skip("set RH_LIVE_TRAY=1 to let the test show tray icons")
	}
	if !taskbarExists() {
		t.Skip("no taskbar in this session")
	}
	dir := t.TempDir()
	start := func() (stop func(kill bool), hwnd uintptr) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestTrayIconChild$")
		cmd.Env = append(os.Environ(), "RH_TRAY_CHILD="+dir)
		in, _ := cmd.StdinPipe()
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill() })
		if l, err := bufio.NewReader(out).ReadString('\n'); err != nil {
			t.Fatalf("child: %q %v", l, err)
		}
		for i := 0; ; i++ { // logged just after "ready"
			b, _ := os.ReadFile(filepath.Join(dir, HelperLog))
			if w := trayWindows(string(b)); len(w) > 0 && windows.IsWindow(windows.HWND(w[len(w)-1])) {
				hwnd = w[len(w)-1]
				break
			}
			if i == 100 {
				t.Fatalf("no tray window in the log: %s", b)
			}
			time.Sleep(50 * time.Millisecond)
		}
		return func(kill bool) {
			if kill {
				cmd.Process.Kill()
			} else {
				in.Close()
			}
			cmd.Wait()
		}, hwnd
	}
	expect := func(hwnd uintptr, want bool, what string) {
		t.Helper()
		for i := 0; iconShown(hwnd) != want; i++ {
			if i == 100 {
				t.Fatalf("%s: icon shown = %v", what, !want)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	stop, first := start()
	expect(first, true, "running")
	stop(false)
	expect(first, false, "told to exit")

	stop, second := start()
	expect(second, true, "running")
	stop(true)
	if !iconShown(second) {
		t.Log("this Windows removes the icon of a killed process by itself")
	}
	stop, third := start()
	expect(second, false, "killed, then a new helper")
	expect(third, true, "the new helper")
	stop(false)
	expect(third, false, "the new helper told to exit")
}
