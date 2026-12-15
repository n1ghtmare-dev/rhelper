package winsvc

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestRotatingLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "agent.log")
	w, err := OpenLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	line := append(bytes.Repeat([]byte("a"), 39), '\n') // 40 bytes
	for i := 0; i < 2; i++ {
		if _, err := w.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path + ".1"); !os.IsNotExist(err) {
		t.Fatalf("rotated too early: %v", err)
	}
	// 80 + 40 > 100: the current file moves to .1, the line starts a new file.
	if _, err := w.Write(line); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path + ".1"); len(b) != 80 {
		t.Fatalf(".1 has %d bytes, want 80", len(b))
	}
	if b, _ := os.ReadFile(path); len(b) != 40 {
		t.Fatalf("log has %d bytes, want 40", len(b))
	}
	w.Close()

	// Reopening appends and counts the existing size.
	w, err = OpenLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for i := 0; i < 2; i++ {
		if _, err := w.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(path); len(b) != 40 {
		t.Fatalf("after reopen log has %d bytes, want 40 (rotated)", len(b))
	}
	if b, _ := os.ReadFile(path + ".1"); len(b) != 80 {
		t.Fatalf("after reopen .1 has %d bytes, want 80", len(b))
	}
}
