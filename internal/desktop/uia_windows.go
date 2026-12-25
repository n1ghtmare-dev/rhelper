package desktop

import (
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// UI Automation without cgo: the few COM calls needed are made through the
// interfaces' method tables (method numbers from UIAutomationClient.h).

// comObj is any COM interface pointer.
type comObj struct{ vtbl *[96]uintptr }

func (o *comObj) call(method int, args ...uintptr) error {
	all := append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)
	if hr, _, _ := syscall.SyscallN(o.vtbl[method], all...); int32(hr) < 0 {
		return hresult(hr)
	}
	return nil
}

func (o *comObj) release() {
	if o != nil {
		syscall.SyscallN(o.vtbl[2], uintptr(unsafe.Pointer(o)))
	}
}

type hresult uint32

func (h hresult) Error() string {
	switch uint32(h) {
	case 0x80040201:
		return "элемента больше нет"
	case 0x80040200:
		return "элемент недоступен"
	case 0x80131505, 0x80010105, 0x800706BA:
		return "приложение не отвечает"
	case 0x80070005:
		return "нет доступа к окну"
	}
	return fmt.Sprintf("UI Automation: 0x%08X", uint32(h))
}

// Method numbers.
const (
	// IUIAutomation(2)
	uiaElementFromHandle                = 6
	uiaControlViewCondition             = 18
	uiaCreateCacheRequest               = 20
	uiaCreatePropertyCondition          = 23
	uiaCreateAndCondition               = 25
	uiaCreateOrFromNativeArray          = 30
	uiaPutConnectionTimeout             = 61
	uiaPutTransactionTimeout            = 63
	elSetFocus                          = 3
	elFindAllBuildCache                 = 8
	elBuildUpdatedCache                 = 9
	elGetCachedPropertyValueEx          = 13
	elGetCurrentPatternAs               = 14
	elCurrentNativeWindowHandle         = 36
	elCachedControlType                 = 53
	elCachedName                        = 55
	elCachedHasKeyboardFocus            = 58
	elCachedIsEnabled                   = 60
	elCachedAutomationID                = 61
	elCachedIsPassword                  = 67
	elCachedIsOffscreen                 = 70
	elCachedBoundingRectangle           = 75
	arrLength                           = 3
	arrGetElement                       = 4
	cacheAddProperty                    = 3
	patFirst                            = 3 // Invoke, Toggle, Select, Expand, SetValue, ScrollIntoView
	patCollapse                         = 4
	patCurrentExpandState               = 5
	treeScopeElement                    = 1
	treeScopeChildren                   = 2
	treeScopeSubtree                    = 7
	vtBSTR                              = 8
	vtBool                              = 11
	vtI4                                = 3
	vtArray                             = 0x2000
	propRuntimeID                       = 30000
	propBoundingRectangle               = 30001
	propControlType                     = 30003
	propName                            = 30005
	propHasKeyboardFocus                = 30008
	propIsEnabled                       = 30010
	propAutomationID                    = 30011
	propIsPassword                      = 30019
	propIsOffscreen                     = 30022
	propValue                           = 30045
	propExpandState                     = 30070
	propIsSelected                      = 30079
	propToggleState                     = 30086
	bmClick                             = 0x00F5
	clsctxInproc                uintptr = 1
)

