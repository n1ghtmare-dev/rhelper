// Package mcpserver exposes the relay's devices to Claude Code as MCP tools.
package mcpserver

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
	"github.com/n1ghtmare-dev/rhelper/internal/version"
)

const instructions = `RHelper: управление устройствами пользователя (Windows/Linux/macOS) через посредника.
Начинай с rh_devices. Новое устройство: пользователь запускает установщик и называет 6-значный код — вызови rh_pair.
Команды — rh_exec (на Windows по умолчанию PowerShell). Экран: rh_screenshot, затем rh_click/rh_mouse/rh_type/rh_keys
в пикселях последнего скриншота; после действий делай новый скриншот, чтобы проверить результат.
Параметр device — имя или id устройства.`

// New builds the MCP server with all rh_* tools backed by c.
func New(c *client.Client) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "rhelper", Title: "RHelper", Version: version.Version},
		&mcp.ServerOptions{Instructions: instructions})
	t := &tools{c: c}

	mcp.AddTool(s, &mcp.Tool{Name: "rh_devices",
		Description: "Список привязанных устройств: имя, id, онлайн/офлайн (с какого времени), пауза, ОС, версия агента."},
		t.devices)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_pair",
		Description: "Привязать новое устройство по 6-значному коду, который показал установщик/`rh-agent pair` на нём (например 482-913; живёт 10 минут). name — как называть устройство дальше."},
		t.pair)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_rename", Description: "Переименовать устройство."}, t.rename)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_unpair",
		Description: "Отвязать устройство: посредник забывает его, агент теряет доступ (повторная привязка — новым кодом). Спроси пользователя перед вызовом."},
		t.unpair)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_exec",
		Description: "Выполнить команду на устройстве и вернуть stdout, stderr и код выхода. Оболочка по умолчанию: powershell на Windows, bash на Linux/macOS (можно cmd или sh). " +
			"stdin пустой — интерактивные команды (Read-Host, pause, установщики без тихого режима) не дождутся ввода и будут убиты по таймауту. " +
			"timeout_sec по умолчанию 120, максимум 3600; по таймауту убивается всё дерево процессов и возвращается уже собранный вывод. Вывод каждого потока обрезается до 1 МиБ. " +
			"Команда выполняется от имени службы агента (SYSTEM на Windows, root на Linux), без доступа к рабочему столу пользователя."},
		t.exec)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_sysinfo",
		Description: "Сведения об устройстве: ОС, архитектура, имя хоста, версия агента, аптайм, вошедший пользователь, доступен ли рабочий стол (скриншоты и ввод)."},
		t.sysinfo)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_screenshot",
		Description: "Скриншот экрана устройства (PNG, длинная сторона ≤1600 px). По умолчанию все мониторы одним кадром. " +
			"Координаты для rh_click и rh_mouse задаются в пикселях именно этого (последнего) скриншота — масштаб и DPI агент пересчитает сам. " +
			"Нужен вошедший в систему пользователь."},
		t.screenshot)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_click",
		Description: "Клик мышью в точке (x, y) — пиксели последнего rh_screenshot (сначала сделай скриншот). button: left (по умолчанию), right, middle; double=true — двойной клик левой кнопкой."},
		t.click)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_mouse",
		Description: "Низкоуровневое действие мыши: move, down, up (перетаскивание: move → down → move → up), scroll (dy: колёсико, положительное — вверх), click, double, right, middle. " +
			"x, y — пиксели последнего rh_screenshot."},
		t.mouse)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_type",
		Description: "Напечатать текст (любой язык, в т.ч. кириллица) в активное окно устройства, как с клавиатуры. Для сочетаний клавиш — rh_keys."},
		t.typeText)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_keys",
		Description: "Нажать сочетание клавиш, например enter, esc, tab, ctrl+c, alt+f4, win+r, ctrl+shift+esc, ctrl+alt+del. " +
			"Имена: ctrl, alt, shift, win, enter, esc, tab, space, backspace, delete, up, down, left, right, home, end, pageup, pagedown, f1–f12, a–z, 0–9."},
		t.keys)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_push_file",
		Description: "Отправить локальный файл (на этом компьютере, до 50 МиБ; local_path — абсолютный путь) на устройство в remote_path; недостающие каталоги создаются, существующий файл заменяется целиком только после успешной передачи. Большие файлы лучше выложить по URL и использовать rh_fetch_url."},
		t.pushFile)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_pull_file",
		Description: "Скачать файл с устройства (до 50 МиБ) в local_path на этом компьютере (абсолютный путь); каталоги создаются, существующий файл заменяется только после успешной передачи."},
		t.pullFile)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_fetch_url",
		Description: "Устройство само скачивает http(s)-URL в remote_path (без ограничения 50 МиБ, до 30 минут). Возвращает размер и SHA-256."},
		t.fetchURL)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_update",
		Description: "Обновить агент на устройстве до последней версии с посредника. device=\"all\" — все онлайн-устройства. Агент после обновления перезапускается (несколько секунд офлайн)."},
		t.update)
	return s
}

