package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// checkConfigPerms asserts a protected DACL that grants SYSTEM and
// Administrators (plus the current user only when not elevated) and nobody else.
func checkConfigPerms(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo: %v", err)
	}
	sddl := sd.String()
	if !strings.HasPrefix(sddl, "D:P") {
		t.Fatalf("DACL not protected: %s", sddl)
	}
	if !strings.Contains(sddl, ";;;SY)") || !strings.Contains(sddl, ";;;BA)") {
		t.Fatalf("DACL lacks SYSTEM/Administrators: %s", sddl)
	}
	allowed := 2
	if !windows.GetCurrentProcessToken().IsElevated() {
		allowed = 3
	}
	if n := strings.Count(sddl, "(A;"); n != allowed {
		t.Fatalf("DACL has %d allow ACEs, want %d: %s", n, allowed, sddl)
	}
	for _, bad := range []string{";;;WD)", ";;;BU)", ";;;AU)"} {
		if strings.Contains(sddl, bad) {
			t.Fatalf("DACL grants %s: %s", bad, sddl)
		}
	}
}

func sddlOfACL(t *testing.T, acl *windows.ACL) string {
	t.Helper()
	sd, err := windows.NewSecurityDescriptor()
	if err != nil {
		t.Fatal(err)
	}
	if err := sd.SetDACL(acl, true, false); err != nil {
		t.Fatal(err)
	}
	if err := sd.SetControl(windows.SE_DACL_PROTECTED, windows.SE_DACL_PROTECTED); err != nil {
		t.Fatal(err)
	}
	// Generic rights stay unmapped in memory (GA); on a file they become FA.
	return strings.ReplaceAll(sd.String(), ";GA;", ";FA;")
}

func TestPrivateACLs(t *testing.T) {
	dirACL, err := privateACL(true, false) // the dir ACL never includes the user
	if err != nil {
		t.Fatal(err)
	}
	s := sddlOfACL(t, dirACL)
	if !strings.Contains(s, "(A;OICI;FA;;;SY)") || !strings.Contains(s, "(A;OICI;FA;;;BA)") || strings.Count(s, "(A;") != 2 {
		t.Fatalf("dir ACL: %s", s)
	}
	fileACL, err := privateACL(false, true) // elevated: SYSTEM + Administrators only
	if err != nil {
		t.Fatal(err)
	}
	s = sddlOfACL(t, fileACL)
	if !strings.Contains(s, "(A;;FA;;;SY)") || !strings.Contains(s, "(A;;FA;;;BA)") || strings.Count(s, "(A;") != 2 {
		t.Fatalf("file ACL (elevated): %s", s)
	}
	userACL, err := privateACL(false, false)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(sddlOfACL(t, userACL), "(A;"); n != 3 {
		t.Fatalf("file ACL (not elevated) has %d ACEs, want 3", n)
	}
}

// restoreAccess lets the test user delete a directory created with the
// protected SYSTEM+Administrators DACL (the owner may always rewrite the DACL).
func restoreAccess(t *testing.T, dir string) {
	t.Helper()
	t.Cleanup(func() {
		u, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			t.Log(err)
			return
		}
		acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
			AccessPermissions: windows.GENERIC_ALL,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_UNKNOWN,
				TrusteeValue: windows.TrusteeValueFromSID(u.User.Sid)},
		}}, nil)
		if err != nil {
			t.Log(err)
			return
		}
		_ = windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
			windows.DACL_SECURITY_INFORMATION|windows.UNPROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
	})
}

func dirSDDL(t *testing.T, dir string) string {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("GetNamedSecurityInfo(%s): %v", dir, err)
	}
	return sd.String()
}

// checkSecureDir asserts a plain directory with the protected
// SYSTEM+Administrators DACL inherited by children.
func checkSecureDir(t *testing.T, dir string) {
	t.Helper()
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		t.Fatalf("%s is not a plain directory: %v %v", dir, st, err)
	}
	s := dirSDDL(t, dir)
	if !strings.Contains(s, "D:P") || !strings.Contains(s, "(A;OICI;FA;;;SY)") || !strings.Contains(s, "(A;OICI;FA;;;BA)") || strings.Count(s, "(A;") != 2 {
		t.Fatalf("dir SD: %s", s)
	}
}

