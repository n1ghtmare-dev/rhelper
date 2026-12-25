package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/n1ghtmare-dev/rhelper/internal/agent"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/version"
)

// execOutputMax caps each of stdout and stderr (head half + tail half).
const execOutputMax = 1 << 20

// execWaitDelay bounds how long Wait waits for output pipes held open by
// leftover background processes after the command itself has exited/been killed.
const execWaitDelay = 3 * time.Second

// Register adds the device operations (exec, file_read, file_write,
// download, sysinfo) to d.
func Register(d *agent.Dispatcher) {
	d.Register(proto.OpExec, execOp)
	d.Register(proto.OpFileRead, fileRead)
	d.Register(proto.OpFileWrite, fileWrite)
	d.Register(proto.OpDownload, download)
	d.Register(proto.OpSysInfo, SysInfoHandler(version.Version, nil))
	registerNoDesktop(d) // screenshot, mouse, keyboard; see RegisterDesktop
}

// procTree is the platform-specific "command plus everything it spawns".
type procTree interface {
	start() error // starts cmd with the whole tree under control
	kill() error  // kills the whole tree (timeout or call cancelled)
	release()     // after Wait: frees resources, leaves detached children alone
}

func execOp(ctx context.Context, raw json.RawMessage) (any, error) {
	var a proto.ExecArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	a = a.Normalized()
	if strings.TrimSpace(a.Command) == "" {
		return nil, errors.New("command is required")
	}

	tctx, cancel := context.WithTimeout(ctx, time.Duration(a.TimeoutSec)*time.Second)
	defer cancel()
	if res, ok := execWarm(ctx, tctx, a); ok {
		return res, ctx.Err()
	}
	cmd, err := shellCommand(tctx, a.Shell, a.Command)
	if err != nil {
		return nil, err
	}
	cmd.Dir = a.Cwd
	// Marks "started by Claude": service-install/-uninstall then relaunch
	// themselves outside the exec job (Windows), see agent.NeedsDetach.
	// cmd.Environ keeps variables shellCommand may have set.
	cmd.Env = append(cmd.Environ(), agent.EnvExec+"=1")
	cmd.Stdin = nil // os/exec connects nil stdin to os.DevNull: Read-Host, pause etc. get EOF
	stdout, stderr := newCappedBuffer(execOutputMax), newCappedBuffer(execOutputMax)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = execWaitDelay
	tree := newProcTree(cmd)
	cmd.Cancel = tree.kill

	began := time.Now()
	if err := tree.start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", cmd.Path, err)
	}
	werr := cmd.Wait()
	tree.release()
	if ctx.Err() != nil {
		return nil, ctx.Err() // the call itself was abandoned (relay gone)
	}
	timedOut := errors.Is(tctx.Err(), context.DeadlineExceeded)
	return execResult(a.Shell, cmd, werr, timedOut, time.Since(began), stdout, stderr)
}

// execResult describes a finished command.
func execResult(shell string, cmd *exec.Cmd, werr error, timedOut bool, took time.Duration, stdout, stderr *cappedBuffer) (any, error) {
	res := proto.ExecResult{DurationMs: took.Milliseconds(), TimedOut: timedOut}
	var exitErr *exec.ExitError
	switch {
	case res.TimedOut:
		res.ExitCode = -1
	case werr == nil || errors.Is(werr, exec.ErrWaitDelay):
		res.ExitCode = cmd.ProcessState.ExitCode()
	case errors.As(werr, &exitErr):
		res.ExitCode = exitErr.ExitCode()
	default:
		return nil, werr
	}

	cp866 := shell == "cmd"
	var t1, t2 bool
	res.Stdout, t1 = stdout.text(cp866)
	res.Stderr, t2 = stderr.text(cp866)
	res.Truncated = t1 || t2
	return res, nil
}

// cappedBuffer keeps the first max/2 and the last max/2 bytes written to it.
type cappedBuffer struct {
	mu    sync.Mutex
	half  int
	head  []byte
	ring  []byte // last bytes, circular once full
	pos   int    // next write position in ring when full
	full  bool
	total int64
}