type tools struct{ c *client.Client }

// result is the plain-text tool result.
func result(format string, a ...any) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf(format, a...)}}}
}

func required(name, v string) error {
	if strings.TrimSpace(v) == "" {
		return fmt.Errorf("параметр %s обязателен", name)
	}
	return nil
}

// --- devices ---

type noArgs struct{}

func describe(d client.Device) string {
	var b strings.Builder
	fmt.Fprintf(&b, "- %s (id %s): ", d.Name, d.ID)
	switch {
	case d.Online:
		b.WriteString("онлайн")
	case d.LastSeen != nil:
		b.WriteString("офлайн с " + d.LastSeen.Local().Format("02.01.2006 15:04"))
	default:
		b.WriteString("офлайн, ещё не подключалось")
	}
	if d.Paused {
		b.WriteString(", НА ПАУЗЕ (пользователь приостановил управление)")
	}
	if d.OS != "" {
		b.WriteString(", " + d.OS)
	}
	if d.Version != "" {
		b.WriteString(", агент " + d.Version)
	}
	return b.String()
}

func (t *tools) devices(ctx context.Context, _ *mcp.CallToolRequest, _ noArgs) (*mcp.CallToolResult, any, error) {
	list, err := t.c.Devices(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(list) == 0 {
		return result("Привязанных устройств нет. Попроси пользователя запустить установщик на устройстве и назвать код, затем вызови rh_pair."), nil, nil
	}
	lines := make([]string, 0, len(list))
	for _, d := range list {
		lines = append(lines, describe(d))
	}
	return result("Устройства (%d):\n%s", len(list), strings.Join(lines, "\n")), nil, nil
}

type pairArgs struct {
	Code string `json:"code" jsonschema:"код привязки с экрана устройства, 6 цифр, например 482-913"`
	Name string `json:"name" jsonschema:"имя устройства, например home-pc или ноутбук-мамы"`
}

func (t *tools) pair(ctx context.Context, _ *mcp.CallToolRequest, a pairArgs) (*mcp.CallToolResult, any, error) {
	if err := errors.Join(required("code", a.Code), required("name", a.Name)); err != nil {
		return nil, nil, err
	}
	d, err := t.c.Claim(ctx, strings.TrimSpace(a.Code), strings.TrimSpace(a.Name))
	if err != nil {
		return nil, nil, err
	}
	return result("Устройство %s привязано (id %s). Агент подключится через несколько секунд — проверь rh_devices.", d.Name, d.ID), nil, nil
}

type renameArgs struct {
	Device string `json:"device" jsonschema:"имя или id устройства"`
	Name   string `json:"name" jsonschema:"новое имя"`
}

func (t *tools) rename(ctx context.Context, _ *mcp.CallToolRequest, a renameArgs) (*mcp.CallToolResult, any, error) {
	if err := errors.Join(required("device", a.Device), required("name", a.Name)); err != nil {
		return nil, nil, err
	}
	d, err := t.c.Rename(ctx, a.Device, strings.TrimSpace(a.Name))
	if err != nil {
		return nil, nil, err
	}
	return result("Готово: %s теперь называется %s.", a.Device, d.Name), nil, nil
}

type deviceArgs struct {
	Device string `json:"device" jsonschema:"имя или id устройства"`
}

func (t *tools) unpair(ctx context.Context, _ *mcp.CallToolRequest, a deviceArgs) (*mcp.CallToolResult, any, error) {
	if err := required("device", a.Device); err != nil {
		return nil, nil, err
	}
	if err := t.c.Remove(ctx, a.Device); err != nil {
		return nil, nil, err
	}
	return result("Устройство %s отвязано.", a.Device), nil, nil
}

// --- exec, sysinfo ---

type execArgs struct {
	Device     string `json:"device" jsonschema:"имя или id устройства"`
	Command    string `json:"command" jsonschema:"команда (скрипт) для оболочки"`
	Shell      string `json:"shell,omitempty" jsonschema:"powershell или cmd (Windows), bash или sh (Linux/macOS); по умолчанию powershell на Windows и bash на остальных"`
	Cwd        string `json:"cwd,omitempty" jsonschema:"рабочий каталог на устройстве"`
	TimeoutSec int    `json:"timeout_sec,omitempty" jsonschema:"таймаут в секундах, по умолчанию 120, максимум 3600"`
}

func (t *tools) exec(ctx context.Context, _ *mcp.CallToolRequest, a execArgs) (*mcp.CallToolResult, any, error) {
	if err := errors.Join(required("device", a.Device), required("command", a.Command)); err != nil {
		return nil, nil, err
	}
	shell := strings.ToLower(strings.TrimSpace(a.Shell))
	if shell == "" {
		d, err := t.c.Find(ctx, a.Device)
		if err != nil {
			return nil, nil, err
		}
		shell = "bash"
		if d.OS == "windows" || d.OS == "" { // "" — never connected; the call will fail as offline anyway
			shell = "powershell"
		}
	}
	args := proto.ExecArgs{Shell: shell, Command: a.Command, Cwd: a.Cwd, TimeoutSec: a.TimeoutSec}.Normalized()
	var r proto.ExecResult
	if err := t.c.Call(ctx, a.Device, proto.OpExec, args, &r); err != nil {
		return nil, nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "exit %d (%s, %s)", r.ExitCode, shell, (time.Duration(r.DurationMs) * time.Millisecond).String())
	if r.TimedOut {
		fmt.Fprintf(&b, "\nПРЕРВАНО ПО ТАЙМАУТУ (%d с): дерево процессов убито, ниже — вывод до этого момента", args.TimeoutSec)
	}
	if r.Truncated {
		b.WriteString("\nвывод обрезан (лимит 1 МиБ на поток, сохранены начало и конец)")
	}
	if r.Stdout != "" {
		b.WriteString("\n--- stdout ---\n" + r.Stdout)
	}
	if r.Stderr != "" {
		b.WriteString("\n--- stderr ---\n" + r.Stderr)
	}
	if r.Stdout == "" && r.Stderr == "" {
		b.WriteString("\n(вывода нет)")
	}
	return result("%s", b.String()), nil, nil
}

func (t *tools) sysinfo(ctx context.Context, _ *mcp.CallToolRequest, a deviceArgs) (*mcp.CallToolResult, any, error) {
	if err := required("device", a.Device); err != nil {
		return nil, nil, err
	}
	var si proto.SysInfo
	if err := t.c.Call(ctx, a.Device, proto.OpSysInfo, nil, &si); err != nil {
		return nil, nil, err
	}
	desk := "нет (никто не вошёл — доступны только команды)"
	if si.Desktop {
		desk = "да"
	}
	return result("ОС: %s/%s\nХост: %s\nАгент: %s\nАптайм: %s\nПользователь: %s\nРабочий стол: %s",
		si.OS, si.Arch, si.Hostname, si.Version, si.Uptime, si.User, desk), nil, nil
}

// --- screen and input ---

type screenshotArgs struct {
	Device  string `json:"device" jsonschema:"имя или id устройства"`
	Display *int   `json:"display,omitempty" jsonschema:"номер монитора с 0; не указан или -1 — все мониторы одним кадром"`
}

func (t *tools) screenshot(ctx context.Context, _ *mcp.CallToolRequest, a screenshotArgs) (*mcp.CallToolResult, any, error) {
	if err := required("device", a.Device); err != nil {
		return nil, nil, err
	}
	args := proto.ScreenshotArgs{Display: -1}
	if a.Display != nil {
		args.Display = *a.Display
	}
	var shot proto.Screenshot
	if err := t.c.Call(ctx, a.Device, proto.OpScreenshot, args, &shot); err != nil {
		return nil, nil, err
	}
	png, err := base64.StdEncoding.DecodeString(shot.PNGB64)
	if err != nil || len(png) == 0 {
		return nil, nil, fmt.Errorf("устройство %s прислало повреждённый скриншот", a.Device)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.TextContent{Text: fmt.Sprintf("Скриншот %s: %d×%d px (масштаб %.3g к реальному экрану). Координаты для rh_click/rh_mouse — в пикселях этого изображения.",
			a.Device, shot.Width, shot.Height, shot.Scale)},
		&mcp.ImageContent{Data: png, MIMEType: "image/png"},
	}}, nil, nil
}

