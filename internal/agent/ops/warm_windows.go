package ops

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"golang.org/x/sys/windows"
)

// Starting powershell.exe takes from 0.2 s to more than a second, usually
// longer than the command itself. So once a PowerShell command has come, the
// next powershell.exe is started ahead of time and waits for its command on
// stdin. Every command still gets a process of its own; an unused one goes
// away after warmIdle, so nothing stays running on a device nobody works with.
// Two are kept, for commands that come one right after another.

// warmIdle: how long a started PowerShell waits for a command.
const warmIdle = 3 * time.Minute

// warmScript reads {"c": command, "d": directory} in base64 from stdin and
// runs the command the way "-Command" does.
//
// What nearly every command needs is loaded while waiting: that is most of the
// time a short command takes (measured: 150 ms → 26 ms).
const warmScript = `[Console]::OutputEncoding=[Text.Encoding]::UTF8;$ProgressPreference='SilentlyContinue';` +
	`try{$null='{"c":""}'|ConvertFrom-Json;$null=Invoke-Expression '1';$null=Get-Process -Id $PID|Format-Table|Out-String;Import-Module CimCmdlets}catch{};$Error.Clear();` +
	`$__rh=[Console]::In.ReadLine();if($null -eq $__rh){exit 0};` +
	`$__rh=[Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($__rh))|ConvertFrom-Json;` +
	`if($__rh.d){Set-Location -LiteralPath $__rh.d;[Environment]::CurrentDirectory=$__rh.d};` +
	// "-Command" exits with 1 if the last command failed; Invoke-Expression hides that.
	"$__rh=$__rh.c+\"`nif(-not `$?){exit 1}\";Invoke-Expression $__rh"

// warmShell is a started PowerShell waiting for its command.
type warmShell struct {
	cmd            *exec.Cmd
	stdin          io.WriteCloser
	stdout, stderr *cappedBuffer
	cancel         context.CancelFunc // kills the process tree
	idle           *time.Timer
	done           chan error // cmd.Wait
}

var warm struct {
	mu       sync.Mutex
	ready    []*warmShell // the one started first is the first to be used
	starting int
}

// warmCount is how many shells to keep: each takes some 80 MB, so only one
// where memory is short.
func warmCount() int {
	type memoryStatusEx struct {
		length, load                                                               uint32
		totalPhys, availPhys, totalPage, availPage, totalVirt, availVirt, availExt uint64
	}
	m := memoryStatusEx{}
	m.length = uint32(unsafe.Sizeof(m))
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m))); r == 0 || m.availPhys < 1<<30 {
		return 1
	}
	return 2
}

var procGlobalMemoryStatusEx = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")

func startWarm() (*warmShell, error) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &warmShell{cancel: cancel, stdout: newCappedBuffer(execOutputMax), stderr: newCappedBuffer(execOutputMax), done: make(chan error, 1)}
	w.cmd = exec.CommandContext(ctx, filepath.Join(sys, `WindowsPowerShell\v1.0\powershell.exe`),
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", warmScript)
	w.cmd.Env = append(w.cmd.Environ(), agent.EnvExec+"=1") // as in execOp
	w.cmd.Stdout, w.cmd.Stderr = w.stdout, w.stderr
	w.cmd.WaitDelay = execWaitDelay
	tree := newProcTree(w.cmd)
	w.cmd.Cancel = tree.kill
	if w.stdin, err = w.cmd.StdinPipe(); err == nil {
		err = tree.start()
	}
	if err != nil {
		cancel()
		return nil, err
	}
	go func() {
		err := w.cmd.Wait()
		tree.release()
		cancel()
		w.done <- err
	}()
	return w, nil
}

// prepareWarm starts shells in the background until enough of them wait.
func prepareWarm() {
	want := warmCount()
	warm.mu.Lock()
	defer warm.mu.Unlock()
	for ; len(warm.ready)+warm.starting < want; warm.starting++ {
		go addWarm()
	}
}

func addWarm() {
	w, err := startWarm()
	warm.mu.Lock()
	defer warm.mu.Unlock()
	warm.starting--
	if err != nil {
		slog.Warn("exec: cannot start PowerShell ahead of time", "err", err)
		return
	}
	warm.ready = append(warm.ready, w)
	w.idle = time.AfterFunc(warmIdle, func() {
		warm.mu.Lock()
		i := slices.Index(warm.ready, w)
		if i >= 0 {
			warm.ready = slices.Delete(warm.ready, i, i+1)
		}
		warm.mu.Unlock()
		if i >= 0 {
			w.cancel()
		}
	})
}

// takeWarm returns a waiting PowerShell that has been given the command, or
// nil if there is none: then one is started the usual way.
func takeWarm(command, dir string) *warmShell {
	warm.mu.Lock()
	if len(warm.ready) == 0 {
		warm.mu.Unlock()
		return nil
	}
	w := warm.ready[0]
	warm.ready = slices.Delete(warm.ready, 0, 1)
	warm.mu.Unlock()
	w.idle.Stop()
	select {
	case <-w.done:
		return nil // died while waiting
	default:
	}
	b, err := json.Marshal(map[string]string{"c": command, "d": dir})
	if err == nil {
		_, err = io.WriteString(w.stdin, base64.StdEncoding.EncodeToString(b)+"\n")
	}
	// The command itself finds an empty stdin, as with a usual start.
	w.stdin.Close()
	if err != nil {
		w.cancel()
		return nil
	}
	return w
}

// execWarm runs a PowerShell command in the process that waits for one; ok
// is false if there is none. tctx is ctx with the command's timeout. Either
// way the process for the next command is prepared.
func execWarm(ctx, tctx context.Context, a proto.ExecArgs) (res any, ok bool) {
	if a.Shell != "" && a.Shell != "powershell" {
		return nil, false
	}
	defer prepareWarm()
	if a.Cwd != "" {
		if st, err := os.Stat(a.Cwd); err != nil || !st.IsDir() {
			return nil, false // the usual start reports it
		}
	}
	began := time.Now()
	w := takeWarm(a.Command, a.Cwd)
	if w == nil {
		return nil, false
	}
	var werr error
	select {
	case werr = <-w.done:
	case <-tctx.Done():
		w.cancel()
		werr = <-w.done
	}
	if ctx.Err() != nil {
		return nil, true // abandoned; the caller returns ctx.Err()
	}
	r, err := execResult(a.Shell, w.cmd, werr, tctx.Err() != nil, time.Since(began), w.stdout, w.stderr)
	if err != nil {
		slog.Warn("exec: prepared PowerShell failed", "err", err)
		return proto.ExecResult{ExitCode: -1, Stderr: err.Error()}, true
	}
	return r, true
}
