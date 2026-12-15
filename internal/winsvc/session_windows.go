package winsvc

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// sessionPoll: how often the launcher re-checks the interactive session.
const sessionPoll = 3 * time.Second

// noSession is WTSGetActiveConsoleSessionId's "no console session".
const noSession = 0xFFFFFFFF

// sessionNudge is poked on SERVICE_CONTROL_SESSIONCHANGE (logon, logoff,
// console connect/disconnect...) so the launcher reacts without waiting.
var sessionNudge = make(chan struct{}, 1)

func nudgeSession() {
	select {
	case sessionNudge <- struct{}{}:
	default:
	}
}

// wtsSession is one terminal-services session as the launcher sees it.
type wtsSession struct {
	ID     uint32
	Active bool   // WTSActive
	User   string // "" if nobody is logged on
}

// chooseSession picks the session for the desktop helper (ruling R5): the
// console session if a user is logged on there, else the first active
// session with a user. Session 0 (services) is never chosen.
func chooseSession(console uint32, sessions []wtsSession) (uint32, bool) {
	if console != noSession && console != 0 {
		for _, s := range sessions {
			if s.ID == console && s.User != "" {
				return console, true
			}
		}
	}
	for _, s := range sessions {
		if s.ID != 0 && s.Active && s.User != "" {
			return s.ID, true
		}
	}
	return 0, false
}

var (
	wtsapi32                        = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSQuerySessionInformationW = wtsapi32.NewProc("WTSQuerySessionInformationW")
)

const wtsUserName = 5 // WTS_INFO_CLASS WTSUserName

func sessionUser(id uint32) string {
	var buf *uint16
	var n uint32
	r, _, _ := procWTSQuerySessionInformationW.Call(0, uintptr(id), wtsUserName, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n)))
	if r == 0 || buf == nil {
		return ""
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(buf)))
	return windows.UTF16PtrToString(buf)
}

// listSessions enumerates the sessions on this machine with their users.
func listSessions() ([]wtsSession, error) {
	var info *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &info, &count); err != nil {
		return nil, fmt.Errorf("WTSEnumerateSessions: %w", err)
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(info)))
	all := unsafe.Slice(info, count)
	out := make([]wtsSession, 0, count)
	for _, s := range all {
		out = append(out, wtsSession{ID: s.SessionID, Active: s.State == windows.WTSActive, User: sessionUser(s.SessionID)})
	}
	return out, nil
}

// userSession returns the session the helper should run in, if any.
func userSession() (uint32, bool) {
	list, err := listSessions()
	if err != nil {
		slog.Warn("cannot list sessions", "err", err)
		return 0, false
	}
	return chooseSession(windows.WTSGetActiveConsoleSessionId(), list)
}

// Launcher keeps "Exe Args..." (the desktop helper) running as SYSTEM in the
// interactive user's session: it starts it when a user is logged on,
// restarts it when it exits, and moves it when the session changes. Run it
// only from the service (CreateProcessAsUser with another session needs
// SE_TCB_NAME, which LocalSystem has).
type Launcher struct {
	Exe  string
	Args []string
}

type child struct {
	proc    windows.Handle
	pid     uint32
	session uint32
	started time.Time
}

func (c *child) alive() bool {
	ev, err := windows.WaitForSingleObject(c.proc, 0)
	return err == nil && ev == uint32(windows.WAIT_TIMEOUT)
}

func (c *child) stop() {
	if c.alive() {
		windows.TerminateProcess(c.proc, 1)
	}
	windows.CloseHandle(c.proc)
}

// Run supervises the helper until ctx is done, then stops it.
func (l *Launcher) Run(ctx context.Context) {
	job := killOnCloseJob() // the helper dies with the service, even on a crash
	if job != 0 {
		defer windows.CloseHandle(job)
	}
	var cur *child
	defer func() {
		if cur != nil {
			cur.stop()
		}
	}()
	var lastErr string
	quickExits := 0 // helper exits right after start in a row (log spam guard)
	t := time.NewTicker(sessionPoll)
	defer t.Stop()
	for {
		sid, ok := userSession()
		switch {
		case !ok:
			if cur != nil {
				slog.Info("no user session, stopping desktop helper", "pid", cur.pid)
				cur.stop()
				cur = nil
			}
		case cur != nil && cur.session == sid && cur.alive():
			// running where it should
		default:
			if cur != nil {
				if cur.alive() {
					slog.Info("session changed, moving desktop helper", "from", cur.session, "to", sid)
				} else {
					if time.Since(cur.started) < time.Minute {
						quickExits++
					} else {
						quickExits = 0
					}
					if quickExits <= 3 || quickExits%100 == 0 {
						slog.Warn("desktop helper exited, restarting", "pid", cur.pid, "quick_exits", quickExits)
					}
				}
				cur.stop()
				cur = nil
			}
			c, err := launchInSession(l.Exe, l.Args, sid)
			if err != nil {
				if err.Error() != lastErr {
					slog.Error("cannot start desktop helper", "session", sid, "err", err)
					lastErr = err.Error()
				}
				break
			}
			lastErr = ""
			if job != 0 {
				if err := windows.AssignProcessToJobObject(job, c.proc); err != nil {
					slog.Warn("desktop helper not in job", "err", err)
				}
			}
			slog.Info("desktop helper started", "session", sid, "pid", c.pid)
			cur = c
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-sessionNudge:
		}
	}
}

func killOnCloseJob() windows.Handle {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		slog.Warn("CreateJobObject failed", "err", err)
		return 0
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		slog.Warn("SetInformationJobObject failed", "err", err)
		windows.CloseHandle(job)
		return 0
	}
	return job
}

// launchInSession starts exe with args in session sid on winsta0\default,
// with a copy of this process's (SYSTEM) token moved to that session: the
// helper can then capture and type into elevated windows and UAC prompts.
func launchInSession(exe string, args []string, sid uint32) (*child, error) {
	var self windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &self); err != nil {
		return nil, fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer self.Close()
	var tok windows.Token
	if err := windows.DuplicateTokenEx(self, windows.MAXIMUM_ALLOWED, nil, windows.SecurityImpersonation, windows.TokenPrimary, &tok); err != nil {
		return nil, fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	defer tok.Close()
	if err := windows.SetTokenInformation(tok, windows.TokenSessionId, (*byte)(unsafe.Pointer(&sid)), uint32(unsafe.Sizeof(sid))); err != nil {
		return nil, fmt.Errorf("SetTokenInformation(TokenSessionId=%d): %w", sid, err)
	}

	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, tok, false); err == nil {
		defer windows.DestroyEnvironmentBlock(env)
	} else {
		env = nil // inherit the service's environment
	}
	exe16, err := windows.UTF16PtrFromString(exe)
	if err != nil {
		return nil, err
	}
	cmd16, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(append([]string{exe}, args...)))
	if err != nil {
		return nil, err
	}
	dir16, err := windows.UTF16PtrFromString(filepath.Dir(exe))
	if err != nil {
		return nil, err
	}
	desk16, _ := windows.UTF16PtrFromString(`winsta0\default`)
	si := windows.StartupInfo{Desktop: desk16}
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_NO_WINDOW)
	if err := windows.CreateProcessAsUser(tok, exe16, cmd16, nil, nil, false, flags, env, dir16, &si, &pi); err != nil {
		return nil, fmt.Errorf("CreateProcessAsUser(session %d): %w", sid, err)
	}
	windows.CloseHandle(pi.Thread)
	return &child{proc: pi.Process, pid: pi.ProcessId, session: sid, started: time.Now()}, nil
}
