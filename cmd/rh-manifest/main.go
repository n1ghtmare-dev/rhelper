// Command rh-manifest writes dist/manifest.json for a release (CI and
// scripts/build.ps1):
//
//	rh-manifest -dir dist -version v1.2.3 [-out dist/manifest.json]
//
// It hashes dist/rh-agent-<goos>-<goarch>[.exe] for every agent platform
// (all supported platforms must be present). The format is in internal/release.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/n1ghtmare-dev/rhelper/internal/release"
)

func main() {
	dir := flag.String("dir", "dist", "directory with the agent builds")
	ver := flag.String("version", "", "release version or tag, e.g. v1.2.3")
	out := flag.String("out", "", "output file (default <dir>/manifest.json)")
	flag.Parse()
	if *ver == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if *out == "" {
		*out = filepath.Join(*dir, "manifest.json")
	}
	b, err := release.Build(*dir, *ver, release.AgentPlatforms)
	if err == nil {
		err = os.WriteFile(*out, b, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "rh-manifest:", err)
		os.Exit(1)
	}
	fmt.Printf("%s: %s", *out, b)
}
