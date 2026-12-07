// Package buildinfo carries version metadata stamped at link time.
package buildinfo

import (
	"fmt"
	"runtime/debug"
)

// Set with -ldflags "-X"; the defaults describe an unstamped build.
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// unstamped is the Version of a build without -ldflags.
const unstamped = "dev"

// A build without -ldflags, such as `go install …@v0.2.0`, still knows the
// version of its module.
func init() {
	if info, ok := debug.ReadBuildInfo(); ok {
		Version = versionOf(Version, info.Main.Version)
	}
}

// versionOf is the stamped version, or else the module's version when the
// Go command recorded one.
func versionOf(stamped, module string) string {
	if stamped != unstamped || module == "" || module == "(devel)" {
		return stamped
	}
	return module
}

// Describe is the version with the commit and build time, when the build
// was stamped with them.
func Describe() string { return describe(Version, Commit, Date) }

func describe(version, commit, date string) string {
	if commit == "none" && date == "unknown" {
		return version
	}
	return fmt.Sprintf("%s (commit %s, built %s)", version, commit, date)
}
