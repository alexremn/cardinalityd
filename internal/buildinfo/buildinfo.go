// Package buildinfo carries version metadata stamped at link time.
package buildinfo

// Set with -ldflags "-X"; the defaults describe an unstamped build.
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)
