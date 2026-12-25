package desktop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// ShellOpenCommand is the hidden subcommand "rh-agent shell-open TARGET".
// The helper is SYSTEM, and what it opens for the user must not be, so it
// starts itself with the user's token and lets that process ask the shell.
const ShellOpenCommand = "shell-open"

// shellOpenWait: the shell normally hands the target over at once.
const shellOpenWait = 10 * time.Second

// Open implements actBackend.
func (winBackend) Open(target string) error {
	if strings.TrimSpace(target) == "" {
		return errors.New("пустая цель open")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), shellOpenWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, ShellOpenCommand, target)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	tok, err := sessionUserToken()
	switch {
	case err == nil:
		defer tok.Close()
		cmd.SysProcAttr.Token = syscall.Token(tok)
		if cmd.Env, err = tok.Environ(false); err != nil {
			return fmt.Errorf("окружение пользователя: %w", err)
		}
		if dir, err := tok.GetUserProfileDirectory(); err == nil {
			cmd.Dir = dir
		}
	case runningAsSystem():
		return fmt.Errorf("не могу запустить от имени пользователя: %w", err)
	}
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return nil // the shell is showing the user something; the screen will tell
	}
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return errors.New(msg)
		}
		return fmt.Errorf("open %q: %w", target, err)
	}
	return nil
}

func runningAsSystem() bool {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err != nil || u.User.Sid.IsWellKnown(windows.WinLocalSystemSid)
}

// ShellOpen opens target the way Win+R would: a URL, a file or folder, a
// program on the PATH or known to the shell ("chrome", "excel"), or else the
// Start menu shortcut of that name.
func ShellOpen(target string) error {
	if runningAsSystem() {
		return errors.New("shell-open не выполняется от имени SYSTEM")
	}
	target = os.ExpandEnv(strings.TrimSpace(target))
	err := shellExecute(target)
	if err == nil {
		return nil
	}
	if link := startMenuLink(target); link != "" {
		return shellExecute(link)
	}
	return fmt.Errorf("не удалось открыть %q: %w", target, err)
}

func shellExecute(target string) error {
	verb, _ := windows.UTF16PtrFromString("open")
	file, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	// Some shell extensions need a single-threaded apartment.
	_ = windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED|windows.COINIT_DISABLE_OLE1DDE)
	return windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL)
}

// startMenuLink finds the shortcut called name in the user's and the common
// Start menu: a full match, else the shortest name that contains it.
func startMenuLink(name string) string {
	want := strings.ToLower(name)
	best, exact := "", false
	for _, root := range []string{os.Getenv("APPDATA"), os.Getenv("ProgramData")} {
		if root == "" {
			continue
		}
		_ = filepath.WalkDir(filepath.Join(root, `Microsoft\Windows\Start Menu\Programs`), func(p string, d fs.DirEntry, err error) error {
			ext := strings.ToLower(filepath.Ext(p))
			if err != nil || d.IsDir() || ext != ".lnk" && ext != ".url" && ext != ".appref-ms" {
				return nil
			}
			base := strings.ToLower(strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)))
			switch {
			case base == want && !exact:
				best, exact = p, true
			case !exact && strings.Contains(base, want) && !strings.Contains(base, "uninstall") && !strings.Contains(base, "удал"):
				if best == "" || len(filepath.Base(p)) < len(filepath.Base(best)) {
					best = p
				}
			}
			return nil
		})
	}
	return best
}
