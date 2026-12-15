package agent

import (
	"encoding/xml"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestUnitRender(t *testing.T) {
	t.Run("systemd", func(t *testing.T) {
		got, err := RenderSystemdUnit(UnitParams{Exe: UnixExePath, Args: []string{"service"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"\nExecStart=/usr/local/bin/rh-agent service\n",
			"\nRestart=always\n",
			"\nRestartSec=5\n",
			"\nUser=root\n",
			"\nWantedBy=multi-user.target\n",
			"[Unit]\n", "[Service]\n", "[Install]\n",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("unit has no %q:\n%s", want, got)
			}
		}
	})
	t.Run("systemd quoting", func(t *testing.T) {
		got, err := RenderSystemdUnit(UnitParams{Exe: UnixExePath, Args: []string{"service", "--config", `/opt/my dir/c%"$\.json`}})
		if err != nil {
			t.Fatal(err)
		}
		want := `ExecStart=/usr/local/bin/rh-agent service --config "/opt/my dir/c%%\"$$\\.json"` + "\n"
		if !strings.Contains(got, want) {
			t.Errorf("want %q in:\n%s", want, got)
		}
		if _, err := RenderSystemdUnit(UnitParams{Exe: UnixExePath, Args: []string{"a\nb"}}); err == nil {
			t.Error("newline in an argument: no error")
		}
	})
	t.Run("launchd", func(t *testing.T) {
		got, err := RenderLaunchdPlist(UnitParams{Exe: UnixExePath, Args: []string{"service"}, Log: LaunchdLogPath})
		if err != nil {
			t.Fatal(err)
		}
		checkXML(t, got)
		for _, want := range []string{
			"<key>Label</key>\n\t<string>ru.rhelper.agent</string>",
			"<string>/usr/local/bin/rh-agent</string>\n\t\t<string>service</string>\n\t</array>",
			"<key>KeepAlive</key>\n\t<true/>",
			"<key>RunAtLoad</key>\n\t<true/>",
			"<key>StandardErrorPath</key>\n\t<string>/var/log/rhelper.log</string>",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("plist has no %q:\n%s", want, got)
			}
		}
	})
	t.Run("launchd escaping", func(t *testing.T) {
		got, err := RenderLaunchdPlist(UnitParams{Exe: UnixExePath, Args: []string{"service", "--config", "/Library/A & <B>/c.json"}, Log: LaunchdLogPath})
		if err != nil {
			t.Fatal(err)
		}
		checkXML(t, got)
		if !strings.Contains(got, "<string>/Library/A &amp; &lt;B&gt;/c.json</string>") {
			t.Errorf("argument not escaped:\n%s", got)
		}
	})
}

// checkXML parses the whole document.
func checkXML(t *testing.T, doc string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(doc))
	for {
		_, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Fatalf("bad XML: %v\n%s", err, doc)
		}
	}
}

func TestUnitRenderNoCR(t *testing.T) {
	u, err1 := RenderSystemdUnit(UnitParams{Exe: UnixExePath, Args: []string{"service"}})
	p, err2 := RenderLaunchdPlist(UnitParams{Exe: UnixExePath, Args: []string{"service"}, Log: LaunchdLogPath})
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if strings.Contains(u+p, "\r") {
		t.Error("CR in a rendered service file")
	}
}

func TestServiceArgs(t *testing.T) {
	if got := serviceArgs(ConfigPath()); strings.Join(got, " ") != "service" {
		t.Errorf("default config: %q", got)
	}
	abs, _ := filepath.Abs("/tmp/x.json")
	if got := serviceArgs("/tmp/x.json"); strings.Join(got, "|") != "service|--config|"+abs {
		t.Errorf("custom config: %q", got)
	}
	// Relative: made absolute (the service runs in another directory).
	rel, _ := filepath.Abs(filepath.Join("conf", "x.json"))
	if got := serviceArgs(filepath.Join("conf", "x.json")); len(got) != 3 || got[2] != rel || !filepath.IsAbs(got[2]) {
		t.Errorf("relative config: %q, want %q", got, rel)
	}
}