var (
	clsidCUIAutomation8 = windows.GUID{Data1: 0xe22ad333, Data2: 0xb25f, Data3: 0x460c, Data4: [8]byte{0x83, 0xd0, 0x05, 0x81, 0x10, 0x73, 0x95, 0xc9}}
	clsidCUIAutomation  = windows.GUID{Data1: 0xff48dba4, Data2: 0x60ef, Data3: 0x4201, Data4: [8]byte{0xaa, 0x87, 0x54, 0x10, 0x3e, 0xef, 0x59, 0x4e}}
	iidIUIAutomation2   = windows.GUID{Data1: 0x34723aff, Data2: 0x0c9d, Data3: 0x49d0, Data4: [8]byte{0x98, 0x96, 0x7a, 0xb5, 0x2d, 0xf8, 0xcd, 0x8a}}
	iidIUIAutomation    = windows.GUID{Data1: 0x30cbe57d, Data2: 0xd9d0, Data3: 0x452a, Data4: [8]byte{0xab, 0x13, 0x7a, 0xc5, 0xac, 0x48, 0x25, 0xee}}

	ole32                = windows.NewLazySystemDLL("ole32.dll")
	oleaut32             = windows.NewLazySystemDLL("oleaut32.dll")
	procCoCreateInstance = ole32.NewProc("CoCreateInstance")
	procSysFreeString    = oleaut32.NewProc("SysFreeString")
	procSysAllocString   = oleaut32.NewProc("SysAllocString")
	procVariantClear     = oleaut32.NewProc("VariantClear")
	procPostMessageW     = user32.NewProc("PostMessageW")
)

// pattern is a UI Automation control pattern: what can be done to a control.
type pattern struct {
	id  uintptr
	iid windows.GUID
}

var (
	patInvoke = pattern{10000, windows.GUID{Data1: 0xfb377fbe, Data2: 0x8ea6, Data3: 0x46d5, Data4: [8]byte{0x9c, 0x73, 0x64, 0x99, 0x64, 0x2d, 0x30, 0x59}}}
	patValue  = pattern{10002, windows.GUID{Data1: 0xa94cd8b1, Data2: 0x0844, Data3: 0x4cd6, Data4: [8]byte{0x9d, 0x2d, 0x64, 0x05, 0x37, 0xab, 0x39, 0xe9}}}
	patExpand = pattern{10005, windows.GUID{Data1: 0x619be086, Data2: 0x1f4e, Data3: 0x4ee4, Data4: [8]byte{0xba, 0xfa, 0x21, 0x01, 0x28, 0x73, 0x87, 0x30}}}
	patSelect = pattern{10010, windows.GUID{Data1: 0xa8efa66a, Data2: 0x0fda, Data3: 0x421a, Data4: [8]byte{0x91, 0x94, 0x38, 0x02, 0x1f, 0x35, 0x78, 0xea}}}
	patToggle = pattern{10015, windows.GUID{Data1: 0x94cf8058, Data2: 0x9b8d, Data3: 0x4ab9, Data4: [8]byte{0x8b, 0xfd, 0x4c, 0xd0, 0xa3, 0x3c, 0x8c, 0x70}}}
	patReveal = pattern{10017, windows.GUID{Data1: 0xb488300f, Data2: 0xd015, Data3: 0x4f19, Data4: [8]byte{0x9c, 0x29, 0xbb, 0x59, 0x5e, 0x36, 0x45, 0xef}}}
)

// uiaRoles maps UIA_*ControlTypeId to roles; other types are not listed.
var uiaRoles = map[int32]string{
	50000: roleButton, 50031: roleButton, 50004: roleField, 50016: roleField, 50030: roleDoc,
	50005: roleLink, 50019: roleTab, 50011: roleMenu, 50002: roleCheck, 50013: roleRadio,
	50003: roleCombo, 50015: roleSlider, 50007: roleItem, 50029: roleRow, 50024: roleTree,
	50035: roleHeader, 50020: roleText, 50025: roleCustom,
}

// variant is a VARIANT on 64-bit Windows; on x86 it is 8 bytes shorter, and
// the rest is not used.
type variant struct {
	vt      uint16
	_       [3]uint16
	val     int64
	_unused int64
}

// variantPtr reads the same memory as a VARIANT holding a pointer.
type variantPtr[T any] struct {
	vt uint16
	_  [3]uint16
	p  *T
	_  int64
}

type safeArray struct {
	dims, features uint16
	elemSize       uint32
	locks          uint32
	data           *[64]int32
	count          uint32
	lower          int32
}

// automation is the process-wide UI Automation client.
type automation struct {
	uia     *comObj
	visible *comObj // condition: listed control types that are on the screen
	any     *comObj // condition: listed control types
	cache   *comObj // cache request: every property a read needs
	control *comObj // condition: any control
	brief   *comObj // cache request: only what walk needs
}

