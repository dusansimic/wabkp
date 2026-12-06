// Package version holds build information. Release builds set the values with -ldflags.
package version

import "runtime"

var (
	// Version is the application version.
	Version = "dev"
	// Commit is the git commit of the build.
	Commit = "unknown"
)

// GoVersion returns the Go runtime version.
func GoVersion() string { return runtime.Version() }
