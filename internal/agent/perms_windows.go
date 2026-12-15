package agent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// fileAllAccess is FILE_ALL_ACCESS (full control). Specific rights are used
// instead of GENERIC_ALL so the ACEs are stored as written (Windows splits an
// inheritable GENERIC_ALL ACE into a mapped one plus an inherit-only one).
const fileAllAccess = windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1FF

// isElevated reports whether the process runs elevated (admin or SYSTEM).
func isElevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// privateACL builds the DACL for the config file (dir=false) or the config
// directory (dir=true, ACEs inherited by sub-folders and files): full control
// for SYSTEM and Administrators only.
//
// Exception for files: when the process is not elevated (a developer running
// "rh-agent pair --config x" as a normal user, or the tests) the current user
// is granted access too, otherwise the process would lock itself out of its
// own file. The installer runs elevated and the service runs as SYSTEM, so
// the real config gets SYSTEM + Administrators only.
func privateACL(dir, elevated bool) (*windows.ACL, error) {
	var sids []*windows.SID
	for _, t := range []windows.WELL_KNOWN_SID_TYPE{windows.WinLocalSystemSid, windows.WinBuiltinAdministratorsSid} {
		sid, err := windows.CreateWellKnownSid(t)
		if err != nil {
			return nil, fmt.Errorf("well-known sid: %w", err)
		}
		sids = append(sids, sid)
	}
	if !dir && !elevated {
		u, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			return nil, fmt.Errorf("token user: %w", err)
		}
		sids = append(sids, u.User.Sid)
	}
	inherit := uint32(windows.NO_INHERITANCE)
	if dir {
		inherit = windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT
	}
	entries := make([]windows.EXPLICIT_ACCESS, 0, len(sids))
	for _, sid := range sids {
		entries = append(entries, windows.EXPLICIT_ACCESS{
			AccessPermissions: fileAllAccess,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       inherit,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		})
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return nil, fmt.Errorf("build acl: %w", err)
	}
	return acl, nil
}

// privateFileSD is the security descriptor a config temp file is created
// with: the protected privateACL, nothing inherited from the directory.
func privateFileSD(elevated bool) (*windows.SECURITY_DESCRIPTOR, error) {
	acl, err := privateACL(false, elevated)
	if err != nil {
		return nil, err
	}
	sd, err := windows.NewSecurityDescriptor()
	if err != nil {
		return nil, err
	}
	if err := sd.SetDACL(acl, true, false); err != nil {
		return nil, err
	}
	if err := sd.SetControl(windows.SE_DACL_PROTECTED, windows.SE_DACL_PROTECTED); err != nil {
		return nil, err
	}
	return sd, nil
}

// createPrivateTemp creates a new temp file in dir whose protected DACL is
// set by CreateFile itself, so it is never readable by anyone else, not even
// for a moment (inherited ACEs such as BUILTIN\Users:RX never apply).
func createPrivateTemp(dir string) (*os.File, error) {
	sd, err := privateFileSD(isElevated())
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	for i := 0; i < 10; i++ {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return nil, err
		}
		name := filepath.Join(dir, ".config-"+hex.EncodeToString(rnd[:])+".tmp")
		p, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return nil, err
		}
		h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, sa,
			windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if errors.Is(err, windows.ERROR_FILE_EXISTS) {
			continue
		}
		if err != nil {
			return nil, &os.PathError{Op: "create", Path: name, Err: err}
		}
		return os.NewFile(uintptr(h), name), nil
	}
	return nil, errors.New("create temp file: too many name collisions")
}

// secureConfigDir creates or adopts the default config directory
// (C:\ProgramData\RHelper) so that only SYSTEM and Administrators control it.
// BUILTIN\Users may create folders in ProgramData, so a non-admin could have
// pre-created it (and kept a WRITE_DAC handle as its owner) or planted a
// junction there; such a folder is never adopted but moved aside, see
// ensureSecureDir.
//
// Without elevation this is impossible; the folder is created normally and a
// warning is logged (a dev running pair as a normal user).
func secureConfigDir(dir string) error {
	if !isElevated() {
		slog.Warn("процесс запущен без прав администратора: каталог конфига не защищён, а файл конфига будет доступен и текущему пользователю", "dir", dir)
		return os.MkdirAll(dir, 0o700)
	}
	return ensureSecureDir(dir, trustedOwner)
}

