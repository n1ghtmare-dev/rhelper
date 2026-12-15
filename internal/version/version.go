// Package version holds the build version of RHelper binaries.
package version

// Version is overridden at build time:
//
//	go build -ldflags "-X github.com/n1ghtmare-dev/rhelper/internal/version.Version=v1.2.3"
var Version = "dev"
