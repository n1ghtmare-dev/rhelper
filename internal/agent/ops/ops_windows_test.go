package ops

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"

	"golang.org/x/sys/windows"
)

func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false // no such process (or it is gone)
	}
	defer windows.CloseHandle(h)
	ev, _ := windows.WaitForSingleObject(h, 0)
	return ev == uint32(windows.WAIT_TIMEOUT)
}

// rawOutput runs command the way execOp does and returns the undecoded stdout.
func rawOutput(t *testing.T, shell, command string) []byte {
	t.Helper()
	cmd, err := shellCommand(context.Background(), shell, command)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	tree := newProcTree(cmd)
	if err := tree.start(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%s %q: %v (%q)", shell, command, err, out.Bytes())
	}
	tree.release()
	return out.Bytes()
}

// The shells must write UTF-8 themselves, whatever the system locale: the
// cp866 fallback in text() only rescues Russian Windows (on English Windows
// cmd used to turn Cyrillic into '?'), so check the bytes, not the decoded text.
func TestShellWritesUTF8(t *testing.T) {
	for _, c := range []struct{ shell, command, want string }{
		{"powershell", "Write-Output 'Привет Ёё'", "Привет Ёё\r\n"},
		{"cmd", "echo Привет Ёё", "Привет Ёё\r\n"},
	} {
		if got := rawOutput(t, c.shell, c.command); string(got) != c.want {
			t.Errorf("%s %q: raw stdout %q, want %q", c.shell, c.command, got, c.want)
		}
	}
	// External programs that follow the console code page see UTF-8 too
	// (chcp's message is localized: check the number only).
	if got := rawOutput(t, "cmd", "chcp"); !bytes.Contains(got, []byte("65001")) {
		t.Errorf("cmd: console code page not UTF-8: %q", got)
	}
}

// The command goes through two cmd.exe processes: it must still be parsed
// exactly once, like "cmd /d /s /c "<command>"".
func TestCmdParsesOnce(t *testing.T) {
	for _, c := range []struct{ command, want string }{
		{`echo a^&b`, "a&b\r\n"},
		{`echo "x & y" & echo z`, "\"x & y\" \r\nz\r\n"},
		{`echo a"b & echo c`, "a\"b & echo c\r\n"},
		{`echo 100%`, "100%\r\n"},
		{`echo %OS% %RHELPER_NO_SUCH_VAR%`, "Windows_NT %RHELPER_NO_SUCH_VAR%\r\n"},
		{`echo hi! !OS! ^^`, "hi! !OS! ^\r\n"},
		{`set Z=1& call echo %^Z%`, "1\r\n"},
		{`if 1==1 (echo yes) else (echo no)`, "yes\r\n"},
	} {
		if got := string(rawOutput(t, "cmd", c.command)); got != c.want {
			t.Errorf("%q: got %q, want %q", c.command, got, c.want)
		}
	}
}

// Exit codes of the command survive the outer cmd. An unknown command sets
// ERRORLEVEL 9009, but "cmd /c <unknown>" itself exits with 1, nested or not.
func TestCmdExitCode(t *testing.T) {
	for _, c := range []struct {
		command string
		want    int
	}{{"exit /b 5", 5}, {"rhelper-no-such-command", 1}, {"rhelper-no-such-command & call exit /b %^errorlevel%", 9009}} {
		if r := execOK(t, proto.ExecArgs{Shell: "cmd", Command: c.command}); r.ExitCode != c.want {
			t.Errorf("%q: exit code %d, want %d (stderr %q)", c.command, r.ExitCode, c.want, r.Stderr)
		}
	}
}

// A cmd.exe or chcp.com planted in the working directory is never run (the
// agent runs as SYSTEM, Cwd comes from the caller).
func TestCmdIgnoresPlantedBinaries(t *testing.T) {
	sys, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	whoami, err := os.ReadFile(filepath.Join(sys, "whoami.exe"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"cmd.exe", "chcp.com", "chcp.exe"} {
		if err := os.WriteFile(filepath.Join(dir, name), whoami, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := execOK(t, proto.ExecArgs{Shell: "cmd", Cwd: dir, Command: "echo Привет"})
	if r.ExitCode != 0 || r.Stdout != "Привет\r\n" {
		t.Fatalf("planted binary ran? exit %d stdout %q stderr %q", r.ExitCode, r.Stdout, r.Stderr)
	}
}

// A command must not notice that its PowerShell was started ahead of time.
func TestWarmPowerShellBehavesTheSame(t *testing.T) {
	dir := t.TempDir()
	run := func(command string, prepared bool) proto.ExecResult {
		t.Helper()
		a := proto.ExecArgs{Shell: "powershell", Command: command, Cwd: dir, TimeoutSec: 60}
		if !prepared {
			cmd, err := shellCommand(context.Background(), a.Shell, a.Command)
			if err != nil {
				t.Fatal(err)
			}
			cmd.Dir = a.Cwd
			out, errOut := newCappedBuffer(execOutputMax), newCappedBuffer(execOutputMax)
			cmd.Stdout, cmd.Stderr = out, errOut
			r, err := execResult(a.Shell, cmd, cmd.Run(), false, 0, out, errOut)
			if err != nil {
				t.Fatal(err)
			}
			return r.(proto.ExecResult)
		}
		w, err := startWarm()
		if err != nil {
			t.Fatal(err)
		}
		w.idle = time.NewTimer(time.Hour)
		warm.mu.Lock()
		warm.ready = append([]*warmShell{w}, warm.ready...)
		warm.mu.Unlock()
		r, ok := execWarm(context.Background(), context.Background(), a)
		if !ok {
			t.Fatal("the prepared PowerShell was not used")
		}
		res := r.(proto.ExecResult)
		res.DurationMs = 0
		return res
	}
	for _, c := range []string{
		"Write-Output 'Привет Ёё'; 'a \"b\" $x'",
		"exit 5",
		"cmd /c exit 3",
		"Get-Item C:\\nope-nope -ErrorAction SilentlyContinue",
		"(Get-Location).Path; [Environment]::CurrentDirectory; [IO.Path]::GetFullPath('a.txt')",
		"$input | Measure-Object | % Count; [Console]::In.ReadToEnd().Length",
		"Get-ChildItem Env:RHELPER* | % Name | Where-Object { $_ -ne 'RHELPER_EXEC' }",
		"[pscustomobject]@{A=1;B='два'}",
		"function f($a) { return $a + 1 }; f 2; $script:q = 7; $q",
		"@'\nline 1\nline 2\n'@\n1..3 | ForEach-Object {\n $_ * 2\n}",
		"[Console]::Error.WriteLine('oops'); 'x'",
	} {
		cold, hot := run(c, false), run(c, true)
		if cold != hot {
			t.Errorf("%s\n cold %+v\n warm %+v", c, cold, hot)
		}
	}
	// The text of an error names the place in the script, which differs.
	for _, c := range []string{"throw 'boom'", "if (", "Get-Item C:\\nope-nope", "$ErrorActionPreference='Stop'; Get-Item C:\\nope-nope; 'after'"} {
		cold, hot := run(c, false), run(c, true)
		if cold.ExitCode != hot.ExitCode || cold.Stdout != hot.Stdout || (cold.Stderr == "") != (hot.Stderr == "") {
			t.Errorf("%s\n cold %+v\n warm %+v", c, cold, hot)
		}
	}
}
