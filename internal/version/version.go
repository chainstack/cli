// Package version holds the build's version, commit and date, which the
// release build sets with -ldflags "-X github.com/chainstack/cli/internal/version.<Name>=<value>".
package version

var (
	// Version is the release version, e.g. "v0.1.0"; "dev" for a local build.
	Version = "dev"

	// Commit is the short commit hash the build is from.
	Commit = "unknown"

	// BuildDate is the build time in ISO 8601 (UTC).
	BuildDate = "unknown"
)
