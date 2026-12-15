package agent

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// hideWindow keeps a console child of the service from flashing a window.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
}

// replaceExe puts newPath in place of exe. A running exe cannot be
// overwritten or deleted on Windows, but it can be renamed: exe goes to
// exe.old (or exe.old-<n> if an older .old is still in use, e.g. by the
// desktop helper of the previous update), the new file takes its name, and
// CleanupOld removes the .old after the restart. If the second rename fails
// the original is put back.
func replaceExe(exe, newPath string) error {
	old := exe + oldSuffix
	if err := os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
		old = exe + oldSuffix + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	if err := retryRename(exe, old); err != nil {
		return err
	}
	if err := retryRename(newPath, exe); err != nil {
		if rerr := retryRename(old, exe); rerr != nil {
			return fmt.Errorf("%w; restoring the original also failed: %v", err, rerr)
		}
		return err
	}
	return nil
}

// retryRename retries a few times: an antivirus scanning the freshly
// written file holds it open for a moment.
func retryRename(from, to string) error {
	var err error
	for i := 0; i < 10; i++ {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return err
}
