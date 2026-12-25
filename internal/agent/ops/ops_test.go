package ops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// call runs op through a dispatcher set up by Register, like the agent does.
func call(t *testing.T, op string, args any, out any) error {
	t.Helper()
	d := agent.NewDispatcher()
	Register(d)
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	resp := d.Handle(context.Background(), proto.Request{ID: "1", Op: op, Args: raw})
	if !resp.OK {
		return &opError{resp.Error}
	}
	if out != nil {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			t.Fatalf("decode %s result: %v (%s)", op, err, resp.Result)
		}
	}
	return nil
}

type opError struct{ msg string }

func (e *opError) Error() string { return e.msg }

func execOK(t *testing.T, a proto.ExecArgs) proto.ExecResult {
	t.Helper()
	var r proto.ExecResult
	if err := call(t, proto.OpExec, a, &r); err != nil {
		t.Fatalf("exec %q: %v", a.Command, err)
	}
	return r
}

func nativeShell() string {
	if runtime.GOOS == "windows" {
		return "cmd"
	}
	return "sh"
}

func TestExecEcho(t *testing.T) {
	r := execOK(t, proto.ExecArgs{Shell: nativeShell(), Command: "echo hi"})
	if !strings.Contains(r.Stdout, "hi") || r.ExitCode != 0 || r.TimedOut || r.Truncated {
		t.Fatalf("got %+v", r)
	}
}

func TestExecExitCode(t *testing.T) {
	r := execOK(t, proto.ExecArgs{Shell: nativeShell(), Command: "exit 3"})
	if r.ExitCode != 3 || r.TimedOut {
		t.Fatalf("got %+v", r)
	}
}

func TestExecStderrAndCwd(t *testing.T) {
	dir := t.TempDir()
	var a proto.ExecArgs
	if runtime.GOOS == "windows" {
		a = proto.ExecArgs{Shell: "powershell", Cwd: dir, Command: "[Console]::Error.WriteLine('oops'); (Get-Location).Path"}
	} else {
		a = proto.ExecArgs{Shell: "sh", Cwd: dir, Command: "echo oops >&2; pwd"}
	}
	r := execOK(t, a)
	if !strings.Contains(r.Stderr, "oops") {
		t.Fatalf("stderr %q", r.Stderr)
	}
	want, _ := filepath.EvalSymlinks(dir)
	got, _ := filepath.EvalSymlinks(strings.TrimSpace(r.Stdout))
	if !strings.EqualFold(got, want) {
		t.Fatalf("cwd %q, want %q", got, want)
	}
}

func TestExecBadShell(t *testing.T) {
	if err := call(t, proto.OpExec, proto.ExecArgs{Shell: "fish", Command: "echo"}, nil); err == nil {
		t.Fatal("unknown shell accepted")
	}
}

