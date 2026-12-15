// Package winsvc runs rh-agent as the Windows service "RHelper" and
// installs/uninstalls it. Only the log file writer is portable; everything
// else is Windows-only (*_windows.go).
package winsvc

import (
	"os"
	"path/filepath"
	"sync"
)

// MaxLogSize caps agent.log: past it the file becomes agent.log.1.
const MaxLogSize = 5 << 20

// LogWriter is an append-only log file with simple size-capped rotation:
// when a write would push the file past max bytes, the file is renamed to
// "<path>.1" (replacing the previous one) and a new file is started.
// A service has no console, so this is where its slog output goes.
type LogWriter struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
}

// OpenLog opens (appends to) path, creating its directory.
func OpenLog(path string, max int64) (*LogWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	w := &LogWriter{path: path, max: max}
	if err := w.open(); err != nil {
		return nil, err
	}
	return w, nil
}

func (w *LogWriter) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w.f, w.size = f, st.Size()
	return nil
}

// Write appends p, rotating first if needed. A failed rotation is not fatal:
// the write goes to the current file.
func (w *LogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	if w.size > 0 && w.size+int64(len(p)) > w.max {
		w.f.Close() // Windows cannot rename an open file
		w.f = nil
		os.Rename(w.path, w.path+".1") // replaces the old .1
		if err := w.open(); err != nil {
			return 0, err
		}
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

// Close closes the file.
func (w *LogWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}