type clickArgs struct {
	Device string `json:"device" jsonschema:"имя или id устройства"`
	X      int    `json:"x" jsonschema:"x в пикселях последнего rh_screenshot"`
	Y      int    `json:"y" jsonschema:"y в пикселях последнего rh_screenshot"`
	Button string `json:"button,omitempty" jsonschema:"left (по умолчанию), right или middle"`
	Double bool   `json:"double,omitempty" jsonschema:"двойной клик (только левой кнопкой)"`
}

func (t *tools) click(ctx context.Context, _ *mcp.CallToolRequest, a clickArgs) (*mcp.CallToolResult, any, error) {
	if err := required("device", a.Device); err != nil {
		return nil, nil, err
	}
	var action string
	switch strings.ToLower(strings.TrimSpace(a.Button)) {
	case "", "left":
		action = "click"
		if a.Double {
			action = "double"
		}
	case "right":
		action = "right"
	case "middle":
		action = "middle"
	default:
		return nil, nil, fmt.Errorf("button %q: допустимо left, right, middle", a.Button)
	}
	if a.Double && action != "double" {
		return nil, nil, errors.New("двойной клик поддерживается только левой кнопкой")
	}
	if err := t.c.Call(ctx, a.Device, proto.OpMouse, proto.MouseArgs{Action: action, X: a.X, Y: a.Y}, nil); err != nil {
		return nil, nil, err
	}
	return result("%s в (%d, %d) выполнен. Сделай rh_screenshot, чтобы проверить результат.", action, a.X, a.Y), nil, nil
}

