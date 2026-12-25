package release

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeDist writes a distinct small "binary" for every agent platform.
func fakeDist(t *testing.T) (dir string, sums map[string]string) {
	t.Helper()
	dir = t.TempDir()
	sums = map[string]string{}
	for _, p := range AgentPlatforms {
		body := []byte("agent build for " + p)
		if err := os.WriteFile(filepath.Join(dir, AgentFileName(p)), body, 0o755); err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(body)
		sums[p] = hex.EncodeToString(h[:])
	}
	return dir, sums
}

func TestBuildFormat(t *testing.T) {
	dir, sums := fakeDist(t)
	b, err := Build(dir, "v1.2.3", AgentPlatforms)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.HasSuffix(s, "}\n") || strings.Count(s, "\n") != 1 {
		t.Fatalf("want one JSON line, got %q", s)
	}
	if strings.ContainsAny(strings.TrimSuffix(s, "\n"), " \t\r") {
		t.Fatalf("no whitespace expected: %q", s)
	}
	if !strings.Contains(s, `"version":"1.2.3"`) {
		t.Fatalf("version without the tag's v expected: %s", s)
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != len(AgentPlatforms) {
		t.Fatalf("files: %v", m.Files)
	}
	for _, p := range AgentPlatforms {
		f := m.Files[p]
		if f.SHA256 != sums[p] {
			t.Errorf("%s sha256 %s, want %s", p, f.SHA256, sums[p])
		}
		if f.URL != "/dl/"+AgentFileName(p) {
			t.Errorf("%s url %s", p, f.URL)
		}
	}
	if m.Files["windows-386"].URL != "/dl/rh-agent-windows-386.exe" {
		t.Fatal("missing x86 Windows agent")
	}
	if m.Files["windows-arm64"].URL != "/dl/rh-agent-windows-arm64.exe" || m.Files["darwin-arm64"].URL != "/dl/rh-agent-darwin-arm64" {
		t.Errorf("urls: %v", m.Files)
	}
	// Stable output.
	b2, _ := Build(dir, "1.2.3", AgentPlatforms)
	if string(b2) != s {
		t.Errorf("output differs between runs:\n%s%s", s, b2)
	}
}

func TestBuildErrors(t *testing.T) {
	dir, _ := fakeDist(t)
	for _, v := range []string{"", "dev", "1.2", "v1.2.3-rc1", "1.02.3", "vv1.2.3"} {
		if _, err := Build(dir, v, AgentPlatforms); err == nil {
			t.Errorf("version %q: want error", v)
		}
	}
	os.Remove(filepath.Join(dir, AgentFileName("darwin-amd64")))
	if _, err := Build(dir, "1.0.0", AgentPlatforms); err == nil || !strings.Contains(err.Error(), "darwin-amd64") {
		t.Errorf("missing build: err = %v", err)
	}
	os.WriteFile(filepath.Join(dir, AgentFileName("darwin-amd64")), nil, 0o644)
	if _, err := Build(dir, "1.0.0", AgentPlatforms); err == nil {
		t.Error("empty build: want error")
	}
	if _, err := Build(dir, "1.0.0", []string{"linux amd64"}); err == nil {
		t.Error("bad platform: want error")
	}
}

func repoFile(t *testing.T, rel string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestInstallShParsesManifest feeds the generated manifest to install.sh's
// own sed-based parser (needs a POSIX sh: always on Linux/macOS, Git Bash on
// Windows).
func TestInstallShParsesManifest(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir, sums := fakeDist(t)
	b, err := Build(dir, "v0.1.0", AgentPlatforms)
	if err != nil {
		t.Fatal(err)
	}
	mf := filepath.Join(dir, "manifest.json")
	os.WriteFile(mf, b, 0o644)
	script := filepath.ToSlash(repoFile(t, "install/install.sh"))
	for _, p := range []string{"linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64"} {
		cmd := exec.Command(sh, "-c", `RH_INSTALL_NOMAIN=1; . "$1"; m=$(cat "$2"); `+
			`printf '%s|%s|%s\n' "$(rh_manifest_version "$m")" "$(rh_manifest_field "$m" "$3" url)" "$(rh_manifest_field "$m" "$3" sha256)"`,
			"sh", script, filepath.ToSlash(mf), p)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", p, err, out)
		}
		want := "0.1.0|/dl/rh-agent-" + p + "|" + sums[p]
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("%s: install.sh read %q, want %q", p, got, want)
		}
	}
}

// TestInstallPs1ParsesManifest feeds it to install.ps1's Select-RhManifestFile.
func TestInstallPs1ParsesManifest(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows PowerShell")
	}
	ps, err := exec.LookPath("powershell")
	if err != nil {
		t.Skip("no powershell")
	}
	dir, sums := fakeDist(t)
	b, err := Build(dir, "v0.1.0", AgentPlatforms)
	if err != nil {
		t.Fatal(err)
	}
	mf := filepath.Join(dir, "manifest.json")
	os.WriteFile(mf, b, 0o644)
	script := repoFile(t, "install/install.ps1")
	for _, p := range []string{"windows-386", "windows-amd64", "windows-arm64"} {
		cmd := exec.Command(ps, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command",
			`$env:RH_INSTALL_NOMAIN = '1'; . '`+script+`'; `+
				`$f = Select-RhManifestFile (Get-Content -Raw -LiteralPath '`+mf+`') '`+p+`' 'https://rh.example.ru'; `+
				`Write-Output ($f.Version + '|' + $f.Url + '|' + $f.Sha256)`)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", p, err, out)
		}
		want := "0.1.0|https://rh.example.ru/dl/rh-agent-" + p + ".exe|" + sums[p]
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("%s: install.ps1 read %q, want %q", p, got, want)
		}
	}
}