// RF2: a command that never ends is killed together with its children.
func TestExecTimeoutKillsTree(t *testing.T) {
	const timeout = 6 // seconds; PowerShell may take a few to start on a busy machine
	var a proto.ExecArgs
	if runtime.GOOS == "windows" {
		// ping's own output goes to a file so the PID is the first stdout line.
		out := filepath.Join(t.TempDir(), "ping.txt")
		a = proto.ExecArgs{Shell: "powershell", TimeoutSec: timeout, Command: "$p = Start-Process ping.exe -ArgumentList '-n','100','127.0.0.1' -NoNewWindow -PassThru -RedirectStandardOutput '" + out + "'; " +
			"[Console]::Out.WriteLine($p.Id); [Console]::Out.Flush(); Wait-Process -Id $p.Id"}
	} else {
		a = proto.ExecArgs{Shell: "sh", TimeoutSec: timeout, Command: "sleep 100 & echo $!; wait"}
	}
	start := time.Now()
	r := execOK(t, a)
	took := time.Since(start)
	if !r.TimedOut {
		t.Fatalf("not timed out: %+v", r)
	}
	if took >= (timeout+3)*time.Second {
		t.Fatalf("took %v", took)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(r.Stdout, "\n", 2)[0]))
	if err != nil || pid <= 0 {
		t.Fatalf("no child pid in stdout %q (stderr %q)", r.Stdout, r.Stderr)
	}
	deadline := time.Now().Add(3 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("child %d still alive", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// RF2: commands waiting for input see an empty stdin and do not hang.
func TestExecWaitsForInput(t *testing.T) {
	a := proto.ExecArgs{Shell: "sh", TimeoutSec: 20, Command: "read x; echo after"}
	if runtime.GOOS == "windows" {
		a = proto.ExecArgs{Shell: "powershell", TimeoutSec: 20, Command: "Read-Host 'x'; 'after'"}
	}
	start := time.Now()
	r := execOK(t, a)
	if r.TimedOut || time.Since(start) > 15*time.Second {
		t.Fatalf("hung: %+v after %v", r, time.Since(start))
	}
}

// RF3: huge output is cut to 1 MiB per stream, keeping head and tail.
func TestExecHugeOutput(t *testing.T) {
	a := proto.ExecArgs{Shell: "sh", TimeoutSec: 120, Command: "head -c 20971520 /dev/zero | tr '\\0' x; echo TAILMARK"}
	if runtime.GOOS == "windows" {
		a = proto.ExecArgs{Shell: "powershell", TimeoutSec: 120, Command: "$s = ('x' * 1048575) + \"`n\"; for ($i = 0; $i -lt 20; $i++) { [Console]::Out.Write($s) }; [Console]::Out.WriteLine('TAILMARK')"}
	}
	r := execOK(t, a)
	if !r.Truncated {
		t.Fatalf("not truncated, len %d", len(r.Stdout))
	}
	if len(r.Stdout) > 1<<20+200 {
		t.Fatalf("stdout len %d", len(r.Stdout))
	}
	if !strings.Contains(r.Stdout, "TAILMARK") || !strings.HasPrefix(r.Stdout, "xxxx") || !strings.Contains(r.Stdout, "обрезано") {
		t.Fatalf("bad head/tail: %q ... %q", r.Stdout[:20], r.Stdout[len(r.Stdout)-40:])
	}
}

// RF4: Cyrillic arrives as UTF-8 from PowerShell 5.1 and cmd (raw bytes are
// checked by TestShellWritesUTF8).
func TestExecCyrillic(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
	for _, a := range []proto.ExecArgs{
		{Shell: "powershell", Command: "Write-Output 'Привет'"},
		{Shell: "cmd", Command: "echo Привет"},
	} {
		r := execOK(t, a)
		if !strings.Contains(r.Stdout, "Привет") {
			t.Errorf("%s: stdout %q (stderr %q)", a.Shell, r.Stdout, r.Stderr)
		}
	}
}

func TestDecodeCP866(t *testing.T) {
	if got := decodeCP866([]byte{0x8F, 0xE0, 0xA8, 0xA2, 0xA5, 0xE2, ' ', 0xF0, 0xF1, 'a'}); got != "Привет Ёёa" {
		t.Fatalf("got %q", got)
	}
}

func TestCappedBuffer(t *testing.T) {
	b := newCappedBuffer(8)
	b.Write([]byte("0123"))
	b.Write([]byte("456789"))
	b.Write([]byte("ABCDEF"))
	out, trunc := b.Bytes()
	if !trunc || !bytes.HasPrefix(out, []byte("0123")) || !bytes.HasSuffix(out, []byte("CDEF")) || !bytes.Contains(out, []byte("обрезано 8 байт")) {
		t.Fatalf("got %q %v", out, trunc)
	}
	small := newCappedBuffer(8)
	small.Write([]byte("abc"))
	if out, trunc := small.Bytes(); trunc || string(out) != "abc" {
		t.Fatalf("got %q %v", out, trunc)
	}
}

func b64(p []byte) string { return base64.StdEncoding.EncodeToString(p) }

func TestFileWriteReadRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "b", "c.bin")
	data := []byte("привет\x00\xff binary")
	if err := call(t, proto.OpFileWrite, proto.FileWriteArgs{Path: p, DataB64: b64(data), Truncate: true, Final: true}, nil); err == nil {
		t.Fatal("write without mkdirs into missing dir succeeded")
	}
	var w proto.FileWriteResult
	if err := call(t, proto.OpFileWrite, proto.FileWriteArgs{Path: p, DataB64: b64(data), Mkdirs: true, Truncate: true, Final: true}, &w); err != nil {
		t.Fatal(err)
	}
	if w.Size != int64(len(data)) || w.Upload != "" {
		t.Fatalf("result %+v", w)
	}
	var r proto.FileReadResult
	if err := call(t, proto.OpFileRead, proto.FileReadArgs{Path: p}, &r); err != nil {
		t.Fatal(err)
	}
	got, _ := base64.StdEncoding.DecodeString(r.DataB64)
	if !bytes.Equal(got, data) || r.Size != int64(len(data)) || !r.EOF || r.Offset != 0 {
		t.Fatalf("got %q, result %+v", got, r)
	}
	if names := dirNames(t, filepath.Dir(p)); len(names) != 1 {
		t.Fatalf("files = %v, want only the target", names)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

// Chunked upload: the target appears only with the final chunk (atomic
// rename of the temp file), offsets are checked, chunked reads return
// offset/size/EOF.
func TestFileChunks(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "big.bin")
	data := make([]byte, 2*proto.FileChunkSize+12345)
	for i := range data {
		data[i] = byte(i * 7)
	}
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	upload := ""
	for off := 0; off < len(data); off += proto.FileChunkSize {
		end := min(off+proto.FileChunkSize, len(data))
		a := proto.FileWriteArgs{Path: p, DataB64: b64(data[off:end]), Offset: int64(off), Truncate: off == 0, Final: end == len(data), Upload: upload}
		var w proto.FileWriteResult
		if err := call(t, proto.OpFileWrite, a, &w); err != nil {
			t.Fatalf("chunk at %d: %v", off, err)
		}
		if w.Size != int64(end) {
			t.Fatalf("chunk at %d: size %d, want %d", off, w.Size, end)
		}
		if !a.Final {
			if !strings.HasPrefix(w.Upload, ".rh-upload-") {
				t.Fatalf("upload %q", w.Upload)
			}
			upload = w.Upload
			// Not final yet: the old target is untouched.
			if b, _ := os.ReadFile(p); string(b) != "old" {
				t.Fatalf("target changed before the final chunk (%d bytes)", len(b))
			}
		}
	}
	if b, err := os.ReadFile(p); err != nil || !bytes.Equal(b, data) {
		t.Fatalf("target: %d bytes, %v", len(b), err)
	}
	if names := dirNames(t, dir); len(names) != 1 {
		t.Fatalf("files = %v, want only the target", names)
	}

	// Chunked read.
	var got []byte
	for off := int64(0); ; {
		var r proto.FileReadResult
		if err := call(t, proto.OpFileRead, proto.FileReadArgs{Path: p, Offset: off}, &r); err != nil {
			t.Fatal(err)
		}
		chunk, _ := base64.StdEncoding.DecodeString(r.DataB64)
		if r.Offset != off || r.Size != int64(len(data)) || len(chunk) > proto.FileChunkSize {
			t.Fatalf("read at %d: offset %d size %d len %d", off, r.Offset, r.Size, len(chunk))
		}
		got = append(got, chunk...)
		off += int64(len(chunk))
		if r.EOF {
			break
		}
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("read back %d bytes, differ", len(got))
	}
	var r proto.FileReadResult
	if err := call(t, proto.OpFileRead, proto.FileReadArgs{Path: p, Offset: 10, Length: 5}, &r); err != nil {
		t.Fatal(err)
	}
	if chunk, _ := base64.StdEncoding.DecodeString(r.DataB64); !bytes.Equal(chunk, data[10:15]) || r.EOF {
		t.Fatalf("read 10+5: %v, %+v", chunk, r)
	}
	if err := call(t, proto.OpFileRead, proto.FileReadArgs{Path: p, Offset: int64(len(data)) + 1}, nil); err == nil {
		t.Fatal("read past the end accepted")
	}
	// Empty file: one read, EOF.
	empty := filepath.Join(dir, "empty")
	os.WriteFile(empty, nil, 0o644)
	if err := call(t, proto.OpFileRead, proto.FileReadArgs{Path: empty}, &r); err != nil || !r.EOF || r.Size != 0 {
		t.Fatalf("empty: %+v, %v", r, err)
	}
}

// A failed chunk (wrong offset, missing upload) drops the upload: no target,
// no temp file.
func TestFileChunkFailureLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "t.bin")
	var w proto.FileWriteResult
	if err := call(t, proto.OpFileWrite, proto.FileWriteArgs{Path: p, DataB64: b64([]byte("12345")), Truncate: true}, &w); err != nil {
		t.Fatal(err)
	}
	// Offset 3 but 5 bytes were received: refused, temp removed.
	err := call(t, proto.OpFileWrite, proto.FileWriteArgs{Path: p, DataB64: b64([]byte("x")), Offset: 3, Upload: w.Upload, Final: true}, nil)
	if err == nil || !strings.Contains(err.Error(), "offset") {
		t.Fatalf("err = %v", err)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("files after a failed chunk = %v, want none", names)
	}
	// The upload is gone: the next chunk fails as well.
	if err := call(t, proto.OpFileWrite, proto.FileWriteArgs{Path: p, DataB64: b64([]byte("x")), Offset: 5, Upload: w.Upload, Final: true}, nil); err == nil {
		t.Fatal("chunk of a dropped upload accepted")
	}
	// Uploads must be our own temp names; truncate only at 0.
	for _, a := range []proto.FileWriteArgs{
		{Path: p, Offset: 1, Upload: `..\evil`},
		{Path: p, Offset: 1, Upload: "config.json"},
		{Path: p, Offset: 1, Truncate: true, Upload: ".rh-upload-1"},
	} {
		if err := call(t, proto.OpFileWrite, a, nil); err == nil {
			t.Errorf("%+v accepted", a)
		}
	}
	// Abort removes the temp file of an upload given up.
	if err := call(t, proto.OpFileWrite, proto.FileWriteArgs{Path: p, DataB64: b64([]byte("12")), Truncate: true}, &w); err != nil {
		t.Fatal(err)
	}
	if err := call(t, proto.OpFileWrite, proto.FileWriteArgs{Path: p, Upload: w.Upload, Abort: true}, nil); err != nil {
		t.Fatal(err)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("files after abort = %v, want none", names)
	}
	// A chunk larger than FileChunkSize is refused.
	if err := call(t, proto.OpFileWrite, proto.FileWriteArgs{Path: p, DataB64: b64(make([]byte, proto.FileChunkSize+1)), Truncate: true, Final: true}, nil); err == nil {
		t.Fatal("oversized chunk accepted")
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("files = %v, want none", names)
	}
}

