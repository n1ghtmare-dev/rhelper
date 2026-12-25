package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// rh_telegram writes to a chat in Telegram Desktop without the model looking
// at anything in between: open, search, compare the name, send, check. What
// it reads on the way (other chats) is not passed on to the model.

const telegramApp = "telegram.exe"

func (t *tools) addTelegram(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "rh_telegram",
		Description: "Отправить сообщение в Telegram Desktop на устройстве Windows — одним вызовом, без снимков: сам находит чат, сверяет имя в заголовке, отправляет и проверяет. " +
			"to — имя чата, как в Telegram, или \"Избранное\". Ищет только среди своих чатов; если подходит несколько, ничего не отправляет и возвращает их список. " +
			"Отправка необратима: вызывай, только если пользователь просил написать этому человеку. Если ответ — ошибка «не подтверждено», не повторяй, сначала проверь rh_look."},
		t.telegram)
}

type telegramArgs struct {
	Device string `json:"device" jsonschema:"имя или id устройства"`
	To     string `json:"to" jsonschema:"имя чата, как в Telegram, или Избранное"`
	Text   string `json:"text" jsonschema:"текст сообщения"`
}

func (t *tools) telegram(ctx context.Context, _ *mcp.CallToolRequest, a telegramArgs) (*mcp.CallToolResult, any, error) {
	a.To, a.Text = strings.TrimSpace(a.To), strings.TrimSpace(strings.ReplaceAll(a.Text, "\r\n", "\n"))
	if err := errors.Join(required("device", a.Device), required("to", a.To), required("text", a.Text)); err != nil {
		return nil, nil, err
	}
	name, seen, err := t.telegramOpen(ctx, a.Device, a.To)
	if err != nil {
		return nil, nil, err
	}
	if err := t.telegramSend(ctx, a.Device, name, a.Text, seen); err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("Отправлено в чат %q: %s", name, a.Text)}}}, nil, nil
}

// steps runs a batch and fails if one of its steps did. No picture is taken.
func (t *tools) steps(ctx context.Context, device string, noUI bool, steps ...proto.Step) (proto.ActResult, error) {
	var r proto.ActResult
	args := proto.ActArgs{Steps: steps, Image: proto.ImageNever, NoUI: noUI}
	if err := t.c.CallTimeout(ctx, device, proto.OpAct, args, actTimeoutSec, &r); err != nil {
		return r, err
	}
	if n := len(r.Steps); n > 0 && r.Steps[n-1].Error != "" {
		return r, errors.New(r.Steps[n-1].Error)
	}
	if r.UIError != "" {
		return r, errors.New(r.UIError)
	}
	return r, nil
}

// telegramOpen opens the chat called to and returns its full name and what is
// on the screen then.
func (t *tools) telegramOpen(ctx context.Context, device, to string) (string, proto.ActResult, error) {
	var none proto.ActResult
	saved := slices.Contains([]string{"избранное", "saved messages"}, strings.ToLower(to))
	// No key is pressed until Telegram is in front. Esc closes a dialog, a
	// viewer or an earlier search.
	begin := func(first proto.Step) (proto.ActResult, error) {
		steps := []proto.Step{first, {CheckWindow: telegramApp}, {Keys: "esc"}}
		if saved {
			steps = append(steps, proto.Step{Keys: "ctrl+0"}, proto.Step{WaitMs: 30})
		}
		return t.steps(ctx, device, false, steps...)
	}
	bring := proto.Step{Window: "telegram", TimeoutMs: 300}
	r, err := begin(bring)
	switch {
	case err == nil:
	case len(r.Steps) == 1: // no window: it is not running or sits in the tray
		r, err = begin(proto.Step{Open: "telegram"})
	case len(r.Steps) == 2: // a window minimised for long comes up slowly
		r, err = begin(bring)
	}
	if err != nil {
		return "", none, fmt.Errorf("Telegram не открылся: %w; ничего не отправлено", err)
	}
	if !strings.EqualFold(r.App, telegramApp) {
		return "", none, fmt.Errorf("вместо Telegram активно окно %q (%s); ничего не отправлено", r.Window, r.App)
	}
	if saved {
		if name := chatTitle(r.Window); same(name, "Избранное") || same(name, "Saved Messages") {
			return name, r, nil
		}
		return "", none, fmt.Errorf("«Избранное» не открылось, активно окно %q; ничего не отправлено", r.Window)
	}

	search, ok := searchField(r.Controls)
	if !ok {
		return "", none, errors.New("в окне Telegram не найдено поле поиска (закрыт паролем или узкое окно?); ничего не отправлено")
	}
	r, err = t.steps(ctx, device, false, proto.Step{Type: to, Into: fmt.Sprintf("#%d", search.N), Clear: true}, proto.Step{WaitMs: 400})
	if err != nil {
		return "", none, fmt.Errorf("поиск в Telegram: %w; ничего не отправлено", err)
	}
	chat, name, err := pickChat(r.Controls, search.X, to)
	if err != nil {
		return "", none, fmt.Errorf("%w; ничего не отправлено", err)
	}
	r, err = t.steps(ctx, device, false, proto.Step{Click: fmt.Sprintf("#%d", chat.N)}, proto.Step{CheckWindow: name, TimeoutMs: 3000}, proto.Step{WaitMs: 50})
	if err != nil {
		return "", none, fmt.Errorf("чат не открылся: %w; ничего не отправлено", err)
	}
	return name, r, nil
}

