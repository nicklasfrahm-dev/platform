// Package components composes atoms into the reusable parts of the UI. Unlike
// atoms, components may render domain objects.
package components

import (
	"net/url"
	"path"
	"strings"

	"github.com/a-h/templ"
)

// shortCommitLength is the number of characters shown of a commit hash.
const shortCommitLength = 7

// ServiceURL returns the UI page of a service.
func ServiceURL(name string) templ.SafeURL {
	return templ.URL("/app/services/" + url.PathEscape(name))
}

// ChartURL returns the UI page of a chart.
func ChartURL(name string) templ.SafeURL {
	return templ.URL("/app/charts/" + url.PathEscape(name))
}

// ConfigurationURL returns the UI page of a configuration directory.
func ConfigurationURL(dir string) templ.SafeURL {
	return templ.URL(path.Join("/app/configuration", dir) + "/")
}

// FileURL returns the API endpoint serving the content of a file.
func FileURL(file string) templ.SafeURL {
	return templ.URL("/api/v1/configuration/files?" + url.Values{"path": {file}}.Encode())
}

func shortCommit(commit string) string {
	return commit[:min(len(commit), shortCommitLength)]
}

// crumb is a segment of a breadcrumb trail.
type crumb struct {
	Label string
	Dir   string
}

func crumbs(dir string) []crumb {
	trail := []crumb{{Label: "root", Dir: ""}}

	dir = strings.Trim(dir, "/")
	if dir == "" {
		return trail
	}

	for i, segment := range strings.Split(dir, "/") {
		trail = append(trail, crumb{Label: segment, Dir: strings.Join(strings.Split(dir, "/")[:i+1], "/")})
	}

	return trail
}
