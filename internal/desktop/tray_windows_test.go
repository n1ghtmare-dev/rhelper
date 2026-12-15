package desktop

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The embedded icons are valid .ico files Windows can load.
func TestTrayIconsLoad(t *testing.T) {
	loadImage := user32.NewProc("LoadImageW")
	destroy := user32.NewProc("DestroyIcon")
	for name, data := range map[string][]byte{"idle": iconIdle, "busy": iconBusy} {
		p := filepath.Join(t.TempDir(), name+".ico")
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		p16, _ := windows.UTF16PtrFromString(p)
		const imageIcon, lrLoadFromFile, lrDefaultSize = 1, 0x10, 0x40
		for _, size := range []uintptr{16, 32} {
			h, _, err := loadImage.Call(0, uintptr(unsafe.Pointer(p16)), imageIcon, size, size, lrLoadFromFile|lrDefaultSize)
			if h == 0 {
				t.Fatalf("%s %dpx: LoadImage: %v", name, size, err)
			}
			destroy.Call(h)
		}
	}
}

// copyForUser makes a fresh copy readable by the given user only (besides
// SYSTEM and Administrators), never reusing an existing file.
func TestCopyForUser(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "agent.log")
	if err := os.WriteFile(src, []byte("строка журнала\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "agent-log-view.txt")
	if err := os.WriteFile(dst, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyForUser(src, dst, u.User.Sid); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(dst)
	if err != nil || string(b) != "строка журнала\n" {
		t.Fatalf("copy: %q %v", b, err)
	}
	sd, err := windows.GetNamedSecurityInfo(dst, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	ctl, _, err := sd.Control()
	if err != nil || ctl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatalf("DACL not protected: %v %v", ctl, err)
	}
	// Compare SIDs, not SDDL text: SDDL renders well-known SIDs as aliases
	// (the built-in Administrator, e.g. on CI runners, becomes "LA").
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	sy, _ := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	ba, _ := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	const fileAllAccess = 0x1F01FF // SDDL "FA"
	want := []struct {
		sid  *windows.SID
		mask windows.ACCESS_MASK
	}{{sy, fileAllAccess}, {ba, fileAllAccess}, {u.User.Sid, windows.FILE_GENERIC_READ}}
	if dacl == nil || int(dacl.AceCount) != len(want) {
		t.Fatalf("DACL %s: want %d ACEs", sd, len(want))
	}
	for i, w := range want {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, uint32(i), &ace); err != nil {
			t.Fatal(err)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 ||
			ace.Mask != w.mask || !sid.Equals(w.sid) {
			t.Fatalf("DACL %s: ACE %d = type %d flags %#x mask %#x sid %s, want allow %#x for %s",
				sd, i, ace.Header.AceType, ace.Header.AceFlags, ace.Mask, sid, w.mask, w.sid)
		}
	}
}