func asideDirs(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(dir + ".untrusted-*")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func trustAll(*windows.SID) bool  { return true }
func trustNone(*windows.SID) bool { return false }

func TestEnsureSecureDirCreates(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "RHelper")
	restoreAccess(t, dir)
	if err := ensureSecureDir(dir, trustedOwner); err != nil {
		t.Fatalf("ensureSecureDir: %v", err)
	}
	checkSecureDir(t, dir)
	if isElevated() && !strings.HasPrefix(dirSDDL(t, dir), "O:BA") {
		t.Fatalf("owner is not Administrators: %s", dirSDDL(t, dir))
	}
}

func TestEnsureSecureDirAdoptsTrusted(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "RHelper")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	restoreAccess(t, dir)
	if err := ensureSecureDir(dir, trustAll); err != nil {
		t.Fatalf("ensureSecureDir: %v", err)
	}
	checkSecureDir(t, dir)
	if a := asideDirs(t, dir); len(a) != 0 {
		t.Fatalf("trusted dir moved aside: %v", a)
	}
}

func TestEnsureSecureDirMovesUntrustedAside(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "RHelper")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	planted := []byte(`{"relay_url":"https://evil.example"}`)
	if err := os.WriteFile(filepath.Join(dir, "config.json"), planted, 0o600); err != nil {
		t.Fatal(err)
	}
	restoreAccess(t, dir)
	if err := ensureSecureDir(dir, trustNone); err != nil {
		t.Fatalf("ensureSecureDir: %v", err)
	}
	checkSecureDir(t, dir)
	aside := asideDirs(t, dir)
	if len(aside) != 1 {
		t.Fatalf("aside dirs: %v", aside)
	}
	if b, err := os.ReadFile(filepath.Join(aside[0], "config.json")); err != nil || string(b) != string(planted) {
		t.Fatalf("planted config not moved aside: %q %v", b, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("new dir not empty: %v", entries)
	}
}

// A junction is never followed: it is moved aside (the link itself), its
// target's security stays untouched, and a fresh directory is created.
func TestEnsureSecureDirMovesJunctionAside(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	before := dirSDDL(t, target)
	dir := filepath.Join(base, "RHelper")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", dir, target).CombinedOutput(); err != nil {
		t.Skipf("mklink /J: %v %s", err, out)
	}
	restoreAccess(t, dir)
	if err := ensureSecureDir(dir, trustAll); err != nil {
		t.Fatalf("ensureSecureDir: %v", err)
	}
	checkSecureDir(t, dir)
	if a := asideDirs(t, dir); len(a) != 1 {
		t.Fatalf("junction not moved aside: %v", a)
	}
	if after := dirSDDL(t, target); after != before {
		t.Fatalf("junction target security changed:\n%s\n%s", before, after)
	}
}

// MkdirTempPrivate makes a fresh SYSTEM+Administrators-only directory; it
// refuses to run unelevated (the caller could not use the result).
func TestMkdirTempPrivate(t *testing.T) {
	parent := t.TempDir()
	if !isElevated() {
		if dir, err := MkdirTempPrivate(parent, "rhelper-x-"); err == nil {
			t.Fatalf("created %s without elevation", dir)
		}
		t.Skip("the rest needs an elevated test process")
	}
	a, err := MkdirTempPrivate(parent, "rhelper-x-")
	if err != nil {
		t.Fatal(err)
	}
	restoreAccess(t, a)
	b, err := MkdirTempPrivate(parent, "rhelper-x-")
	if err != nil {
		t.Fatal(err)
	}
	restoreAccess(t, b)
	if a == b || filepath.Dir(a) != parent || !strings.HasPrefix(filepath.Base(a), "rhelper-x-") {
		t.Fatalf("dirs %s, %s", a, b)
	}
	checkSecureDir(t, a)
}
