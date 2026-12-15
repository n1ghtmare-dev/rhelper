package agent

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/n1ghtmare-dev/rhelper/deploy"
)

// Linux/macOS service locations (see deploy/*.tmpl).
const (
	UnixExePath      = "/usr/local/bin/rh-agent"
	SystemdUnitName  = "rhelper.service"
	SystemdUnitPath  = "/etc/systemd/system/" + SystemdUnitName
	LaunchdLabel     = "ru.rhelper.agent"
	LaunchdPlistPath = "/Library/LaunchDaemons/" + LaunchdLabel + ".plist"
	LaunchdLogPath   = "/var/log/rhelper.log"
)

// UnitParams fill a service template: the command line Exe Args... and, for
// launchd, the log file (stdout and stderr). systemd logs go to journald.
type UnitParams struct {
	Exe  string
	Args []string
	Log  string
}

// serviceArgs are the arguments the service runs the agent with; --config
// (made absolute: the service has another working directory) only when it
// is not the default for this OS.
func serviceArgs(cfgPath string) []string {
	if cfgPath == "" || sameDir(cfgPath, ConfigPath()) {
		return []string{"service"}
	}
	if abs, err := filepath.Abs(cfgPath); err == nil {
		cfgPath = abs
	}
	return []string{"service", "--config", cfgPath}
}

var (
	systemdTmpl = template.Must(template.New("systemd").Option("missingkey=error").Parse(lf(deploy.SystemdUnit)))
	launchdTmpl = template.Must(template.New("launchd").Option("missingkey=error").Funcs(template.FuncMap{
		"xml": func(s string) (string, error) {
			var b strings.Builder
			err := xml.EscapeText(&b, []byte(s))
			return b.String(), err
		},
	}).Parse(lf(deploy.LaunchdPlist)))
)

// RenderSystemdUnit renders deploy/rhelper.service.tmpl.
func RenderSystemdUnit(p UnitParams) (string, error) {
	words := append([]string{p.Exe}, p.Args...)
	quoted := make([]string, len(words))
	for i, w := range words {
		q, err := systemdQuote(w)
		if err != nil {
			return "", err
		}
		quoted[i] = q
	}
	var b bytes.Buffer
	err := systemdTmpl.Execute(&b, struct{ ExecStart string }{strings.Join(quoted, " ")})
	return b.String(), err
}

// RenderLaunchdPlist renders deploy/ru.rhelper.agent.plist.tmpl.
func RenderLaunchdPlist(p UnitParams) (string, error) {
	for _, w := range append([]string{p.Exe, p.Log}, p.Args...) {
		if err := checkUnitWord(w); err != nil {
			return "", err
		}
	}
	var b bytes.Buffer
	err := launchdTmpl.Execute(&b, struct {
		Label, Exe, Log string
		Args            []string
	}{LaunchdLabel, p.Exe, p.Log, p.Args})
	return b.String(), err
}

// checkUnitWord refuses empty words and control characters (a newline would
// end the ExecStart line; XML 1.0 cannot carry most of them at all).
func checkUnitWord(w string) error {
	if w == "" {
		return fmt.Errorf("пустой аргумент в описании службы")
	}
	for _, r := range w {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%q: управляющий символ в описании службы", w)
		}
	}
	return nil
}

// systemdQuote makes w one word of ExecStart: specifiers (%) and variable
// expansion ($) are escaped by doubling; words with other than plain path
// characters are double-quoted with \ and " escaped.
func systemdQuote(w string) (string, error) {
	if err := checkUnitWord(w); err != nil {
		return "", err
	}
	w = strings.NewReplacer("%", "%%", "$", "$$").Replace(w)
	plain := true
	for _, r := range w {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+=:,@%$", r)) {
			plain = false
			break
		}
	}
	if plain {
		return w, nil
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(w) + `"`, nil
}

// lf drops CRs: a checkout with core.autocrlf=true (Windows build machine)
// gives the embedded templates CRLF line ends.
func lf(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
