package mcpserver

import (
	"encoding/xml"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Everything a tool answers is read by a model, and reading takes longer than
// the call itself. So answers carry what is likely to be needed, and say what
// was left out and how to get it.

// Limits of an answer.
const (
	execMaxChars  = 12_000 // of each stream of rh_exec, unless max_chars is set
	doMaxControls = 40     // listed by rh_do
	lookControls  = 120    // listed by rh_look
	doMaxName     = 60
)

// tableRule is the line under the heading of a PowerShell table: "----  ---".
var tableRule = regexp.MustCompile(`(?m)^ *-{2,}( +-{1,})+ *\r?$`)

var (
	manySpaces = regexp.MustCompile(` {3,}`)
	blankLines = regexp.MustCompile(`\n{4,}`)
	clixml     = regexp.MustCompile(`(?s)#< CLIXML\r?\n(<Objs .*?</Objs>)`)
	clixmlText = regexp.MustCompile(`_x([0-9A-Fa-f]{4})_`)
)

// tidy drops what carries no meaning in the output of a command: spaces at the
// ends of lines, rows of empty lines and the padding of PowerShell tables.
// Other text, a file for instance, keeps its spaces.
func tidy(s string) string {
	table := tableRule.MatchString(s)
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i, l := range lines {
		l = strings.TrimRight(l, " \t\r")
		if table {
			lead := len(l) - len(strings.TrimLeft(l, " "))
			l = l[:min(lead, 2)] + manySpaces.ReplaceAllString(l[lead:], "  ")
		}
		lines[i] = l
	}
	s = strings.Join(lines, "\n")
	if table {
		s = strings.ReplaceAll(s, "\n\n\n", "\n\n")
	}
	return strings.Trim(blankLines.ReplaceAllString(s, "\n\n\n"), "\n")
}

// plainErrors replaces the XML a nested PowerShell writes to stderr with the
// messages in it; progress records are dropped.
func plainErrors(s string) string {
	return clixml.ReplaceAllStringFunc(s, func(m string) string {
		var doc struct {
			S []struct {
				Kind string `xml:"S,attr"`
				Text string `xml:",chardata"`
			} `xml:"S"`
		}
		if xml.Unmarshal([]byte(clixml.FindStringSubmatch(m)[1]), &doc) != nil {
			return m
		}
		var b strings.Builder
		for _, l := range doc.S {
			b.WriteString(clixmlText.ReplaceAllStringFunc(l.Text, func(x string) string {
				var r rune
				fmt.Sscanf(x, "_x%04X_", &r)
				return string(r)
			}))
		}
		return b.String()
	})
}

// shorten keeps the beginning and the end of s, whole lines if it can.
func shorten(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)
	head, tail := string(r[:limit*2/3]), string(r[len(r)-limit/3:])
	if i := strings.LastIndexByte(head, '\n'); i > len(head)/2 {
		head = head[:i]
	}
	if i := strings.IndexByte(tail, '\n'); i >= 0 && i < len(tail)/2 {
		tail = tail[i+1:]
	}
	left := utf8.RuneCountInString(s) - utf8.RuneCountInString(head) - utf8.RuneCountInString(tail)
	lines := strings.Count(s, "\n") - strings.Count(head, "\n") - strings.Count(tail, "\n")
	return fmt.Sprintf("%s\n[… вырезано из середины: %d строк, %d символов. Отфильтруй в самой команде или задай max_chars …]\n%s", head, lines, left, tail)
}

func clipName(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// pickControls chooses what to list of a long list: what one types into and
// what has the focus, then things to press, rows and texts, each kind up to
// its share; what room is left goes to the first of the rest. The order stays.
func pickControls(cs []proto.Control, limit int) []proto.Control {
	if len(cs) <= limit {
		return cs
	}
	kind := func(c proto.Control) int {
		switch c.Role {
		case "field", "combobox", "checkbox", "radio", "slider":
			return 0
		case "button", "link", "tab", "menuitem":
			return 1
		case "item", "row", "treeitem":
			return 2
		}
		return 3
	}
	room := [4]int{limit * 3 / 10, limit * 4 / 10, limit * 2 / 10, limit / 10}
	take := make([]bool, len(cs))
	n := 0
	for i, c := range cs {
		if k := kind(c); focused(c) || room[k] > 0 {
			room[k]--
			take[i] = true
			n++
		}
	}
	for i := range cs {
		if n < limit && !take[i] {
			take[i] = true
			n++
		}
	}
	out := make([]proto.Control, 0, n)
	for i, c := range cs {
		if take[i] {
			out = append(out, c)
		}
	}
	return out
}

// deviceList groups the devices that are on by system and version; the ones
// that are off come one by one with the time they were last seen.
func deviceList(list []client.Device) string {
	names := map[string]int{}
	for _, d := range list {
		names[strings.ToLower(d.Name)]++
	}
	name := func(d client.Device) string {
		if names[strings.ToLower(d.Name)] > 1 || strings.ContainsAny(d.Name, ",;:") {
			return fmt.Sprintf("%s (id %s)", d.Name, d.ID)
		}
		return d.Name
	}
	about := func(d client.Device) string {
		s := d.OS
		if d.Version != "" {
			s = strings.TrimPrefix(s+", агент "+strings.TrimPrefix(d.Version, "v"), ", ")
		}
		return s
	}
	var groups, off []string
	on := map[string][]string{}
	for _, d := range list {
		if !d.Online {
			since := "ещё не подключалось"
			if d.LastSeen != nil {
				since = "с " + d.LastSeen.Local().Format("02.01.2006 15:04")
			}
			off = append(off, strings.TrimSuffix(fmt.Sprintf("- %s: %s, %s", name(d), since, about(d)), ", "))
			continue
		}
		g := about(d)
		if d.Paused {
			g += ", НА ПАУЗЕ (пользователь приостановил управление)"
		}
		if on[g] == nil {
			groups = append(groups, g)
		}
		on[g] = append(on[g], name(d))
	}
	slices.SortStableFunc(groups, func(a, b string) int { return len(on[b]) - len(on[a]) })
	var b strings.Builder
	for _, g := range groups {
		fmt.Fprintf(&b, "онлайн (%s): %s\n", g, strings.Join(on[g], "; "))
	}
	if off != nil {
		b.WriteString("офлайн:\n" + strings.Join(off, "\n"))
	}
	return strings.TrimSpace(b.String())
}
