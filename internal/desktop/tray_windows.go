package desktop

import (
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"fyne.io/systray"
	"golang.org/x/sys/windows"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

//go:embed icon.ico
var iconIdle []byte

//go:embed icon_busy.ico
var iconBusy []byte

var (
	shell32                       = windows.NewLazySystemDLL("shell32.dll")
	procShellNotifyIconW          = shell32.NewProc("Shell_NotifyIconW")
	procFindWindowExW             = user32.NewProc("FindWindowExW")
	procGetWindowThreadProcessId  = user32.NewProc("GetWindowThreadProcessId")
	procChangeWindowMessageFilter = user32.NewProc("ChangeWindowMessageFilterEx")
	procRegisterWindowMessageW    = user32.NewProc("RegisterWindowMessageW")
)

// fyne.io/systray internals the tray relies on (v1.12.x): its hidden window
// class, the notification icon ID and the callback message.
const (
	systrayClass    = "SystrayClass"
	systrayIconID   = 100
	systrayCallback = 0x0400 + 1 // WM_USER+1
)

// tray is the notification-area icon of the desktop helper. The helper runs
// as SYSTEM in the user's session; everything it opens for the user (the log
// in Notepad) is started with the session user's own token.
type tray struct {
	helper   *Helper
	agentLog string

	mu      sync.Mutex
	latest  proto.Event
	changed chan struct{}
	ready   atomic.Bool
	hwnd    windows.Handle

	idlePath, busyPath string
	dialog             atomic.Bool // a MessageBox is open
}

func newTray(agentLog string) *tray {
	return &tray{agentLog: agentLog, changed: make(chan struct{}, 1)}
}

// state receives proto.EventState from the service (pipe read goroutine).
func (t *tray) state(ev proto.Event) {
	if ev.Event != proto.EventState {
		return
	}
	t.mu.Lock()
	t.latest = ev
	t.mu.Unlock()
	select {
	case t.changed <- struct{}{}:
	default:
	}
}

// run shows the tray on the calling goroutine (the main one: fyne.io/systray
// locks it to the main OS thread) until the pipe to the service closes
// (serveErr), and returns the serve error. Desktop operations are served
// meanwhile, with or without the tray: it waits for Explorer's taskbar first
// (the helper may start before Explorer at logon).
func (t *tray) run(serveErr <-chan error) error {
	for !taskbarExists() {
		select {
		case err := <-serveErr:
			return err
		case <-time.After(2 * time.Second):
		}
	}
	t.writeIcons()
	result := make(chan error, 1)
	go func() {
		err := <-serveErr
		result <- err
		// systray.Quit before the tray is up would be lost; give it a moment,
		// then leave without it.
		for i := 0; i < 50 && !t.ready.Load(); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if !t.ready.Load() {
			slog.Error("tray never became ready, exiting", "err", err)
			os.Exit(1)
		}
		systray.Quit()
	}()
	systray.Run(t.onReady, nil)
	return <-result
}

func taskbarExists() bool {
	cls, _ := windows.UTF16PtrFromString("Shell_TrayWnd")
	h, _, _ := procFindWindowExW.Call(0, 0, uintptr(unsafe.Pointer(cls)), 0)
	return h != 0
}

// writeIcons puts the embedded icons next to the log, in the protected data
// directory. fyne.io/systray would otherwise write them to %TEMP%
// (C:\Windows\Temp for SYSTEM) under a predictable name that any user could
// pre-create with a crafted icon.
func (t *tray) writeIcons() {
	if t.agentLog == "" {
		return
	}
	dir := filepath.Dir(t.agentLog)
	for _, f := range []struct {
		path *string
		name string
		data []byte
	}{{&t.idlePath, "tray-idle.ico", iconIdle}, {&t.busyPath, "tray-busy.ico", iconBusy}} {
		p := filepath.Join(dir, f.name)
		if err := os.WriteFile(p, f.data, 0o644); err != nil {
			slog.Warn("cannot write tray icon", "path", p, "err", err)
			continue
		}
		*f.path = p
	}
}

func (t *tray) setIcon(busy bool) {
	p := t.idlePath
	if busy {
		p = t.busyPath
	}
	if p == "" {
		return
	}
	if err := systray.SetIconFromFilePath(p); err != nil {
		slog.Warn("cannot set tray icon", "err", err)
	}
}

func (t *tray) onReady() {
	t.hwnd = findSystrayWindow()
	allowShellMessages(t.hwnd)

	var model trayModel
	view, _ := model.apply(proto.Event{Event: proto.EventState}, time.Now())
	mTitle := systray.AddMenuItem(view.Title, "")
	mTitle.Disable()
	mStatus := systray.AddMenuItem(view.Status, "")
	mStatus.Disable()
	systray.AddSeparator()
	mPause := systray.AddMenuItem(menuPause, "")
	mHour := mPause.AddSubMenuItem(menuPauseHour, "")
	mRestart := mPause.AddSubMenuItem(menuPauseRestart, "")
	mResume := mPause.AddSubMenuItem(menuResume, "")
	mResume.Disable()
	mLog := systray.AddMenuItem(menuOpenLog, "")
	systray.AddSeparator()
	mExit := systray.AddMenuItem(menuExit, "")
	mUninstall := systray.AddMenuItem(menuUninstall, "")
	t.setIcon(false)
	systray.SetTooltip(view.Title + ": " + view.Status)
	t.ready.Store(true)
	slog.Info("tray ready", "hwnd", t.hwnd)

	shown := view
	render := func(v TrayView) {
		if v.Title != shown.Title {
			mTitle.SetTitle(v.Title)
		}
		if v.Status != shown.Status {
			mStatus.SetTitle(v.Status)
		}
		if v.Busy != shown.Busy {
			t.setIcon(v.Busy)
		}
		if v.Paused != shown.Paused {
			if v.Paused {
				mResume.Enable()
			} else {
				mResume.Disable()
			}
		}
		if v.Title != shown.Title || v.Status != shown.Status {
			systray.SetTooltip(v.Title + ": " + v.Status)
		}
		shown = v
	}
	go func() {
		for {
			select {
			case <-t.changed:
				t.mu.Lock()
				ev := t.latest
				t.mu.Unlock()
				v, toast := model.apply(ev, time.Now())
				render(v)
				if toast {
					if err := t.balloon(trayApp, ToastText); err != nil {
						slog.Warn("cannot show notification", "err", err)
					}
				}
			case <-mHour.ClickedCh:
				t.send(pauseHourEvent(time.Now()))
			case <-mRestart.ClickedCh:
				t.send(pauseUntilRestartEvent())
			case <-mResume.ClickedCh:
				t.send(resumeEvent())
			case <-mLog.ClickedCh:
				go func() {
					if err := openLogForUser(t.agentLog); err != nil {
						slog.Error("open log", "err", err)
						t.message("Не удалось открыть журнал: "+err.Error(), mbIconError)
					}
				}()
			case <-mExit.ClickedCh:
				t.send(proto.Event{Event: proto.EventExit})
			case <-mUninstall.ClickedCh:
				go t.uninstall()
			}
		}
	}()
}

func (t *tray) send(ev proto.Event) {
	if t.helper == nil {
		return
	}
	if err := t.helper.Send(ev); err != nil {
		slog.Error("cannot send tray request to the service", "event", ev.Event, "err", err)
		go t.message("Служба RHelper не отвечает: "+err.Error(), mbIconError)
		return
	}
	slog.Info("tray request sent", "event", ev.Event)
}

// uninstall: confirm, check that the session user is an administrator (the
// spec: only an admin may remove RHelper), then ask the service to run
// "rh-agent service-uninstall". The helper runs as SYSTEM, so a ShellExecute
// "runas" from here would not show a UAC prompt to the user; the session
// user's token is checked instead.
func (t *tray) uninstall() {
	if !t.dialog.CompareAndSwap(false, true) {
		return
	}
	defer t.dialog.Store(false)
	if messageBox(uninstallQuestion, mbYesNo|mbIconWarning|mbDefButton2) != idYes {
		return
	}
	admin, err := sessionUserIsAdmin()
	if err != nil {
		slog.Error("admin check failed", "err", err)
		messageBox("Не удалось проверить права пользователя: "+err.Error(), mbIconError)
		return
	}
	if !admin {
		slog.Warn("uninstall refused: session user is not an administrator")
		messageBox(uninstallAdmin, mbIconWarning)
		return
	}
	slog.Info("uninstall confirmed by an administrator")
	t.send(proto.Event{Event: proto.EventUninstall})
}

func (t *tray) message(text string, icon uint32) {
	if !t.dialog.CompareAndSwap(false, true) {
		return
	}
	defer t.dialog.Store(false)
	messageBox(text, icon)
}

// MessageBox flags and results.
const (
	mbYesNo       = 0x00000004
	mbIconError   = 0x00000010
	mbIconWarning = 0x00000030
	mbDefButton2  = 0x00000100
	mbSetFg       = 0x00010000
	mbTopmost     = 0x00040000
	idYes         = 6
)

func messageBox(text string, flags uint32) int32 {
	t16, _ := windows.UTF16PtrFromString(text)
	c16, _ := windows.UTF16PtrFromString(trayApp)
	r, err := windows.MessageBox(0, t16, c16, flags|mbSetFg|mbTopmost)
	if r == 0 {
		slog.Warn("MessageBox failed", "err", err)
	}
	return r
}

// findSystrayWindow returns fyne.io/systray's hidden window in this process.
func findSystrayWindow() windows.Handle {
	cls, _ := windows.UTF16PtrFromString(systrayClass)
	self := windows.GetCurrentProcessId()
	var after uintptr
	for {
		h, _, _ := procFindWindowExW.Call(0, after, uintptr(unsafe.Pointer(cls)), 0)
		if h == 0 {
			slog.Warn("tray window not found")
			return 0
		}
		var pid uint32
		procGetWindowThreadProcessId.Call(h, uintptr(unsafe.Pointer(&pid)))
		if pid == self {
			return windows.Handle(h)
		}
		after = h
	}
}

// allowShellMessages lets Explorer (medium integrity) reach the tray window
// of this SYSTEM process: UIPI drops messages from a lower integrity level,
// which would swallow the icon's clicks and the "TaskbarCreated" broadcast
// after an Explorer restart.
func allowShellMessages(hwnd windows.Handle) {
	if hwnd == 0 || procChangeWindowMessageFilter.Find() != nil {
		return
	}
	const msgfltAllow = 1
	name, _ := windows.UTF16PtrFromString("TaskbarCreated")
	taskbarCreated, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(name)))
	for _, msg := range []uintptr{systrayCallback, taskbarCreated} {
		if msg == 0 {
			continue
		}
		if r, _, err := procChangeWindowMessageFilter.Call(uintptr(hwnd), msg, msgfltAllow, 0); r == 0 {
			slog.Warn("ChangeWindowMessageFilterEx failed", "msg", msg, "err", err)
		}
	}
}

