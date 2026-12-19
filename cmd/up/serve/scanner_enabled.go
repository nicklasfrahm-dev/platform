//go:build scanner

package serve

import (
	"github.com/nicklasfrahm-dev/platform/pkg/domain/vulnerability"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/vulnerability/trivy"
)

// scannerName is the scanner of builds with the scanner tag.
const scannerName = trivy.Name

// scanners are the scanners that the build links.
//
//nolint:gochecknoglobals // A registry of drivers, like secretProviders.
var scanners = vulnerability.Registry{trivy.Name: trivy.New}