// telegramSend types text into the open chat called name and sends it. seen is
// the screen with that chat.
func (t *tools) telegramSend(ctx context.Context, device, name, text string, seen proto.ActResult) error {
	var steps []proto.Step
	for i, line := range strings.Split(text, "\n") {
		if i > 0 {
			steps = append(steps, proto.Step{Keys: "shift+enter"})
		}
		if line = strings.TrimRightFunc(line, unicode.IsSpace); line != "" {
			steps = append(steps, proto.Step{Type: line})
		}
	}
	if len(steps) > proto.ActMaxSteps-4 {
		return errors.New("в сообщении слишком много строк; ничего не отправлено")
	}
	steps = append(steps, proto.Step{CheckWindow: name, TimeoutMs: 500}, proto.Step{Keys: "enter"}, proto.Step{WaitMs: 150})

	// A chat that has just been opened may still be rebuilding its field.
	field, err := t.telegramField(ctx, device, name, seen)
	for try := 0; err != nil && try < 2; try++ {
		if seen, err = t.steps(ctx, device, false); err == nil {
			field, err = t.telegramField(ctx, device, name, seen)
		}
	}
	if err != nil {
		return fmt.Errorf("%w; ничего не отправлено", err)
	}
	if strings.TrimSpace(field.Value) != "" {
		return fmt.Errorf("в чате %q уже есть неотправленный черновик, чтобы его не испортить, ничего не отправлено", name)
	}
	r, err := t.steps(ctx, device, false, steps...)
	if err != nil {
		if len(r.Steps) == 0 || len(r.Steps) == len(steps) {
			return fmt.Errorf("не подтверждено: %w", err)
		}
		return fmt.Errorf("%w; не отправлено, в поле мог остаться текст", err)
	}
	if !delivered(r.Controls, text) {
		return fmt.Errorf("не подтверждено: сообщения не видно в чате %q (текст мог остаться в поле)", name)
	}
	return nil
}

// telegramField puts the caret into the message field of the open chat and
// returns the field as it was before.
func (t *tools) telegramField(ctx context.Context, device, name string, r proto.ActResult) (f proto.Control, err error) {
	if !strings.EqualFold(r.App, telegramApp) || !same(chatTitle(r.Window), name) {
		return f, fmt.Errorf("открыт чат %q, а нужен %q", chatTitle(r.Window), name)
	}
	f, ok := messageField(r.Controls)
	if !ok {
		return f, fmt.Errorf("в чате %q нет поля сообщения (писать нельзя?)", name)
	}
	if !focused(f) { // Telegram puts the caret there itself, as a rule
		_, err = t.steps(ctx, device, true, proto.Step{Click: fmt.Sprintf("#%d", f.N)})
	}
	return f, err
}

// words is s without case, emoji and punctuation.
func words(s string) string {
	s = strings.ReplaceAll(strings.ToLower(s), "ё", "е")
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
}

// same compares names; one without letters (only emoji) has to match as is.
func same(a, b string) bool {
	if words(a) == "" || words(b) == "" {
		return strings.TrimSpace(a) == strings.TrimSpace(b)
	}
	return words(a) == words(b)
}