var (
	uiaOnce   sync.Once
	uiaClient *automation
	uiaErr    error
)

// uiAutomation creates the client on first use. The thread that does it
// stays in the multithreaded apartment for good, which puts every other
// thread of the process there too, so handlers may run on any of them.
func uiAutomation() (*automation, error) {
	uiaOnce.Do(func() {
		ready := make(chan struct{})
		go func() {
			runtime.LockOSThread()
			uiaErr = windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED)
			if uiaErr == nil || uiaErr == syscall.Errno(windows.S_FALSE) {
				uiaClient, uiaErr = newAutomation()
			}
			close(ready)
			if uiaErr == nil {
				select {}
			}
		}()
		<-ready
		if uiaErr != nil {
			slog.Error("UI Automation is not available", "err", uiaErr)
		}
	})
	return uiaClient, uiaErr
}

func newAutomation() (*automation, error) {
	a := &automation{}
	create := func(clsid, iid *windows.GUID) error {
		hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(clsid)), 0, clsctxInproc, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&a.uia)))
		if int32(hr) < 0 {
			return hresult(hr)
		}
		return nil
	}
	if err := create(&clsidCUIAutomation8, &iidIUIAutomation2); err == nil {
		// A window that does not answer must not hold a read for long.
		_ = a.uia.call(uiaPutConnectionTimeout, 1500)
		_ = a.uia.call(uiaPutTransactionTimeout, 4000)
	} else if err := create(&clsidCUIAutomation, &iidIUIAutomation); err != nil { // Windows 7
		return nil, err
	}
	var types []*comObj
	for id := range uiaRoles {
		c, err := a.condition(propControlType, variant{vt: vtI4, val: int64(id)})
		if err != nil {
			return nil, err
		}
		types = append(types, c)
	}
	if err := a.uia.call(uiaCreateOrFromNativeArray, uintptr(unsafe.Pointer(&types[0])), uintptr(len(types)), uintptr(unsafe.Pointer(&a.any))); err != nil {
		return nil, err
	}
	onScreen, err := a.condition(propIsOffscreen, variant{vt: vtBool, val: 0})
	if err != nil {
		return nil, err
	}
	if err := a.uia.call(uiaCreateAndCondition, uintptr(unsafe.Pointer(onScreen)), uintptr(unsafe.Pointer(a.any)), uintptr(unsafe.Pointer(&a.visible))); err != nil {
		return nil, err
	}
	if err := a.uia.call(uiaCreateCacheRequest, uintptr(unsafe.Pointer(&a.cache))); err != nil {
		return nil, err
	}
	for _, p := range []uintptr{propRuntimeID, propBoundingRectangle, propControlType, propName, propHasKeyboardFocus, propIsEnabled,
		propAutomationID, propIsPassword, propIsOffscreen, propValue, propExpandState, propIsSelected, propToggleState} {
		if err := a.cache.call(cacheAddProperty, p); err != nil {
			return nil, err
		}
	}
	if err := a.uia.call(uiaControlViewCondition, uintptr(unsafe.Pointer(&a.control))); err != nil {
		return nil, err
	}
	if err := a.uia.call(uiaCreateCacheRequest, uintptr(unsafe.Pointer(&a.brief))); err != nil {
		return nil, err
	}
	for _, p := range []uintptr{propBoundingRectangle, propControlType, propIsOffscreen} {
		if err := a.brief.call(cacheAddProperty, p); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// condition creates "property == v". The VARIANT is passed by value: on x86
// that is its 16 bytes on the stack; on 64-bit Windows it is larger than a
// register, so the calling conventions pass a pointer to it.
func (a *automation) condition(prop uintptr, v variant) (c *comObj, err error) {
	args := []uintptr{prop, uintptr(unsafe.Pointer(&v))}
	if runtime.GOARCH == "386" {
		args = []uintptr{prop, uintptr(v.vt), 0, uintptr(uint32(v.val)), uintptr(uint32(uint64(v.val) >> 32))}
	}
	err = a.uia.call(uiaCreatePropertyCondition, append(args, uintptr(unsafe.Pointer(&c)))...)
	runtime.KeepAlive(&v)
	return c, err
}

func (o *comObj) str(method int) string {
	var s *uint16
	if o.call(method, uintptr(unsafe.Pointer(&s))) != nil || s == nil {
		return ""
	}
	defer procSysFreeString.Call(uintptr(unsafe.Pointer(s)))
	return windows.UTF16PtrToString(s)
}

func (o *comObj) flag(method int) bool {
	var b int32
	return o.call(method, uintptr(unsafe.Pointer(&b))) == nil && b != 0
}

func (o *comObj) rect() image.Rectangle {
	var r windows.Rect
	if o.call(elCachedBoundingRectangle, uintptr(unsafe.Pointer(&r))) != nil {
		return image.Rectangle{}
	}
	return image.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom))
}