// trustedOwner: only BUILTIN\Administrators or SYSTEM may own the config dir.
func trustedOwner(sid *windows.SID) bool {
	return sid.IsWellKnown(windows.WinBuiltinAdministratorsSid) || sid.IsWellKnown(windows.WinLocalSystemSid)
}

// ensureSecureDir makes dir a plain directory owned by a trusted owner with
// the protected SYSTEM+Administrators DACL:
//   - missing: created by CreateDirectory with owner and DACL already set;
//   - exists, trusted owner, not a reparse point: DACL (re)applied through a
//     handle opened with FILE_FLAG_OPEN_REPARSE_POINT (never by name, so it
//     cannot be swapped for a junction in between);
//   - otherwise (untrusted owner, junction/symlink, unreadable): renamed aside
//     to "<dir>.untrusted-<unix time>" and created fresh.
func ensureSecureDir(dir string, trusted func(*windows.SID) bool) error {
	for attempt := 0; attempt < 3; attempt++ {
		err := createSecureDir(dir)
		if err == nil {
			return nil
		}
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return fmt.Errorf("create %s: %w", dir, err)
		}
		why := adoptDir(dir, trusted)
		if why == nil {
			return nil
		}
		aside := fmt.Sprintf("%s.untrusted-%d", dir, time.Now().Unix())
		if err := os.Rename(dir, aside); err != nil { // renames a junction itself, not its target
			return fmt.Errorf("%s is not trusted (%v) and cannot be moved aside: %w", dir, why, err)
		}
		slog.Warn("config dir was not trusted, moved aside", "dir", dir, "moved_to", aside, "reason", why)
	}
	return fmt.Errorf("%s keeps reappearing untrusted, giving up", dir)
}

// createSecureDir creates dir with owner Administrators and the protected
// directory DACL set at creation time. If the token may not assign that owner
// (ERROR_INVALID_OWNER), the token's default owner is used (SYSTEM for the
// service, Administrators for an elevated admin).
func createSecureDir(dir string) error {
	acl, err := privateACL(true, true)
	if err != nil {
		return err
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	for _, owner := range []*windows.SID{admins, nil} {
		sd, err := windows.NewSecurityDescriptor()
		if err != nil {
			return err
		}
		if err := sd.SetDACL(acl, true, false); err != nil {
			return err
		}
		if err := sd.SetControl(windows.SE_DACL_PROTECTED, windows.SE_DACL_PROTECTED); err != nil {
			return err
		}
		if owner != nil {
			if err := sd.SetOwner(owner, false); err != nil {
				return err
			}
		}
		sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
		sa.Length = uint32(unsafe.Sizeof(*sa))
		err = windows.CreateDirectory(p, sa)
		if owner != nil && errors.Is(err, windows.ERROR_INVALID_OWNER) {
			continue
		}
		return err
	}
	return nil
}

// adoptDir checks the existing dir through a handle that does not follow
// reparse points and, if it is a plain directory with a trusted owner,
// applies the protected DACL through that same handle. A non-nil result is
// the reason the directory must not be adopted.
func adoptDir(dir string, trusted func(*windows.SID) bool) error {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.READ_CONTROL|windows.WRITE_DAC,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return fmt.Errorf("file info: %w", err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("reparse point (junction or symlink)")
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return errors.New("not a directory")
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read owner: %w", err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("read owner: %v", err)
	}
	if !trusted(owner) {
		return fmt.Errorf("owned by %s", owner)
	}
	acl, err := privateACL(true, true)
	if err != nil {
		return err
	}
	if err := windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return fmt.Errorf("set acl: %w", err)
	}
	return nil
}

// MkdirTempPrivate creates a new directory "<parent>\<prefix><random>" whose
// protected DACL (SYSTEM and Administrators only, inherited by everything
// inside: D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)) is set by CreateDirectory
// itself. It never adopts an existing directory, so nothing pre-created or
// planted by another user (C:\Windows\Temp lets Users create entries) is
// used. Needs an elevated process: otherwise the caller could not write into
// the result either.
func MkdirTempPrivate(parent, prefix string) (string, error) {
	if !isElevated() {
		return "", errors.New("a private temp dir needs an elevated process")
	}
	for i := 0; i < 10; i++ {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return "", err
		}
		dir := filepath.Join(parent, prefix+hex.EncodeToString(rnd[:]))
		err := createSecureDir(dir)
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			continue
		}
		if err != nil {
			return "", &os.PathError{Op: "mkdir", Path: dir, Err: err}
		}
		return dir, nil
	}
	return "", errors.New("create temp dir: too many name collisions")
}
