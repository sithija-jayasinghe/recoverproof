// Package version holds build information set at link time.
package version

// Version is set with -ldflags "-X github.com/sithija-jayasinghe/recoverproof/internal/version.Version=v0.1.0".
var Version = "dev"

// Commit is the short git commit the binary was built from.
var Commit = "none"