// cached reads a cached property that only some controls have; ok is false
// (and nothing has to be cleared) if this one does not.
func (o *comObj) cached(prop uintptr, use func(*variant)) {
	var v variant
	if o.call(elGetCachedPropertyValueEx, prop, 1, uintptr(unsafe.Pointer(&v))) != nil {
		return
	}
	use(&v)
	procVariantClear.Call(uintptr(unsafe.Pointer(&v)))
}

func (o *comObj) cachedInt(prop uintptr) (n int, ok bool) {
	o.cached(prop, func(v *variant) {
		if v.vt == vtI4 {
			n, ok = int(int32(v.val)), true
		}
	})
	return n, ok
}

// fill reads the cached properties of e.live into e.
func (e *Elem) fill() {
	o := e.live.(*comObj)
	var typ int32
	_ = o.call(elCachedControlType, uintptr(unsafe.Pointer(&typ)))
	e.Role = uiaRoles[typ]
	e.Name = o.str(elCachedName)
	e.AutoID = o.str(elCachedAutomationID)
	e.Disabled = !o.flag(elCachedIsEnabled)
	e.Focused = o.flag(elCachedHasKeyboardFocus)
	e.Password = o.flag(elCachedIsPassword)
	e.Rect = o.rect()
	e.Value, e.Toggle, e.Expand, e.Selected = "", "", "", false
	if !e.Password {
		o.cached(propValue, func(v *variant) {
			if s := (*variantPtr[uint16])(unsafe.Pointer(v)); v.vt == vtBSTR && s.p != nil {
				e.Value = utf16Prefix(s.p, 4*maxValueLen)
			}
		})
	}
	if n, ok := o.cachedInt(propToggleState); ok {
		e.Toggle = map[int]string{0: "off", 1: "on", 2: "mixed"}[n]
	}
	if n, ok := o.cachedInt(propExpandState); ok {
		e.Expand = map[int]string{0: "collapsed", 1: "expanded", 2: "expanded"}[n]
	}
	o.cached(propIsSelected, func(v *variant) { e.Selected = v.vt == vtBool && int16(v.val) != 0 })
}

// utf16Prefix converts at most max units of a string: a field may hold megabytes.
func utf16Prefix(p *uint16, max int) string {
	n := 0
	for q := unsafe.Pointer(p); n < max && *(*uint16)(q) != 0; n++ {
		q = unsafe.Add(q, 2)
	}
	return windows.UTF16ToString(unsafe.Slice(p, n))
}

func (o *comObj) runtimeID() (id string) {
	o.cached(propRuntimeID, func(v *variant) {
		a := (*variantPtr[safeArray])(unsafe.Pointer(v))
		if v.vt != vtArray|vtI4 || a.p == nil || a.p.data == nil {
			return
		}
		var s strings.Builder
		for _, n := range a.p.data[:min(int(a.p.count), len(a.p.data))] {
			s.WriteString(strconv.Itoa(int(n)))
			s.WriteByte('.')
		}
		id = s.String()
	})
	return id
}

// uiReadTimeout bounds one read; the client's own timeouts are per window.
const uiReadTimeout = 10 * time.Second

// maxRead: elements taken from one read (the caller's list is shorter still).
const maxRead = 1500

