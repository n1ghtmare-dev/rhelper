//go:build unix

package agent

import (
	"os"

	"golang.org/x/sys/unix"
)

// createPrivateTemp creates a new temp file in dir readable and writable by
// its owner only (os.CreateTemp uses mode 0600 from the start).
func createPrivateTemp(dir string) (*os.File, error) {
	return os.CreateTemp(dir, ".config-*.tmp")
}

// secureConfigDir creates the default config directory and, as root, makes
// it root-owned and 0700. Ownership and mode are changed through a
// descriptor opened with O_NOFOLLOW|O_DIRECTORY, so a symlink swapped in
// cannot redirect the change. Without root there is nothing to harden (and
// the default path is not writable anyway).
func secureConfigDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if os.Geteuid() != 0 {
		return nil
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: dir, Err: err}
	}
	defer unix.Close(fd)
	if err := unix.Fchown(fd, 0, 0); err != nil {
		return &os.PathError{Op: "fchown", Path: dir, Err: err}
	}
	if err := unix.Fchmod(fd, 0o700); err != nil {
		return &os.PathError{Op: "fchmod", Path: dir, Err: err}
	}
	return nil
}
