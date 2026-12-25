package mcpserver

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// actTimeoutSec is the relay wait for one OpAct: the desktop helper itself
// answers within a minute.
const actTimeoutSec = 75

// screen is what the model has last been shown of a device: the picture its
// coordinates refer to and the list of controls, so that the next answer can
// say only what has changed.
type screen struct {
	view  *proto.View
	lines map[int]string
}

func (t *tools) screen(device string) screen {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.screens[device]
}

func (t *tools) remember(device string, s screen) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.screens == nil {
		t.screens = map[string]screen{}
	}
	t.screens[device] = s
}

const actionsHelp = "Цель шага — строка: \"Сохранить\" (имя кнопки, поля, пункта меню или текст; шаг сам дождётся его появления до 5 с), " +
	"\"#12\" (номер из последнего списка элементов) или \"@640,360\" (точка в пикселях последнего снимка). "

func (t *tools) addActTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "rh_do",
		Description: "Главный и самый быстрый способ управлять рабочим столом Windows: несколько действий ОДНИМ вызовом. Возвращает, что стало на экране: активное окно и до 40 самых нужных его элементов " +
			"(при повторе — только изменения), а снимок — если по списку экран не понять или шаг не удался. Отдельный rh_screenshot после него не нужен. " +
			actionsHelp +
			"Планируй сразу всю цепочку, даже если следующих окон ещё не видно, например: [{\"open\":\"notepad\"},{\"type\":\"Привет\"},{\"keys\":\"ctrl+s\"},{\"type\":\"a.txt\",\"into\":\"Имя файла\",\"clear\":true},{\"click\":\"Сохранить\"},{\"wait_gone\":\"Сохранить как\"}]. " +
			"На первой ошибке пакет останавливается, остальные шаги не выполняются. Необратимое (оплата, отправка, удаление) не прячь в середину цепочки: сначала убедись, что на экране то, что нужно."},
		t.do)
	mcp.AddTool(s, &mcp.Tool{Name: "rh_look",
		Description: "Посмотреть на экран Windows без действий: активное окно, пронумерованный список его кнопок, полей и текстов с координатами, другие открытые окна. " +
			"Снимок прилагается, если список беден; image=always — приложить всегда. zoom — рассмотреть область последнего снимка в полном разрешении (координаты при этом не меняются). " +
			"Обычно быстрее и точнее, чем rh_screenshot."},
		t.look)
}

type doArgs struct {
	Device string       `json:"device" jsonschema:"имя или id устройства"`
	Steps  []proto.Step `json:"steps" jsonschema:"действия по порядку, в каждом ровно одно действие"`
	Image  string       `json:"image,omitempty" jsonschema:"снимок в ответе: auto (по умолчанию: когда нужен), always, never"`
}

func checkImage(mode string) error {
	switch mode {
	case "", proto.ImageAuto, proto.ImageAlways, proto.ImageNever:
		return nil
	}
	return fmt.Errorf("image %q: допустимо auto, always, never", mode)
}

func (t *tools) do(ctx context.Context, _ *mcp.CallToolRequest, a doArgs) (*mcp.CallToolResult, any, error) {
	if err := errors.Join(required("device", a.Device), checkImage(a.Image)); err != nil {
		return nil, nil, err
	}
	if len(a.Steps) == 0 {
		return nil, nil, errors.New("steps пуст: нужен хотя бы один шаг (просто посмотреть — rh_look)")
	}
	if err := proto.ValidateSteps(a.Steps); err != nil {
		return nil, nil, err
	}
	res, err := t.act(ctx, a.Device, proto.ActArgs{Steps: a.Steps, Image: a.Image}, false, false)
	return res, nil, err
}

type lookArgs struct {
	Device  string `json:"device" jsonschema:"имя или id устройства"`
	Image   string `json:"image,omitempty" jsonschema:"auto (по умолчанию), always или never"`
	Display *int   `json:"display,omitempty" jsonschema:"номер монитора с 0, -1 — все; по умолчанию монитор активного окна"`
	MaxSide int    `json:"max_side,omitempty" jsonschema:"предел длинной стороны снимка, до 1600; по умолчанию 1280"`
	All     bool   `json:"all,omitempty" jsonschema:"показать все элементы, включая вкладки и закладки браузера; по умолчанию до 120 самых нужных"`
	Zoom    []int  `json:"zoom,omitempty" jsonschema:"область последнего снимка [x, y, ширина, высота] в его пикселях: показать её крупно"`
}