func TestFileReadTooBig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	size := int64(proto.FileReadMaxBytes + 1)
	if err := f.Truncate(size); err != nil {
		t.Fatal(err)
	}
	f.Close()
	err = call(t, proto.OpFileRead, proto.FileReadArgs{Path: p}, nil)
	if err == nil || !strings.Contains(err.Error(), strconv.FormatInt(size, 10)) {
		t.Fatalf("err = %v", err)
	}
}

func TestDownload(t *testing.T) {
	body := bytes.Repeat([]byte("rhelper-"), 100000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/f" {
			http.NotFound(w, r)
			return
		}
		w.Write(body)
	}))
	defer srv.Close()
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "file.bin")
	var res proto.DownloadResult
	if err := call(t, proto.OpDownload, proto.DownloadArgs{URL: srv.URL + "/f", Path: p}, &res); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	got, err := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("file mismatch: %v", err)
	}
	if res.SHA256 != hex.EncodeToString(sum[:]) || res.Size != int64(len(body)) {
		t.Fatalf("got %+v", res)
	}
	// A failed download leaves neither the target nor temp files behind.
	p2 := filepath.Join(dir, "sub", "missing.bin")
	if err := call(t, proto.OpDownload, proto.DownloadArgs{URL: srv.URL + "/nope", Path: p2}, nil); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "sub"))
	if len(entries) != 1 {
		t.Fatalf("leftovers: %v", entries)
	}
}

