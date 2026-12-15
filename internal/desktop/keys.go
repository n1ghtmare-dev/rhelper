package desktop

import (
	"fmt"
	"strings"
)

// Windows virtual-key codes used by the key table (winuser.h names).
// Letters and digits are their ASCII upper-case codes ('A'..'Z', '0'..'9').
const (
	VK_BACK    = 0x08
	VK_TAB     = 0x09
	VK_RETURN  = 0x0D
	VK_SHIFT   = 0x10
	VK_CONTROL = 0x11
	VK_MENU    = 0x12 // alt
	VK_ESCAPE  = 0x1B
	VK_SPACE   = 0x20
	VK_PRIOR   = 0x21 // page up
	VK_NEXT    = 0x22 // page down
	VK_END     = 0x23
	VK_HOME    = 0x24
	VK_LEFT    = 0x25
	VK_UP      = 0x26
	VK_RIGHT   = 0x27
	VK_DOWN    = 0x28
	VK_INSERT  = 0x2D
	VK_DELETE  = 0x2E
	VK_LWIN    = 0x5B
	VK_F1      = 0x70 // VK_F1 + n-1 for Fn, n = 1..12
)

var keyNames = map[string]uint16{
	"ctrl": VK_CONTROL, "control": VK_CONTROL,
	"alt":   VK_MENU,
	"shift": VK_SHIFT,
	"win":   VK_LWIN, "windows": VK_LWIN, "meta": VK_LWIN, "cmd": VK_LWIN,
	"enter": VK_RETURN, "return": VK_RETURN,
	"esc": VK_ESCAPE, "escape": VK_ESCAPE,
	"tab":       VK_TAB,
	"space":     VK_SPACE,
	"backspace": VK_BACK,
	"delete":    VK_DELETE, "del": VK_DELETE,
	"insert": VK_INSERT, "ins": VK_INSERT,
	"up": VK_UP, "down": VK_DOWN, "left": VK_LEFT, "right": VK_RIGHT,
	"home": VK_HOME, "end": VK_END,
	"pageup": VK_PRIOR, "pgup": VK_PRIOR,
	"pagedown": VK_NEXT, "pgdn": VK_NEXT,
}

func init() {
	for i := 1; i <= 12; i++ {
		keyNames[fmt.Sprintf("f%d", i)] = uint16(VK_F1 + i - 1)
	}
	for c := 'a'; c <= 'z'; c++ {
		keyNames[string(c)] = uint16(c - 'a' + 'A')
	}
	for c := '0'; c <= '9'; c++ {
		keyNames[string(c)] = uint16(c)
	}
}

// ParseKeys turns a combination like "ctrl+shift+esc" into virtual-key codes
// in press order (case and spaces around "+" are ignored).
func ParseKeys(s string) ([]uint16, error) {
	if strings.TrimSpace(s) == "" {
		return nil, fmt.Errorf("пустое сочетание клавиш")
	}
	parts := strings.Split(s, "+")
	vks := make([]uint16, 0, len(parts))
	for _, p := range parts {
		name := strings.ToLower(strings.TrimSpace(p))
		vk, ok := keyNames[name]
		if !ok {
			return nil, fmt.Errorf("неизвестная клавиша %q в %q (есть ctrl, alt, shift, win, enter, esc, tab, space, backspace, delete, стрелки up/down/left/right, home, end, pageup, pagedown, f1–f12, a–z, 0–9)", name, s)
		}
		vks = append(vks, vk)
	}
	return vks, nil
}

// IsSAS reports whether vks is exactly Ctrl+Alt+Del (in any order), which
// cannot be injected with SendInput and goes through SendSAS instead.
func IsSAS(vks []uint16) bool {
	if len(vks) != 3 {
		return false
	}
	seen := map[uint16]bool{}
	for _, v := range vks {
		seen[v] = true
	}
	return seen[VK_CONTROL] && seen[VK_MENU] && seen[VK_DELETE]
}

// isExtendedKey: keys that need KEYEVENTF_EXTENDEDKEY so that e.g. the arrows
// are not taken for the numpad ones.
func isExtendedKey(vk uint16) bool {
	switch vk {
	case VK_INSERT, VK_DELETE, VK_HOME, VK_END, VK_PRIOR, VK_NEXT,
		VK_LEFT, VK_UP, VK_RIGHT, VK_DOWN, VK_LWIN:
		return true
	}
	return false
}
