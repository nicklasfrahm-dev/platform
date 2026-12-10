// Package version reports the git tag that a binary was built from.
package version

import "runtime/debug"

// fallback is the version of a binary built without version information.
const fallback = "dev"

// develVersion is the main module version of go build without a git checkout.
const develVersion = "(devel)"

// tag is the git tag the binary was built from, such as v0.176.1. The
// Makefile and the Containerfiles inject it with:
//
//	-ldflags "-X github.com/nicklasfrahm-dev/platform/pkg/version.tag=<tag>"
//
//nolint:gochecknoglobals // -ldflags can only set package variables.
var tag string

// String returns the git tag the binary was built from. Without an injected
// tag, it falls back to the version that go build derives from the git tags
// of the checkout, such as v0.176.2-0.20261210120000-0123456789ab+dirty, and
// to "dev" if there is none.
func String() string {
	if tag != "" {
		return tag
	}

	info, ok := debug.ReadBuildInfo()
	if ok && info.Main.Version != "" && info.Main.Version != develVersion {
		return info.Main.Version
	}

	return fallback
}