type mouseArgs struct {
	Device string `json:"device" jsonschema:"имя или id устройства"`
	Action string `json:"action" jsonschema:"move, down, up, scroll, click, double, right или middle"`
	X      int    `json:"x,omitempty" jsonschema:"x в пикселях последнего rh_screenshot"`
	Y      int    `json:"y,omitempty" jsonschema:"y в пикселях последнего rh_screenshot"`
	Dy     int    `json:"dy,omitempty" jsonschema:"для scroll: щелчки колёсика, положительное — вверх, отрицательное — вниз"`
}

var mouseActions = map[string]bool{"move": true, "down": true, "up": true, "scroll": true, "click": true, "double": true, "right": true, "middle": true}

func (t *tools) mouse(ctx context.Context, _ *mcp.CallToolRequest, a mouseArgs) (*mcp.CallToolResult, any, error) {
	if err := required("device", a.Device); err != nil {
		return nil, nil, err
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	if !mouseActions[action] {
		return nil, nil, fmt.Errorf("action %q: допустимо move, down, up, scroll, click, double, right, middle", a.Action)
	}
	if err := t.c.Call(ctx, a.Device, proto.OpMouse, proto.MouseArgs{Action: action, X: a.X, Y: a.Y, Dy: a.Dy}, nil); err != nil {
		return nil, nil, err
	}
	return result("mouse %s выполнено.", action), nil, nil
}

type typeArgs struct {
	Device string `json:"device" jsonschema:"имя или id устройства"`
	Text   string `json:"text" jsonschema:"текст для ввода"`
}

func (t *tools) typeText(ctx context.Context, _ *mcp.CallToolRequest, a typeArgs) (*mcp.CallToolResult, any, error) {
	if err := required("device", a.Device); err != nil {
		return nil, nil, err
	}
	if a.Text == "" { // spaces, tabs and newlines alone are valid text to type
		return nil, nil, errors.New("параметр text обязателен")
	}
	if err := t.c.Call(ctx, a.Device, proto.OpKeyboard, proto.KeyboardArgs{Text: a.Text}, nil); err != nil {
		return nil, nil, err
	}
	return result("Напечатано %d символов.", len([]rune(a.Text))), nil, nil
}

type keysArgs struct {
	Device string `json:"device" jsonschema:"имя или id устройства"`
	Keys   string `json:"keys" jsonschema:"сочетание через +, например ctrl+shift+esc, enter, win+r"`
}

func (t *tools) keys(ctx context.Context, _ *mcp.CallToolRequest, a keysArgs) (*mcp.CallToolResult, any, error) {
	if err := errors.Join(required("device", a.Device), required("keys", a.Keys)); err != nil {
		return nil, nil, err
	}
	if err := t.c.Call(ctx, a.Device, proto.OpKeyboard, proto.KeyboardArgs{Keys: a.Keys}, nil); err != nil {
		return nil, nil, err
	}
	return result("Нажато %s.", a.Keys), nil, nil
}

// --- files ---

// chunkTimeoutSec is the relay wait for one file chunk (≤ 2 MiB).
const chunkTimeoutSec = 120

// absLocal checks that a local path is absolute: rh-mcp's working directory
// is wherever Claude Code started it, so a relative path would land anywhere.
func absLocal(p string) error {
	if !filepath.IsAbs(p) {
		return fmt.Errorf("local_path должен быть абсолютным путём на этом компьютере (например C:\\Users\\me\\file.zip или /home/me/file.zip), а не %q", p)
	}
	return nil
}

type pushArgs struct {
	Device     string `json:"device" jsonschema:"имя или id устройства"`
	LocalPath  string `json:"local_path" jsonschema:"абсолютный путь к файлу на этом компьютере"`
	RemotePath string `json:"remote_path" jsonschema:"полный путь назначения на устройстве"`
}

// pushFile sends the file in proto.FileChunkSize chunks; the device writes
// them to a temp file and puts it in place only with the last one.
func (t *tools) pushFile(ctx context.Context, _ *mcp.CallToolRequest, a pushArgs) (*mcp.CallToolResult, any, error) {
	if err := errors.Join(required("device", a.Device), required("local_path", a.LocalPath), required("remote_path", a.RemotePath)); err != nil {
		return nil, nil, err
	}
	if err := absLocal(a.LocalPath); err != nil {
		return nil, nil, err
	}
	f, err := os.Open(a.LocalPath)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s — не обычный файл", a.LocalPath)
	}
	size := st.Size()
	if size > proto.FileReadMaxBytes {
		return nil, nil, fmt.Errorf("%s: %d байт больше лимита 50 МиБ — выложи файл по URL и используй rh_fetch_url", a.LocalPath, size)
	}
	buf := make([]byte, proto.FileChunkSize)
	var off int64
	upload := ""
	for {
		n := int(min(size-off, int64(len(buf))))
		if _, err := io.ReadFull(f, buf[:n]); err != nil {
			t.abortUpload(ctx, a.Device, a.RemotePath, upload)
			return nil, nil, fmt.Errorf("%s изменился во время отправки: %w", a.LocalPath, err)
		}
		final := off+int64(n) == size
		args := proto.FileWriteArgs{
			Path: a.RemotePath, DataB64: base64.StdEncoding.EncodeToString(buf[:n]), Mkdirs: off == 0,
			Offset: off, Truncate: off == 0, Final: final, Upload: upload,
		}
		var r proto.FileWriteResult
		if err := t.c.CallTimeout(ctx, a.Device, proto.OpFileWrite, args, chunkTimeoutSec, &r); err != nil {
			// The device dropped the temp file of a failed chunk itself; an
			// abort covers a chunk lost on the way (disconnect, timeout).
			t.abortUpload(ctx, a.Device, a.RemotePath, upload)
			return nil, nil, fmt.Errorf("отправка прервана на %d из %d байт, %s на устройстве не изменён: %w", off, size, a.RemotePath, err)
		}
		off += int64(n)
		if final {
			return result("Записано %d байт в %s на %s.", r.Size, a.RemotePath, a.Device), nil, nil
		}
		upload = r.Upload
	}
}