// ReadUI reads the window in front and the popups (menus, lists) above it.
func (winBackend) ReadUI(ctx context.Context, hidden bool) (*UI, error) {
	a, err := uiAutomation()
	if err != nil {
		return nil, err
	}
	type answer struct {
		ui  *UI
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		ui, err := a.read(hidden)
		ch <- answer{ui, err}
	}()
	t := time.NewTimer(uiReadTimeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.ui, r.err
	case <-ctx.Done():
		err = ctx.Err()
	case <-t.C:
		err = errors.New("окно не отвечает: элементы не прочитаны")
	}
	go func() { // whenever it comes, the late answer is not needed
		(<-ch).ui.Release()
	}()
	return nil, err
}

func (a *automation) read(hidden bool) (*UI, error) {
	var wins []windows.HWND
	if err := onInputDesktop(func() error { wins = frontWindows(); return nil }); err != nil {
		return nil, err
	}
	if len(wins) == 0 {
		return nil, errors.New("нет активного окна")
	}
	ui := &UI{}
	ui.release = func() {
		for _, e := range ui.Elems {
			if o, ok := e.live.(*comObj); ok {
				o.release()
				e.live = nil
			}
		}
	}
	all := ui.Elems
	cond := a.visible
	if hidden {
		cond = a.any
	}
	var first error
	for _, w := range wins {
		var root *comObj
		err := a.uia.call(uiaElementFromHandle, uintptr(w), uintptr(unsafe.Pointer(&root)))
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		if root == nil {
			continue
		}
		place := windowRect(w)
		var found []*comObj
		walked := false
		start := time.Now()
		if !hidden && !place.Empty() && reads.walk(w) {
			found, walked = a.walk(root, place)
			reads.note(w, true, walked, time.Since(start))
		}
		if !walked {
			start = time.Now()
			found, err = root.findAll(treeScopeSubtree, cond, a.cache)
			if !hidden {
				reads.note(w, false, true, time.Since(start))
			}
		}
		root.release()
		if err != nil {
			if first == nil {
				first = err
			}
			continue
		}
		for _, o := range found {
			if len(all) >= maxRead {
				ui.Truncated = true
				o.release()
				continue
			}
			// Some programs call what is scrolled out of a list visible.
			if r := o.rect(); !hidden && !place.Empty() && !r.Empty() && !r.Overlaps(place) {
				o.release()
				continue
			}
			e := &Elem{live: o, ID: o.runtimeID()}
			e.fill()
			all = append(all, e)
		}
	}
	ui.Elems = all
	// Released through the full list even after the caller filters Elems.
	ui.release = func() {
		for _, e := range all {
			if o, ok := e.live.(*comObj); ok {
				e.live = nil
				o.release()
			}
		}
	}
	if len(all) == 0 && first != nil {
		return nil, first
	}
	return ui, nil
}

// findAll returns the elements under o that meet cond, with the properties of
// cache read.
func (o *comObj) findAll(scope uintptr, cond, cache *comObj) ([]*comObj, error) {
	var arr *comObj
	if err := o.call(elFindAllBuildCache, scope, uintptr(unsafe.Pointer(cond)), uintptr(unsafe.Pointer(cache)), uintptr(unsafe.Pointer(&arr))); err != nil || arr == nil {
		return nil, err
	}
	defer arr.release()
	var n int32
	_ = arr.call(arrLength, uintptr(unsafe.Pointer(&n)))
	out := make([]*comObj, 0, n)
	for i := range n {
		var e *comObj
		if arr.call(arrGetElement, uintptr(i), uintptr(unsafe.Pointer(&e))) == nil && e != nil {
			out = append(out, e)
		}
	}
	return out, nil
}

// listsUnseen: w's program offers everything it has loaded, not only what is
// on the screen. Qt does: a chat in Telegram is 5000 elements, 60 of them in
// sight, and asking for them all takes two seconds.
func listsUnseen(w windows.HWND) bool {
	class := make([]uint16, 64)
	n, err := windows.GetClassName(w, &class[0], int32(len(class)))
	return err == nil && strings.HasPrefix(windows.UTF16ToString(class[:n]), "Qt")
}

