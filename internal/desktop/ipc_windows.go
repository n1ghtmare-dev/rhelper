package desktop

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// PipeSDDL protects the service pipe: only SYSTEM may connect or create
// instances. The helper runs as SYSTEM too (in the user's session), so nobody
// else needs it; clients and the server are additionally verified
// (VerifyHelperClient, VerifyPipeServer).
const PipeSDDL = "D:P(A;;GA;;;SY)"

// Listen creates the pipe server (it fails if the pipe already exists, so a
// squatter cannot pre-create it). sddl "" means PipeSDDL.
func Listen(name, sddl string) (net.Listener, error) {
	if sddl == "" {
		sddl = PipeSDDL
	}
	return winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: sddl, InputBufferSize: 64 << 10, OutputBufferSize: 64 << 10})
}

// Dial connects to the pipe server.
func Dial(ctx context.Context, name string) (net.Conn, error) {
	return winio.DialPipeContext(ctx, name)
}

type fder interface{ Fd() uintptr }

// VerifyHelperClient returns the service's check of a pipe client: it must
// run as SYSTEM from the executable exe (the helper the service launched).
func VerifyHelperClient(exe string) VerifyFunc {
	return func(c net.Conn) error {
		f, ok := c.(fder)
		if !ok {
			return errors.New("not a pipe connection")
		}
		var pid uint32
		if err := windows.GetNamedPipeClientProcessId(windows.Handle(f.Fd()), &pid); err != nil {
			return fmt.Errorf("GetNamedPipeClientProcessId: %w", err)
		}
		return checkPeer(pid, exe)
	}
}

// VerifyPipeServer returns the helper's check of the pipe server: it must be
// the SYSTEM service running from exe (not a process squatting the name).
func VerifyPipeServer(exe string) VerifyFunc {
	return func(c net.Conn) error {
		f, ok := c.(fder)
		if !ok {
			return errors.New("not a pipe connection")
		}
		var pid uint32
		if err := windows.GetNamedPipeServerProcessId(windows.Handle(f.Fd()), &pid); err != nil {
			return fmt.Errorf("GetNamedPipeServerProcessId: %w", err)
		}
		return checkPeer(pid, exe)
	}
}

// checkPeer: process pid runs as LocalSystem from the executable wantExe.
func checkPeer(pid uint32, wantExe string) error {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return fmt.Errorf("open pipe peer process %d: %w", pid, err)
	}
	defer windows.CloseHandle(h)

	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return fmt.Errorf("open token of pipe peer %d: %w", pid, err)
	}
	u, err := tok.GetTokenUser()
	tok.Close()
	if err != nil {
		return fmt.Errorf("token user of pipe peer %d: %w", pid, err)
	}
	if !u.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		return fmt.Errorf("pipe peer %d runs as %s, not SYSTEM", pid, u.User.Sid)
	}

	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return fmt.Errorf("image of pipe peer %d: %w", pid, err)
	}
	got := windows.UTF16ToString(buf[:n])
	if !sameFile(got, wantExe) {
		return fmt.Errorf("pipe peer %d runs %s, not %s", pid, got, wantExe)
	}
	return nil
}

func sameFile(a, b string) bool {
	if strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) {
		return true
	}
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}