// abortUpload asks the device to delete the temp file of an unfinished
// upload (best effort: the device may be gone).
func (t *tools) abortUpload(ctx context.Context, device, remotePath, upload string) {
	if upload == "" {
		return
	}
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	_ = t.c.CallTimeout(actx, device, proto.OpFileWrite, proto.FileWriteArgs{Path: remotePath, Upload: upload, Abort: true}, 10, nil)
}

type pullArgs struct {
	Device     string `json:"device" jsonschema:"имя или id устройства"`
	RemotePath string `json:"remote_path" jsonschema:"путь к файлу на устройстве"`
	LocalPath  string `json:"local_path" jsonschema:"абсолютный путь, куда сохранить на этом компьютере"`
}

// pullFile reads the file in proto.FileChunkSize chunks into a temp file
// next to local_path and renames it into place after the last one.
func (t *tools) pullFile(ctx context.Context, _ *mcp.CallToolRequest, a pullArgs) (*mcp.CallToolResult, any, error) {
	if err := errors.Join(required("device", a.Device), required("remote_path", a.RemotePath), required("local_path", a.LocalPath)); err != nil {
		return nil, nil, err
	}
	if err := absLocal(a.LocalPath); err != nil {
		return nil, nil, err
	}
	dir := filepath.Dir(a.LocalPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}
	tmp, err := os.CreateTemp(dir, ".rh-pull-*")
	if err != nil {
		return nil, nil, err
	}
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	var off int64
	for {
		var r proto.FileReadResult
		args := proto.FileReadArgs{Path: a.RemotePath, Offset: off, Length: proto.FileChunkSize}
		if err := t.c.CallTimeout(ctx, a.Device, proto.OpFileRead, args, chunkTimeoutSec, &r); err != nil {
			return nil, nil, err
		}
		data, err := base64.StdEncoding.DecodeString(r.DataB64)
		if err != nil {
			return nil, nil, fmt.Errorf("устройство %s прислало повреждённые данные: %w", a.Device, err)
		}
		if r.Offset != off || len(data) > proto.FileChunkSize {
			return nil, nil, fmt.Errorf("устройство %s прислало не тот кусок файла (смещение %d, ожидалось %d)", a.Device, r.Offset, off)
		}
		if _, err := tmp.Write(data); err != nil {
			return nil, nil, err
		}
		off += int64(len(data))
		if off > proto.FileReadMaxBytes {
			return nil, nil, fmt.Errorf("%s на %s больше лимита 50 МиБ", a.RemotePath, a.Device)
		}
		if r.EOF {
			break
		}
		if len(data) == 0 {
			return nil, nil, fmt.Errorf("%s на %s: чтение не продвигается (файл меняется?)", a.RemotePath, a.Device)
		}
	}
	// CreateTemp makes 0600 files; the result should look like any written file.
	if err := tmp.Chmod(0o644); err != nil {
		return nil, nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, nil, err
	}
	if err := os.Rename(tmp.Name(), a.LocalPath); err != nil {
		return nil, nil, err
	}
	ok = true
	return result("Сохранено %d байт в %s.", off, a.LocalPath), nil, nil
}