func TestSysInfo(t *testing.T) {
	var s proto.SysInfo
	if err := call(t, proto.OpSysInfo, nil, &s); err != nil {
		t.Fatal(err)
	}
	if s.OS != runtime.GOOS || s.Hostname == "" {
		t.Fatalf("got %+v", s)
	}
}

func TestFormatUptime(t *testing.T) {
	for d, want := range map[time.Duration]string{
		42 * time.Second:              "0m",
		5*time.Minute + 3*time.Second: "5m",
		3*time.Hour + 7*time.Minute:   "3h 7m",
		50*time.Hour + 1*time.Minute:  "2d 2h 1m",
	} {
		if got := FormatUptime(d); got != want {
			t.Errorf("FormatUptime(%v) = %q, want %q", d, got, want)
		}
	}
}

// A cancelled call (relay disconnect) stops the command and its children.
func TestExecCancelKillsTree(t *testing.T) {
	a := proto.ExecArgs{Shell: "sh", Command: "sleep 100 & echo $!; wait"}
	if runtime.GOOS == "windows" {
		out := filepath.Join(t.TempDir(), "ping.txt")
		a = proto.ExecArgs{Shell: "powershell", Command: "$p = Start-Process ping.exe -ArgumentList '-n','100','127.0.0.1' -NoNewWindow -PassThru -RedirectStandardOutput '" + out + "'; " +
			"[Console]::Out.WriteLine($p.Id); [Console]::Out.Flush(); Wait-Process -Id $p.Id"}
	}
	raw, _ := json.Marshal(a)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	_, err := execOp(ctx, raw)
	if err == nil || time.Since(start) > 8*time.Second {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
}

func TestExecPowerShellQuotes(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
	r := execOK(t, proto.ExecArgs{Shell: "powershell", Command: `Write-Output "x y"; Write-Output 'a"b'`})
	if !strings.Contains(r.Stdout, "x y") || !strings.Contains(r.Stdout, `a"b`) {
		t.Fatalf("stdout %q stderr %q", r.Stdout, r.Stderr)
	}
}

// R11: the pause (Dispatcher.CancelInFlight) kills a running exec with its
// whole process tree; the call answers device_paused.
func TestExecCancelledByPause(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid.txt")
	var a proto.ExecArgs
	if runtime.GOOS == "windows" {
		out := filepath.Join(dir, "ping.txt")
		a = proto.ExecArgs{Shell: "powershell", TimeoutSec: 60, Command: "$p = Start-Process ping.exe -ArgumentList '-n','100','127.0.0.1' -NoNewWindow -PassThru -RedirectStandardOutput '" + out + "'; " +
			"Set-Content -Path '" + pidFile + "' -Value $p.Id; Wait-Process -Id $p.Id"}
	} else {
		a = proto.ExecArgs{Shell: "sh", TimeoutSec: 60, Command: "sleep 100 & echo $! > '" + pidFile + "'; wait"}
	}
	d := agent.NewDispatcher()
	Register(d)
	raw, _ := json.Marshal(a)
	resps := make(chan proto.Response, 1)
	go func() { resps <- d.Handle(context.Background(), proto.Request{ID: "1", Op: proto.OpExec, Args: raw}) }()

	var pid int
	deadline := time.Now().Add(20 * time.Second)
	for pid == 0 {
		if b, err := os.ReadFile(pidFile); err == nil {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		if time.Now().After(deadline) {
			t.Fatal("the command never wrote its child's pid")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !processAlive(pid) {
		t.Fatalf("child %d not running before the pause", pid)
	}
	start := time.Now()
	if n := d.CancelInFlight(); n != 1 {
		t.Fatalf("CancelInFlight = %d, want 1", n)
	}
	select {
	case r := <-resps:
		if r.OK || r.Error != proto.ErrPaused {
			t.Fatalf("response %+v, want %s", r, proto.ErrPaused)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("exec not stopped by the pause")
	}
	if took := time.Since(start); took > 8*time.Second {
		t.Fatalf("stopping took %v", took)
	}
	deadline = time.Now().Add(3 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("child %d still alive after the pause", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
