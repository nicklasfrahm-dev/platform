// Package components composes atoms into the reusable parts of the UI. Unlike
// atoms, components may render domain objects.
package components

import (
	"cmp"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"
	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/atoms"
)

const (
	// shortCommitLength is the number of characters shown of a commit hash.
	shortCommitLength = 7
	// bytesPerUnit is the factor between two units of file sizes.
	bytesPerUnit = 1024
)

// ServiceURL returns the UI page of a service.
func ServiceURL(name string) templ.SafeURL {
	return templ.URL("/app/services/" + url.PathEscape(name))
}

// ChartURL returns the UI page of a chart.
func ChartURL(name string) templ.SafeURL {
	return templ.URL("/app/charts/" + url.PathEscape(name))
}

// TaskURL returns the UI page of a task.
func TaskURL(id string) templ.SafeURL {
	return templ.URL(TasksURL + "/" + url.PathEscape(id))
}

// TaskRetryURL returns where a failed task is retried.
func TaskRetryURL(id string) templ.SafeURL {
	return templ.URL(string(TaskURL(id)) + "/retry")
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

// plural returns "<count> <noun>" with a naive English plural.
func plural(count int, noun string) string {
	if count == 1 {
		return "1 " + noun
	}

	return strconv.Itoa(count) + " " + noun + "s"
}

// humanBytes formats a file size, such as "1.5 KiB".
func humanBytes(size int64) string {
	if size < bytesPerUnit {
		return strconv.FormatInt(size, 10) + " B"
	}

	value := float64(size)
	units := []string{"KiB", "MiB", "GiB"}

	unit := ""
	for _, unit = range units {
		value /= bytesPerUnit
		if value < bytesPerUnit {
			break
		}
	}

	return strconv.FormatFloat(value, 'f', 1, 64) + " " + unit
}

// environmentTone highlights production environments.
func environmentTone(environment string) atoms.Tone {
	switch environment {
	case "prd", "prod", "production":
		return atoms.ToneWarning
	case "stg", "staging":
		return atoms.ToneInfo
	default:
		return atoms.ToneNeutral
	}
}

// layerName names the layer a value file belongs to, following the
// <order>-<layer>[-<name>].yml convention of deploy/services.
func layerName(file string) string {
	if strings.HasPrefix(file, "deploy/clusters/") {
		return "release"
	}

	base := strings.TrimSuffix(path.Base(file), path.Ext(file))

	// Skip the order prefix, then drop the optional name suffix.
	_, rest, ok := strings.Cut(base, "-")
	if !ok {
		return base
	}

	layer, _, _ := strings.Cut(rest, "-")

	return layer
}

// valueFileLabel shortens the path of a value file to the part that differs
// between layers: the file name for service layers and the cluster, tenant
// and file name for release files.
func valueFileLabel(file string) string {
	if rest, ok := strings.CutPrefix(file, "deploy/clusters/"); ok {
		return rest
	}

	return path.Base(file)
}

// clusterSummary aggregates the services deployed to a cluster.
type clusterSummary struct {
	Name        string
	Environment string
	Location    string
	Services    int
}

func clusterSummaries(services []service.Resource) []clusterSummary {
	counts := make(map[string]int)

	for _, svc := range services {
		for _, cluster := range svc.Status.Clusters {
			counts[cluster]++
		}
	}

	summaries := make([]clusterSummary, 0, len(counts))

	for name, count := range counts {
		parts := strings.Split(name, "-")
		summaries = append(summaries, clusterSummary{
			Name:        name,
			Environment: parts[0],
			Location:    parts[len(parts)-1],
			Services:    count,
		})
	}

	slices.SortFunc(summaries, func(a, b clusterSummary) int {
		return cmp.Or(cmp.Compare(b.Services, a.Services), cmp.Compare(a.Name, b.Name))
	})

	return summaries
}

func instanceCount(services []service.Resource) int {
	total := 0
	for _, svc := range services {
		total += svc.Status.Instances
	}

	return total
}

// Crumb is a segment of the breadcrumb trail of a page. The current page has
// no link.
type Crumb struct {
	Label string
	Href  templ.SafeURL
}

// Trail returns the breadcrumb trail of a page in a section of the platform,
// such as platform › services › dex. Without a name, the section is the
// current page.
func Trail(section, name string) []Crumb {
	trail := []Crumb{{Label: "platform", Href: templ.URL("/app/")}}

	if name == "" {
		return append(trail, Crumb{Label: strings.ToLower(section)})
	}

	return append(trail,
		Crumb{Label: strings.ToLower(section), Href: templ.URL("/app/" + url.PathEscape(section))},
		Crumb{Label: strings.ToLower(name)},
	)
}

// dirCrumb is a directory in the breadcrumb trail of the configuration browser.
type dirCrumb struct {
	Label string
	Dir   string
}

func dirCrumbs(dir string) []dirCrumb {
	trail := []dirCrumb{{Label: "repository", Dir: ""}}

	dir = strings.Trim(dir, "/")
	if dir == "" {
		return trail
	}

	segments := strings.Split(dir, "/")
	for i, segment := range segments {
		trail = append(trail, dirCrumb{Label: segment, Dir: strings.Join(segments[:i+1], "/")})
	}

	return trail
}