// chatTitle is the chat's name in a window title: "(2) <name> – (3)".
func chatTitle(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) && r != '\u200d' { // direction marks
			return -1
		}
		return r
	}, s))
	number := func(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }
	if rest, ok := strings.CutPrefix(s, "("); ok {
		if n, name, ok := strings.Cut(rest, ") "); ok && number(n) {
			s = name
		}
	}
	if i := strings.LastIndex(s, " – ("); i >= 0 && strings.HasSuffix(s, ")") && number(s[i+len(" – ("):len(s)-1]) {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func searchField(cs []proto.Control) (proto.Control, bool) {
	for _, c := range cs {
		if c.Role == "field" && !c.Out && (same(c.Name, "Search") || same(c.Name, "Поиск")) {
			return c, true
		}
	}
	return proto.Control{}, false
}

func focused(c proto.Control) bool { return slices.Contains(strings.Fields(c.State), "focus") }

// messageField is the lowest field that is not the search.
func messageField(cs []proto.Control) (f proto.Control, ok bool) {
	for _, c := range cs {
		if c.Role != "field" || c.Out || same(c.Name, "Search") || same(c.Name, "Поиск") {
			continue
		}
		// Telegram has two of them in one place: the inner one has the text
		// and the caret.
		if !ok || c.Y > f.Y || c.Y == f.Y && (c.Value != "" || f.Value == "" && focused(c)) {
			f, ok = c, true
		}
	}
	return f, ok
}

// chatItem takes apart "Group, <name>, Muted, <last message>, at 10:44". own
// is false for results of the global search, which have no last message:
// strangers may have any name.
func chatItem(s string) (name, rest string, own bool) {
	for _, kind := range []string{"Group, ", "Channel, ", "Bot, ", "Группа, ", "Канал, ", "Бот, "} {
		s = strings.TrimPrefix(s, kind)
	}
	name, rest, _ = strings.Cut(s, ", ")
	n := 0
	for _, p := range strings.Split(rest, ", ") {
		switch p {
		case "", "Premium", "Online", "Verified", "Scam", "Fake", "Support":
		default:
			n++
		}
	}
	return name, rest, n >= 2 || n == 1 && strings.HasSuffix(rest, "…")
}

// pickChat finds the chat called to among the search results in the column at
// x. Below the chats come messages found in them, under the same names; a gap
// (a heading) separates the two.
func pickChat(cs []proto.Control, x int, to string) (proto.Control, string, error) {
	const sameColumn = 30
	var items []proto.Control
	for _, c := range cs {
		if c.Role == "item" && !c.Out && c.X >= x-sameColumn && c.X <= x+sameColumn {
			items = append(items, c)
		}
	}
	slices.SortStableFunc(items, func(a, b proto.Control) int { return a.Y - b.Y })
	row := 0 // height of a row
	for i := 1; i < len(items); i++ {
		if d := items[i].Y - items[i-1].Y; d > 8 && (row == 0 || d < row) {
			row = d
		}
	}
	type hit struct {
		c     proto.Control
		name  string
		exact bool
	}
	var hits []hit
	lastY := 0
	for _, c := range items {
		if hits != nil && c.Y-lastY > row*5/4 {
			break // the next section
		}
		lastY = c.Y
		name, rest, own := chatItem(c.Name)
		if !own {
			continue
		}
		// The chat's own name may have commas in it.
		if n := strings.Count(to, ", "); n > 0 {
			if parts := strings.SplitN(rest, ", ", n+1); len(parts) > n && same(name+" "+strings.Join(parts[:n], " "), to) {
				name = to
			}
		}
		switch {
		case same(name, to):
			hits = append(hits, hit{c, name, true})
		case words(to) != "" && strings.Contains(" "+words(name), " "+words(to)):
			hits = append(hits, hit{c, name, false})
		}
	}
	if slices.ContainsFunc(hits, func(h hit) bool { return h.exact }) {
		hits = slices.DeleteFunc(hits, func(h hit) bool { return !h.exact })
	}
	switch len(hits) {
	case 0:
		return proto.Control{}, "", fmt.Errorf("среди чатов нет %q", to)
	case 1:
		return hits[0].c, hits[0].name, nil
	}
	var names []string
	for _, h := range hits {
		names = append(names, h.name)
	}
	return proto.Control{}, "", fmt.Errorf("подходит несколько чатов: %s — уточни имя", strings.Join(names, "; "))
}

// delivered: the message is in the chat and no longer in the field. Names of
// elements come shortened, so only the beginning is compared.
func delivered(cs []proto.Control, text string) bool {
	if f, ok := messageField(cs); !ok || strings.TrimSpace(f.Value) != "" {
		return false
	}
	want := []rune(strings.Join(strings.Fields(text), " "))
	want = want[:min(len(want), 40)]
	return slices.ContainsFunc(cs, func(c proto.Control) bool { return c.Role == "item" && strings.Contains(c.Name, string(want)) })
}
