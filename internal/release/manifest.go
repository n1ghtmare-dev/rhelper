// Package release builds /dl/manifest.json — the update manifest that the
// installers (install/install.ps1, install/install.sh) and the agent's
// self-update (internal/agent/update.go) read from the relay.
//
// Format (one line, no spaces; builds sorted by platform):
//
//	{"version":"1.2.3","files":{"linux-amd64":{"url":"/dl/rh-agent-linux-amd64","sha256":"<64 hex>"},...}}
//
// install.sh parses it with sed, not a JSON parser, so every value must be
// free of spaces, quotes and "}" and each build object must be flat (string
// fields only) — true for versions, /dl/ paths and hex hashes.
package release

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// AgentPlatforms are the "<goos>-<goarch>" builds every release must carry.
var AgentPlatforms = []string{
	"windows-386", "windows-amd64", "windows-arm64",
	"linux-amd64", "linux-arm64",
	"darwin-amd64", "darwin-arm64",
}

// Manifest is the JSON document served at /dl/manifest.json.
type Manifest struct {
	Version string          `json:"version"`
	Files   map[string]File `json:"files"`
}

// File is one agent build.
type File struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

var (
	versionRE  = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	platformRE = regexp.MustCompile(`^[a-z0-9]+-[a-z0-9]+$`)
)

// NormalizeVersion turns a tag ("v1.2.3") or a version ("1.2.3") into
// "1.2.3"; anything that is not MAJOR.MINOR.PATCH is an error — the agent
// would reject such a manifest and never update.
func NormalizeVersion(v string) (string, error) {
	s := strings.TrimPrefix(strings.TrimSpace(v), "v")
	if !versionRE.MatchString(s) {
		return "", fmt.Errorf("version %q is not MAJOR.MINOR.PATCH (tag vX.Y.Z)", v)
	}
	return s, nil
}

// AgentFileName is the dist/ (and /dl/) name of the agent build for platform.
func AgentFileName(platform string) string {
	name := "rh-agent-" + platform
	if strings.HasPrefix(platform, "windows-") {
		name += ".exe"
	}
	return name
}

// Build hashes dir/rh-agent-<platform>[.exe] for every platform and returns
// the manifest bytes (with a trailing newline). Every platform must be present.
func Build(dir, version string, platforms []string) ([]byte, error) {
	ver, err := NormalizeVersion(version)
	if err != nil {
		return nil, err
	}
	if len(platforms) == 0 {
		return nil, fmt.Errorf("no platforms")
	}
	m := Manifest{Version: ver, Files: map[string]File{}}
	ps := append([]string(nil), platforms...)
	sort.Strings(ps)
	for _, p := range ps {
		if !platformRE.MatchString(p) {
			return nil, fmt.Errorf("bad platform %q", p)
		}
		name := AgentFileName(p)
		sum, err := fileSHA256(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("agent build for %s: %w", p, err)
		}
		m.Files[p] = File{URL: "/dl/" + name, SHA256: sum}
	}
	out, err := json.Marshal(m) // map keys come out sorted: stable output
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Size() == 0 {
		return "", fmt.Errorf("%s: not a non-empty regular file", path)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
