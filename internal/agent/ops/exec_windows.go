package ops

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// cmdEnvVar carries the command from the outer to the inner cmd.exe.
const cmdEnvVar = "RHELPER_CMD"

// shellCommand builds the command for shell ("" = powershell).
func shellCommand(ctx context.Context, shell, command string) (*exec.Cmd, error) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	switch shell {
	case "", "powershell":
		ps := filepath.Join(sys, `WindowsPowerShell\v1.0\powershell.exe`)
		return exec.CommandContext(ctx, ps, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
			"-Command", "[Console]::OutputEncoding=[Text.Encoding]::UTF8; $ProgressPreference='SilentlyContinue'; "+command), nil
	case "cmd":
		// cmd.exe converts the output of its internal commands (echo, dir,
		// type...) to bytes with the console code page it caches at startup:
		// a "chcp 65001" inside the same cmd changes the console but not that
		// cache, so the output stays in the OEM code page (cp866 on Russian
		// Windows, cp437 with '?' for Cyrillic on English Windows). Hence two
		// processes: the outer cmd switches the console to UTF-8, then starts
		// the inner cmd, which caches 65001 and runs the command. External
		// programs that follow the console code page also write UTF-8.
		//
		// The command reaches the inner cmd through an environment variable
		// expanded with delayed expansion (/v:on): the expanded text is not
		// parsed again by the outer cmd (no second %var%, ^, &, quote
		// processing), so the inner cmd sees exactly what a direct
		// "cmd /d /s /c "<command>"" would.
		//
		// chcp and the inner cmd are given by full path: a bare name would be
		// looked up in the working directory (the caller's Cwd) first.
		cmdExe := filepath.Join(sys, "cmd.exe")
		c := exec.CommandContext(ctx, cmdExe)
		c.Env = append(os.Environ(), cmdEnvVar+"="+command)
		c.SysProcAttr = &syscall.SysProcAttr{
			CmdLine: `cmd.exe /d /v:on /s /c ""` + filepath.Join(sys, "chcp.com") + `" 65001 >nul & "` +
				cmdExe + `" /d /s /c "!` + cmdEnvVar + `!""`,
		}
		return c, nil
	}
	return nil, fmt.Errorf("shell %q is not supported on windows (use powershell or cmd)", shell)
}

var procNtResumeProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess")

// jobTree runs the command inside a Job Object so the whole process tree
// (including grandchildren) can be killed at once. The process is created
// suspended and resumed only after it is in the job, so nothing it spawns
// can escape. Should the job fail (e.g. a restricted parent job), the tree is
// killed with taskkill /T instead.
type jobTree struct {
	cmd *exec.Cmd
	mu  sync.Mutex
	job windows.Handle // 0 when the job could not be set up
}

func newProcTree(cmd *exec.Cmd) procTree {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// The agent runs as a service: never flash console windows.
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED
	return &jobTree{cmd: cmd}
}

func (t *jobTree) start() error {
	if err := t.cmd.Start(); err != nil {
		return err
	}
	pid := uint32(t.cmd.Process.Pid)
	ph, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_SUSPEND_RESUME, false, pid)
	if err != nil {
		t.cmd.Process.Kill()
		t.cmd.Wait()
		return fmt.Errorf("open process: %w", err)
	}
	defer windows.CloseHandle(ph)

	job, err := newKillOnCloseJob()
	if err == nil {
		if err = windows.AssignProcessToJobObject(job, ph); err != nil {
			windows.CloseHandle(job)
		}
	}
	if err != nil {
		slog.Warn("exec: job object unavailable, falling back to taskkill", "err", err)
	} else {
		t.mu.Lock()
		t.job = job
		t.mu.Unlock()
	}

	if err := procNtResumeProcess.Find(); err != nil {
		t.kill()
		t.cmd.Wait()
		return err
	}
	if st, _, _ := procNtResumeProcess.Call(uintptr(ph)); st != 0 {
		t.kill()
		t.cmd.Wait()
		return fmt.Errorf("resume process: NTSTATUS 0x%08x", st)
	}
	return nil
}

func newKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	// BREAKAWAY_OK: "rh-agent service-install/-uninstall" started by Claude
	// relaunch themselves out of the job (CREATE_BREAKAWAY_FROM_JOB), so
	// stopping the service does not kill them half-way.
	if err := setJobLimits(job, windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE|windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK); err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func setJobLimits(job windows.Handle, flags uint32) error {
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: flags},
	}
	_, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	return err
}

// kill terminates every process in the job (timeout or cancelled call).
func (t *jobTree) kill() error {
	t.mu.Lock()
	job := t.job
	t.mu.Unlock()
	if job != 0 {
		if err := windows.TerminateJobObject(job, 1); err == nil {
			return nil
		}
	}
	pid := strconv.Itoa(t.cmd.Process.Pid)
	// Full path: never a taskkill.exe found through PATH or the working dir.
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return t.cmd.Process.Kill()
	}
	tk := exec.Command(filepath.Join(sys, "taskkill.exe"), "/T", "/F", "/PID", pid)
	tk.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	tk.Run()
	return t.cmd.Process.Kill()
}

// release closes the job. After a normal exit, processes the command
// deliberately left running (Start-Process, start) survive: the
// kill-on-close limit is lifted first. If the agent itself dies, the still
// set limit takes the whole tree down with it.
func (t *jobTree) release() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.job == 0 {
		return
	}
	setJobLimits(t.job, 0)
	windows.CloseHandle(t.job)
	t.job = 0
}