// notifyIconData is NOTIFYICONDATAW (shellapi.h, Vista+ layout).
type notifyIconData struct {
	Size            uint32
	Wnd             windows.Handle
	ID              uint32
	Flags           uint32
	CallbackMessage uint32
	Icon            windows.Handle
	Tip             [128]uint16
	State           uint32
	StateMask       uint32
	Info            [256]uint16
	Version         uint32 // union with uTimeout
	InfoTitle       [64]uint16
	InfoFlags       uint32
	GuidItem        windows.GUID
	BalloonIcon     windows.Handle
}

// balloon shows a notification (a toast on Windows 10/11) from the tray icon.
// fyne.io/systray has no API for it, so Shell_NotifyIcon(NIM_MODIFY, NIF_INFO)
// is called on its icon (window + ID 100).
func (t *tray) balloon(title, text string) error {
	if t.hwnd == 0 {
		return errors.New("tray window unknown")
	}
	const (
		nimModify = 0x00000001
		nifInfo   = 0x00000010
		niifInfo  = 0x00000001
	)
	nid := notifyIconData{Wnd: t.hwnd, ID: systrayIconID, Flags: nifInfo, InfoFlags: niifInfo}
	nid.Size = uint32(unsafe.Sizeof(nid))
	copy(nid.Info[:len(nid.Info)-1], windows.StringToUTF16(text))
	copy(nid.InfoTitle[:len(nid.InfoTitle)-1], windows.StringToUTF16(title))
	if r, _, err := procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid))); r == 0 {
		return fmt.Errorf("Shell_NotifyIcon: %w", err)
	}
	return nil
}
