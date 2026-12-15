package desktop

import (
	"testing"
	"unsafe"
)

// INPUT must match the C layout or SendInput rejects every call.
func TestInputLayout(t *testing.T) {
	want := uintptr(28) // 32-bit
	if unsafe.Sizeof(uintptr(0)) == 8 {
		want = 40
	}
	if got := unsafe.Sizeof(input{}); got != want {
		t.Fatalf("sizeof(INPUT) = %d, want %d", got, want)
	}
	in := keyEvent(VK_RETURN, 0x1C, keyeventfKeyUp)
	k := (*keybdInput)(unsafe.Pointer(&in.mi))
	if in.typ != inputKeyboard || k.vk != VK_RETURN || k.scan != 0x1C || k.flags != keyeventfKeyUp {
		t.Fatalf("keyEvent: %+v", *k)
	}
	if off := unsafe.Offsetof(in.mi); off != unsafe.Alignof(uintptr(0)) {
		t.Fatalf("union offset %d", off)
	}
}
