package desktop

import (
	"reflect"
	"testing"
)

func TestKeysParse(t *testing.T) {
	got, err := ParseKeys("ctrl+shift+esc")
	if err != nil {
		t.Fatal(err)
	}
	if want := []uint16{VK_CONTROL, VK_SHIFT, VK_ESCAPE}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ctrl+shift+esc = %v, want %v", got, want)
	}
	if _, err := ParseKeys("foo"); err == nil {
		t.Fatal(`"foo" parsed without error`)
	}
	for in, want := range map[string][]uint16{
		"Win + R":         {VK_LWIN, 'R'},
		"enter":           {VK_RETURN},
		"alt+f4":          {VK_MENU, VK_F1 + 3},
		"ctrl+0":          {VK_CONTROL, '0'},
		"pagedown":        {VK_NEXT},
		"F12":             {VK_F1 + 11},
		"ctrl+alt+delete": {VK_CONTROL, VK_MENU, VK_DELETE},
	} {
		got, err := ParseKeys(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("ParseKeys(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "ctrl+", "+", "ctrl++a", "f13"} {
		if _, err := ParseKeys(bad); err == nil {
			t.Errorf("ParseKeys(%q): no error", bad)
		}
	}
}

func TestIsSAS(t *testing.T) {
	for in, want := range map[string]bool{"ctrl+alt+del": true, "alt+ctrl+delete": true, "ctrl+alt": false, "ctrl+alt+del+a": false} {
		vks, err := ParseKeys(in)
		if err != nil {
			t.Fatal(err)
		}
		if IsSAS(vks) != want {
			t.Errorf("IsSAS(%q) != %v", in, want)
		}
	}
}
