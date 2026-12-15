package desktop

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The helper runs as SYSTEM in the user's session. Anything it starts for
// the user (Notepad with the log) must run with the session user's own,
// unelevated token: a SYSTEM Notepad would hand the user SYSTEM rights
// through File > Open.

// sessionUserToken returns the primary token of the user logged on to this
// process's session (WTSQueryUserToken; needs SeTcbPrivilege, which SYSTEM
// has). For an administrator under UAC it is the filtered, unelevated token.
func sessionUserToken() (windows.Token, error) {
	var sid uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sid); err != nil {
		return 0, fmt.Errorf("ProcessIdToSessionId: %w", err)
	}
	var tok windows.Token
	if err := windows.WTSQueryUserToken(sid, &tok); err != nil {
		return 0, fmt.Errorf("WTSQueryUserToken(session %d): %w", sid, err)
	}
	return tok, nil
}

// sessionUserIsAdmin reports whether the session user is an administrator
// (BUILTIN\Administrators enabled or, under UAC, deny-only; see
// adminFromGroups).
func sessionUserIsAdmin() (bool, error) {
	tok, err := sessionUserToken()
	if err != nil {
		return false, err
	}
	defer tok.Close()
	groups, err := tok.GetTokenGroups()
	if err != nil {
		return false, fmt.Errorf("token groups: %w", err)
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return false, err
	}
	var gs []tokenGroup
	for _, g := range groups.AllGroups() {
		gs = append(gs, tokenGroup{Admins: g.Sid.Equals(admins), Attributes: g.Attributes})
	}
	return adminFromGroups(gs), nil
}

// openLogForUser shows the service log in Notepad, run as the session user.
// agent.log lives in the SYSTEM+Administrators-only data directory, so a
// copy readable by that user (agent-log-view.txt, same directory, created
// fresh with an explicit DACL) is opened instead.
func openLogForUser(agentLog string) error {
	if agentLog == "" {
		return errors.New("путь к журналу не задан")
	}
	tok, err := sessionUserToken()
	if err != nil {
		return err
	}
	defer tok.Close()
	u, err := tok.GetTokenUser()
	if err != nil {
		return fmt.Errorf("token user: %w", err)
	}
	view := filepath.Join(filepath.Dir(agentLog), "agent-log-view.txt")
	if err := copyForUser(agentLog, view, u.User.Sid); err != nil {
		return err
	}
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	notepad := filepath.Join(sys, "notepad.exe")
	return startAsUser(tok, notepad, []string{notepad, view})
}

// copyForUser copies src to dst, (re)creating dst with a protected DACL:
// SYSTEM and Administrators full control, user read only.
func copyForUser(src, dst string, user *windows.SID) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;" + user.String() + ")")
	if err != nil {
		return fmt.Errorf("security descriptor: %w", err)
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	p, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	// CREATE_NEW never opens an existing file or link.
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return &os.PathError{Op: "create", Path: dst, Err: err}
	}
	out := os.NewFile(uintptr(h), dst)
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// startAsUser starts app (command line args, args[0] = app) with the user's
// token on the interactive desktop, with the user's environment and profile
// directory, and does not wait for it.
func startAsUser(tok windows.Token, app string, args []string) error {
	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, tok, false); err == nil {
		defer windows.DestroyEnvironmentBlock(env)
	} else {
		env = nil
	}
	app16, err := windows.UTF16PtrFromString(app)
	if err != nil {
		return err
	}
	cmd16, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		return err
	}
	var dir16 *uint16
	if dir, err := tok.GetUserProfileDirectory(); err == nil {
		dir16, _ = windows.UTF16PtrFromString(dir)
	}
	desk16, _ := windows.UTF16PtrFromString(`winsta0\default`)
	si := windows.StartupInfo{Desktop: desk16}
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	if err := windows.CreateProcessAsUser(tok, app16, cmd16, nil, nil, false, windows.CREATE_UNICODE_ENVIRONMENT, env, dir16, &si, &pi); err != nil {
		return fmt.Errorf("CreateProcessAsUser(%s): %w", filepath.Base(app), err)
	}
	windows.CloseHandle(pi.Thread)
	windows.CloseHandle(pi.Process)
	return nil
}
