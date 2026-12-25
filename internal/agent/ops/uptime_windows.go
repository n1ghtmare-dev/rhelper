package ops

import (
	"runtime"
	"time"

	"golang.org/x/sys/windows"
)

var procGetTickCount64 = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetTickCount64")

// systemUptime uses GetTickCount64 (milliseconds since boot).
func systemUptime() (time.Duration, error) {
	if err := procGetTickCount64.Find(); err != nil {
		return 0, err
	}
	lo, hi, _ := procGetTickCount64.Call()
	ms := uint64(lo)
	if runtime.GOARCH == "386" {
		// On x86 the return value spans EDX:EAX, even after 49.7 days.
		ms |= uint64(hi) << 32
	}
	return time.Duration(ms) * time.Millisecond, nil
}
