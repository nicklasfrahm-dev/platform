package pages

import (
	"github.com/nicklasfrahm-dev/platform/pkg/apidocs"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
)

// parameterLocation is a location of parameters with its section title.
type parameterLocation struct {
	in    string
	title string
}

// parameterLocations are the locations of parameters in the order they are
// documented in.
var parameterLocations = []parameterLocation{ //nolint:gochecknoglobals // Constant list of locations.
	{in: "path", title: "Path parameters"},
	{in: "query", title: "Query parameters"},
	{in: "header", title: "Headers"},
	{in: "cookie", title: "Cookies"},
}

// docsTrail returns the breadcrumb trail of a page of the API reference.
func docsTrail(current string) []components.Crumb {
	return []components.Crumb{{Label: "API reference", Href: components.DocsURL}, {Label: current}}
}

func parametersIn(params []apidocs.Parameter, in string) []apidocs.Parameter {
	result := make([]apidocs.Parameter, 0, len(params))

	for _, param := range params {
		if param.In == in {
			result = append(result, param)
		}
	}

	return result
}

func responseStatuses(responses []apidocs.Response) []string {
	statuses := make([]string, 0, len(responses))
	for _, response := range responses {
		statuses = append(statuses, response.Status)
	}

	return statuses
}