// readTimes remembers how long the two ways of reading a window took, to use
// the quicker one: findAll is one call but goes through all the program has,
// walk makes many calls but only for what is in sight.
type readTimes struct {
	mu sync.Mutex
	m  map[windows.HWND][2]time.Duration // findAll, walk; 0: not tried
}

var reads readTimes

// slowRead: a window read quicker than this is left at findAll.
const slowRead = 300 * time.Millisecond

func (t *readTimes) walk(w windows.HWND) bool {
	t.mu.Lock()
	took := t.m[w]
	t.mu.Unlock()
	if took[0] == 0 && took[1] == 0 {
		return listsUnseen(w)
	}
	if took[1] == 0 {
		return took[0] > slowRead
	}
	return took[0] == 0 || took[1] < took[0]
}

func (t *readTimes) note(w windows.HWND, walk, ok bool, d time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil || len(t.m) > 200 {
		t.m = map[windows.HWND][2]time.Duration{}
	}
	took := t.m[w]
	switch {
	case !walk:
		took[0] = d
	case ok:
		took[1] = d
	default:
		took[1] = time.Hour
	}
	t.m[w] = took
}

// Limits of walk: a call to the program per element may also turn out slow.
const (
	walkTimeout = 1200 * time.Millisecond
	walkDepth   = 60
)

// walk collects the listed elements in sight level by level and does not go
// into what lies outside place. ok is false if that takes too long.
func (a *automation) walk(root *comObj, place image.Rectangle) (found []*comObj, ok bool) {
	deadline := time.Now().Add(walkTimeout)
	var into func(o *comObj, depth int) bool
	into = func(o *comObj, depth int) bool {
		if depth > walkDepth {
			return true
		}
		kids, err := o.findAll(treeScopeChildren, a.control, a.brief)
		if err != nil {
			return depth > 0 // the element has just gone; without the window there is nothing
		}
		good := true
		for _, k := range kids {
			if r := k.rect(); good && (r.Empty() || r.Overlaps(place)) {
				var typ int32
				_ = k.call(elCachedControlType, uintptr(unsafe.Pointer(&typ)))
				role := uiaRoles[typ]
				if role != "" && !k.flag(elCachedIsOffscreen) {
					var full *comObj
					if k.call(elBuildUpdatedCache, uintptr(unsafe.Pointer(a.cache)), uintptr(unsafe.Pointer(&full))) == nil && full != nil {
						found = append(found, full)
					}
				}
				switch role {
				case roleButton, roleLink, roleText, roleCheck, roleRadio, roleSlider, roleRow: // nothing of interest inside
				default:
					good = into(k, depth+1)
				}
			}
			k.release()
		}
		return good && time.Now().Before(deadline)
	}
	if into(root, 0) {
		return found, true
	}
	for _, o := range found {
		o.release()
	}
	return nil, false
}

var errGone = errors.New("элемента больше нет")

func (e *Elem) obj() (*comObj, error) {
	if o, ok := e.live.(*comObj); ok && o != nil {
		return o, nil
	}
	return nil, errGone
}

// Refresh implements uiReader.
func (winBackend) Refresh(e *Elem) error {
	o, err := e.obj()
	if err != nil {
		return err
	}
	a, err := uiAutomation()
	if err != nil {
		return err
	}
	var fresh *comObj
	if err := o.call(elBuildUpdatedCache, uintptr(unsafe.Pointer(a.cache)), uintptr(unsafe.Pointer(&fresh))); err != nil {
		return err
	}
	defer fresh.release()
	now := &Elem{live: fresh}
	now.fill()
	if clip(now.Name, maxNameLen) != e.Name || now.Role != e.Role || now.Rect.Empty() {
		return errGone
	}
	e.Rect, e.Disabled, e.Focused, e.Toggle, e.Expand, e.Selected = now.Rect, now.Disabled, now.Focused, now.Toggle, now.Expand, now.Selected
	return nil
}