func (t *tools) look(ctx context.Context, _ *mcp.CallToolRequest, a lookArgs) (*mcp.CallToolResult, any, error) {
	if err := errors.Join(required("device", a.Device), checkImage(a.Image)); err != nil {
		return nil, nil, err
	}
	if a.MaxSide < 0 || a.MaxSide > proto.ScreenshotDefaultSide {
		return nil, nil, fmt.Errorf("max_side должен быть от 0 до %d", proto.ScreenshotDefaultSide)
	}
	args := proto.ActArgs{Image: a.Image, Display: a.Display, MaxSide: a.MaxSide}
	if a.Zoom != nil {
		if len(a.Zoom) != 4 || a.Zoom[2] <= 0 || a.Zoom[3] <= 0 {
			return nil, nil, errors.New("zoom: нужны четыре числа [x, y, ширина, высота]")
		}
		args.Zoom = &proto.Area{X: a.Zoom[0], Y: a.Zoom[1], W: a.Zoom[2], H: a.Zoom[3]}
		args.NoUI = true
	}
	res, err := t.act(ctx, a.Device, args, true, a.All)
	return res, nil, err
}

// act calls OpAct and renders the answer; full asks for the whole list of
// controls instead of the changes.
func (t *tools) act(ctx context.Context, device string, args proto.ActArgs, full, all bool) (*mcp.CallToolResult, error) {
	was := t.screen(device)
	args.View = was.view
	var r proto.ActResult
	if err := t.c.CallTimeout(ctx, device, proto.OpAct, args, actTimeoutSec, &r); err != nil {
		return nil, err
	}
	now := screen{view: &r.View, lines: was.lines}
	var b strings.Builder
	writeSteps(&b, args.Steps, r)
	if args.Zoom == nil {
		if r.Window != "" || r.App != "" {
			fmt.Fprintf(&b, "Окно: %q (%s)\n", r.Window, r.App)
		} else {
			b.WriteString("Активного окна нет.\n")
		}
		if full && len(r.Windows) > 0 {
			fmt.Fprintf(&b, "Другие окна: %s\n", strings.Join(r.Windows, " | "))
		}
	}
	if !args.NoUI {
		if r.UIError != "" {
			fmt.Fprintf(&b, "Элементы не прочитаны: %s\n", r.UIError)
			now.lines = nil
		} else {
			now.lines = writeControls(&b, r, was.lines, full, all)
		}
	}
	content := []mcp.Content{nil}
	if p := r.Image; p != nil {
		data, err := base64.StdEncoding.DecodeString(p.B64)
		if err != nil || len(data) == 0 {
			return nil, fmt.Errorf("устройство %s прислало повреждённый снимок", device)
		}
		if args.Zoom != nil {
			fmt.Fprintf(&b, "Область [%d, %d, %d, %d] крупно. Координаты для шагов — по-прежнему в пикселях предыдущего снимка.",
				args.Zoom.X, args.Zoom.Y, args.Zoom.W, args.Zoom.H)
		} else {
			fmt.Fprintf(&b, "Снимок %d×%d px; \"@x,y\" — в его пикселях.", p.Width, p.Height)
		}
		content = append(content, &mcp.ImageContent{Data: data, MIMEType: p.Mime})
	} else if r.ImageError != "" {
		fmt.Fprintf(&b, "Снимка нет: %s", r.ImageError)
	}
	t.remember(device, now)
	content[0] = &mcp.TextContent{Text: strings.TrimSpace(b.String())}
	return &mcp.CallToolResult{Content: content}, nil
}

func writeSteps(b *strings.Builder, steps []proto.Step, r proto.ActResult) {
	if len(steps) == 0 {
		return
	}
	took := (time.Duration(r.TotalMs) * time.Millisecond).Round(10 * time.Millisecond)
	last := len(r.Steps) - 1
	if last >= 0 && r.Steps[last].Error != "" {
		fmt.Fprintf(b, "СБОЙ на шаге %d из %d (%s): %s\n", last+1, len(steps), took, r.Steps[last].Error)
		if last > 0 {
			fmt.Fprintf(b, "Шаги до него выполнены (%d)", last)
			b.WriteString(notes(r.Steps[:last]) + "\n")
		}
		if left := len(steps) - last - 1; left > 0 {
			fmt.Fprintf(b, "Не выполнялись: %d\n", left)
		}
		return
	}
	fmt.Fprintf(b, "Готово: %d из %d (%s)%s\n", len(r.Steps), len(steps), took, notes(r.Steps))
}

// notes lists what the steps acted on, so a wrong match is noticed.
func notes(steps []proto.StepResult) string {
	var out []string
	for i, s := range steps {
		if s.Note != "" {
			out = append(out, fmt.Sprintf("%d) %s", i+1, s.Note))
		}
	}
	if out == nil {
		return ""
	}
	return ": " + strings.Join(out, ", ")
}