func newCappedBuffer(max int) *cappedBuffer {
	return &cappedBuffer{half: max / 2}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	b.total += int64(n)
	if room := b.half - len(b.head); room > 0 {
		k := min(room, len(p))
		b.head = append(b.head, p[:k]...)
		p = p[k:]
	}
	if len(p) >= b.half {
		b.ring = append(b.ring[:0], p[len(p)-b.half:]...)
		b.pos, b.full = 0, true
		return n, nil
	}
	for len(p) > 0 {
		if !b.full {
			k := min(b.half-len(b.ring), len(p))
			b.ring = append(b.ring, p[:k]...)
			p = p[k:]
			if len(b.ring) == b.half {
				b.full, b.pos = true, 0
			}
			continue
		}
		k := copy(b.ring[b.pos:], p)
		p = p[k:]
		b.pos = (b.pos + k) % b.half
	}
	return n, nil
}

// parts returns the kept head, the kept tail and how many bytes were dropped.
func (b *cappedBuffer) parts() (head, tail []byte, dropped int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	head = append([]byte(nil), b.head...)
	if b.full {
		tail = append(append([]byte(nil), b.ring[b.pos:]...), b.ring[:b.pos]...)
	} else {
		tail = append([]byte(nil), b.ring...)
	}
	return head, tail, b.total - int64(len(head)+len(tail))
}

func truncMarker(dropped int64) string {
	return fmt.Sprintf("\n…[обрезано %d байт]…\n", dropped)
}

// Bytes returns the kept output with a marker where bytes were dropped.
func (b *cappedBuffer) Bytes() ([]byte, bool) {
	head, tail, dropped := b.parts()
	if dropped == 0 {
		return append(head, tail...), false
	}
	return append(append(head, truncMarker(dropped)...), tail...), true
}

// text renders the output as UTF-8. Output that is not valid UTF-8 is decoded
// as cp866 when cp866 is set (console tools that ignore the UTF-8 console
// code page and write OEM bytes on Russian Windows).
func (b *cappedBuffer) text(cp866 bool) (string, bool) {
	head, tail, dropped := b.parts()
	if dropped > 0 {
		// Cuts may split a multi-byte rune: drop the partial bytes.
		head = trimPartialEnd(head)
		tail = trimPartialStart(tail)
	}
	useCP866 := cp866 && !(utf8.Valid(head) && utf8.Valid(tail))
	conv := func(p []byte) string {
		if useCP866 {
			return decodeCP866(p)
		}
		return strings.ToValidUTF8(string(p), "�")
	}
	if dropped == 0 {
		return conv(append(head, tail...)), false
	}
	return conv(head) + truncMarker(dropped) + conv(tail), true
}

// trimPartialEnd drops an incomplete UTF-8 sequence at the end of p.
func trimPartialEnd(p []byte) []byte {
	for i := 1; i <= utf8.UTFMax && i <= len(p); i++ {
		c := p[len(p)-i]
		if c < 0x80 {
			return p // ASCII: nothing partial
		}
		if utf8.RuneStart(c) {
			if !utf8.FullRune(p[len(p)-i:]) {
				return p[:len(p)-i]
			}
			return p
		}
	}
	return p
}

// trimPartialStart drops UTF-8 continuation bytes at the start of p.
func trimPartialStart(p []byte) []byte {
	for i := 0; i < utf8.UTFMax && i < len(p); i++ {
		if utf8.RuneStart(p[i]) {
			return p[i:]
		}
	}
	return p
}

// cp866High maps bytes 0x80..0xFF of code page 866 to Unicode.
var cp866High = []rune("АБВГДЕЖЗИЙКЛМНОПРСТУФХЦЧШЩЪЫЬЭЮЯ" +
	"абвгдежзийклмноп" +
	"░▒▓│┤╡╢╖╕╣║╗╝╜╛┐" +
	"└┴┬├─┼╞╟╚╔╩╦╠═╬╧" +
	"╨╤╥╙╘╒╓╫╪┘┌█▄▌▐▀" +
	"рстуфхцчшщъыьэюя" +
	"ЁёЄєЇїЎў°∙·√№¤■ ")

func decodeCP866(p []byte) string {
	var sb strings.Builder
	sb.Grow(len(p) * 2)
	for _, c := range p {
		if c < 0x80 {
			sb.WriteByte(c)
		} else {
			sb.WriteRune(cp866High[c-0x80])
		}
	}
	return sb.String()
}
