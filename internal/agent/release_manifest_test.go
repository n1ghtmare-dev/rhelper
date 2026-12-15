package agent

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/n1ghtmare-dev/rhelper/internal/release"
)

// TestReleaseManifestParses checks that what CI publishes (internal/release,
// cmd/rh-manifest) is what the self-update reads.
func TestReleaseManifestParses(t *testing.T) {
	dir := t.TempDir()
	for _, p := range release.AgentPlatforms {
		if err := os.WriteFile(filepath.Join(dir, release.AgentFileName(p)), []byte("build "+p), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := release.Build(dir, "v0.1.0", release.AgentPlatforms)
	if err != nil {
		t.Fatal(err)
	}
	m, err := parseManifest(b)
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != "0.1.0" {
		t.Fatalf("version %q", m.Version)
	}
	rel, err := m.release("https://rh.example.ru")
	if err != nil {
		t.Fatalf("this platform (%s): %v", platformKey(), err)
	}
	if want := "https://rh.example.ru/dl/" + release.AgentFileName(platformKey()); rel.URL != want {
		t.Errorf("url %s, want %s", rel.URL, want)
	}
	if c, ok := compareVersions(rel.Version, "0.1.0"); !ok || c != 0 {
		t.Errorf("version %q does not compare equal to the ldflags version 0.1.0", rel.Version)
	}
}