// pattern returns the control's pattern p, or nil if it has none.
func (o *comObj) pattern(p pattern) *comObj {
	var c *comObj
	if o.call(elGetCurrentPatternAs, p.id, uintptr(unsafe.Pointer(&p.iid)), uintptr(unsafe.Pointer(&c))) != nil {
		return nil
	}
	return c
}

// postClick presses a classic button (one that is a window of its own) with a
// posted message. Invoke does not return until a dialog the button opens is
// closed, and meanwhile the whole application cannot be read; a posted
// message returns at once.
func (o *comObj) postClick() bool {
	var hwnd windows.HWND
	if o.call(elCurrentNativeWindowHandle, uintptr(unsafe.Pointer(&hwnd))) != nil || hwnd == 0 {
		return false
	}
	class := make([]uint16, 256)
	n, err := windows.GetClassName(hwnd, &class[0], int32(len(class)))
	if err != nil || !strings.Contains(strings.ToLower(windows.UTF16ToString(class[:n])), "button") {
		return false
	}
	ok, _, _ := procPostMessageW.Call(uintptr(hwnd), bmClick, 0, 0)
	return ok != 0
}

// pressWait: a control that opens a modal dialog may not return from Invoke
// until the dialog is closed. It has worked by then, so nobody waits longer.
const pressWait = 400 * time.Millisecond

// Press implements uiReader. Only roles whose patterns do what a click does
// are pressed this way: list rows and the like are clicked with the mouse.
func (winBackend) Press(e *Elem) (how string, ok bool, err error) {
	o, err := e.obj()
	if err != nil {
		return "", false, err
	}
	type way struct {
		p      pattern
		method int
		how    string
	}
	invoke := way{patInvoke, patFirst, "invoke"}
	expand := way{patExpand, patFirst, "expand"}
	if e.Expand == "expanded" {
		expand = way{patExpand, patCollapse, "collapse"}
	}
	if e.Role == roleButton && o.postClick() {
		return "click", true, nil
	}
	var ways []way
	switch e.Role {
	case roleButton, roleLink:
		ways = []way{invoke, {patToggle, patFirst, "toggle"}, expand}
	case roleMenu:
		ways = []way{invoke, expand}
		if e.Expand != "" {
			ways = []way{expand, invoke}
		}
	case roleCheck:
		ways = []way{{patToggle, patFirst, "toggle"}}
	case roleRadio, roleTab:
		ways = []way{{patSelect, patFirst, "select"}}
	}
	for _, w := range ways {
		c := o.pattern(w.p)
		if c == nil {
			continue
		}
		done := make(chan error, 1)
		go func() {
			defer c.release()
			done <- c.call(w.method)
		}()
		select {
		case err := <-done:
			return w.how, true, err
		case <-time.After(pressWait):
			return w.how, true, nil
		}
	}
	return "", false, nil
}

// Focus implements uiReader.
func (winBackend) Focus(e *Elem) error {
	o, err := e.obj()
	if err != nil {
		return err
	}
	if err := o.call(elSetFocus); err != nil {
		return err
	}
	if err := (winBackend{}).Refresh(e); err != nil {
		return err
	}
	if !e.Focused {
		return errors.New("поле не приняло фокус")
	}
	return nil
}

// SetValue implements uiReader.
func (winBackend) SetValue(e *Elem, text string) error {
	o, err := e.obj()
	if err != nil {
		return err
	}
	c := o.pattern(patValue)
	if c == nil {
		return errors.New("поле не принимает значение напрямую")
	}
	defer c.release()
	s, err := windows.UTF16PtrFromString(text)
	if err != nil {
		return err
	}
	b, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(s)))
	defer procSysFreeString.Call(b)
	return c.call(patFirst, b)
}

// Reveal implements uiReader.
func (winBackend) Reveal(e *Elem) error {
	o, err := e.obj()
	if err != nil {
		return err
	}
	c := o.pattern(patReveal)
	if c == nil {
		return errors.New("не прокручивается")
	}
	defer c.release()
	return c.call(patFirst)
}
