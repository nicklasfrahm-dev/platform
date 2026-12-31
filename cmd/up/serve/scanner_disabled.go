//go:build !scanner

package serve

import "github.com/nicklasfrahm-dev/platform/pkg/domain/vulnerability"

// scannerName is empty without the scanner tag, which keeps Trivy out of the
// binary, such as the CLI that users download.
const scannerName = ""

// scanners are the scanners that the build links.
//
//nolint:gochecknoglobals // A registry of drivers, like secretProviders.
var scanners = vulnerability.Registry{}