type fetchArgs struct {
	Device     string `json:"device" jsonschema:"имя или id устройства"`
	URL        string `json:"url" jsonschema:"http(s)-адрес файла"`
	RemotePath string `json:"remote_path" jsonschema:"полный путь сохранения на устройстве"`
}

func (t *tools) fetchURL(ctx context.Context, _ *mcp.CallToolRequest, a fetchArgs) (*mcp.CallToolResult, any, error) {
	if err := errors.Join(required("device", a.Device), required("url", a.URL), required("remote_path", a.RemotePath)); err != nil {
		return nil, nil, err
	}
	var r proto.DownloadResult
	// The agent's own download limit is 30 minutes.
	if err := t.c.CallTimeout(ctx, a.Device, proto.OpDownload, proto.DownloadArgs{URL: a.URL, Path: a.RemotePath}, 1800, &r); err != nil {
		return nil, nil, err
	}
	return result("Скачано в %s: %d байт, SHA-256 %s.", a.RemotePath, r.Size, r.SHA256), nil, nil
}

// --- update ---

func (t *tools) update(ctx context.Context, _ *mcp.CallToolRequest, a deviceArgs) (*mcp.CallToolResult, any, error) {
	if err := required("device", a.Device); err != nil {
		return nil, nil, err
	}
	if !strings.EqualFold(a.Device, "all") {
		line, err := t.updateOne(ctx, a.Device)
		if err != nil {
			return nil, nil, err
		}
		return result("%s", line), nil, nil
	}
	list, err := t.c.Devices(ctx)
	if err != nil {
		return nil, nil, err
	}
	var names []string
	for _, d := range list {
		if d.Online && !d.Paused {
			names = append(names, d.Name)
		}
	}
	if len(names) == 0 {
		return result("Нет онлайн-устройств для обновления."), nil, nil
	}
	lines := make([]string, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			line, err := t.updateOne(ctx, n)
			if err != nil {
				line = "ошибка: " + err.Error()
			}
			lines[i] = "- " + n + ": " + line
		}()
	}
	wg.Wait()
	return result("%s", strings.Join(lines, "\n")), nil, nil
}

func (t *tools) updateOne(ctx context.Context, device string) (string, error) {
	var r proto.UpdateResult
	err := t.c.CallTimeout(ctx, device, proto.OpUpdate, nil, proto.UpdateCallTimeoutSec, &r)
	var ce *client.Error
	if errors.As(err, &ce) && ce.Code == proto.ErrDisconnected {
		return "агент отключился — вероятно, перезапускается после обновления; проверь версию в rh_devices через минуту", nil
	}
	if err != nil {
		return "", err
	}
	if r.From == r.To {
		return "уже последняя версия " + r.To, nil
	}
	return fmt.Sprintf("обновлено %s → %s", r.From, r.To), nil
}