// controlLine describes a control without its place, which changes with every
// scroll and says nothing to the model.
func controlLine(c proto.Control, maxName int) string {
	var b strings.Builder
	b.WriteString(c.Role)
	if c.Name != "" {
		fmt.Fprintf(&b, " %q", clipName(c.Name, maxName))
	}
	if c.Value != "" {
		fmt.Fprintf(&b, " = %q", c.Value)
	}
	if c.State != "" {
		fmt.Fprintf(&b, " [%s]", c.State)
	}
	return b.String()
}

// writeControls writes the list, or what has changed in it if most of it is
// still what the model has already seen. It returns the list for next time.
// full is for rh_look: a longer list, with coordinates; all leaves out nothing.
func writeControls(b *strings.Builder, r proto.ActResult, was map[int]string, full, all bool) map[int]string {
	lines := make(map[int]string, len(r.Controls))
	var shown, fresh []proto.Control
	frame := 0
	for _, c := range r.Controls {
		line := controlLine(c, doMaxName)
		lines[c.N] = line
		if c.Frame && !all && c.Role != "field" {
			frame++ // tabs, bookmarks, extensions
			continue
		}
		shown = append(shown, c)
		if was[c.N] != line {
			fresh = append(fresh, c)
		}
	}
	var gone []int
	for n := range was {
		if _, ok := lines[n]; !ok {
			gone = append(gone, n)
		}
	}
	slices.Sort(gone)
	limit := doMaxControls
	switch {
	case all:
		limit = len(shown)
	case full:
		limit = lookControls
	}
	hidden := 0
	pick := func(cs []proto.Control) []proto.Control {
		out := pickControls(cs, limit)
		hidden = len(cs) - len(out)
		return out
	}
	switch {
	case full || len(was) == 0 || 2*len(fresh) > len(shown):
		fmt.Fprintf(b, "Элементы (%d):\n", len(shown))
		for _, c := range pick(shown) {
			if !full {
				fmt.Fprintf(b, "#%d %s\n", c.N, lines[c.N])
				continue
			}
			fmt.Fprintf(b, "#%d %s", c.N, controlLine(c, len(c.Name)+1))
			if !c.Out {
				fmt.Fprintf(b, " @%d,%d", c.X, c.Y)
			}
			b.WriteString("\n")
		}
	case len(fresh)+len(gone) == 0:
		fmt.Fprintf(b, "Элементы (%d): без изменений.\n", len(shown))
	default:
		fmt.Fprintf(b, "Изменения среди элементов (всего их %d, остальные прежние):\n", len(shown))
		for _, c := range pick(fresh) {
			sign := "+"
			if _, ok := was[c.N]; ok {
				sign = "~"
			}
			fmt.Fprintf(b, "%s #%d %s\n", sign, c.N, lines[c.N])
		}
		if len(gone) > 0 {
			fmt.Fprintf(b, "− исчезли: %s\n", ranges(gone))
		}
	}
	if frame > 0 && !slices.ContainsFunc(shown, func(c proto.Control) bool { return !c.Frame }) {
		b.WriteString("Содержимое страницы браузер пока не отдаёт: подожди её текст через wait_for или повтори rh_look.\n")
	}
	var rest []string
	if hidden > 0 {
		rest = append(rest, fmt.Sprintf("ещё %d", hidden))
	}
	if frame > 0 {
		rest = append(rest, fmt.Sprintf("%d вкладок и кнопок браузера", frame))
	}
	if r.Truncated {
		rest = append(rest, "часть окна")
	}
	if rest != nil {
		fmt.Fprintf(b, "(не показано: %s; по имени доступны и они", strings.Join(rest, ", "))
		if !all {
			b.WriteString(", полный список — rh_look с all=true")
		}
		b.WriteString(")\n")
	}
	return lines
}

// ranges writes sorted numbers as "#1–4, #9".
func ranges(ns []int) string {
	var out []string
	for i := 0; i < len(ns); {
		j := i
		for j+1 < len(ns) && ns[j+1] == ns[j]+1 {
			j++
		}
		if i == j {
			out = append(out, fmt.Sprintf("#%d", ns[i]))
		} else {
			out = append(out, fmt.Sprintf("#%d–%d", ns[i], ns[j]))
		}
		i = j + 1
	}
	return strings.Join(out, ", ")
}

// single runs one step through OpAct. handled is false if the agent is too
// old for it: then the caller uses the operation that agent knows.
func (t *tools) single(ctx context.Context, device string, s proto.Step) (res *mcp.CallToolResult, handled bool, err error) {
	res, err = t.act(ctx, device, proto.ActArgs{Steps: []proto.Step{s}}, false, false)
	var ce *client.Error
	if errors.As(err, &ce) && ce.Code == proto.ErrUnknownOp {
		return nil, false, nil
	}
	return res, true, err
}
