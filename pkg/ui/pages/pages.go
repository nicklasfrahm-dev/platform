// Package pages contains the pages of the UI. Pages only render a skeleton:
// all data is streamed into it via server-sent events.
package pages

import (
	"net/url"
	"path"
)

// streamURL returns the event stream of a page.
func streamURL(elem ...string) string {
	escaped := make([]string, 0, len(elem))
	for _, e := range elem {
		escaped = append(escaped, url.PathEscape(e))
	}

	return path.Join(append([]string{"/app/events"}, escaped...)...)
}

// withQuery appends a query to a URL unless it is empty.
func withQuery(target string, query url.Values) string {
	if len(query) == 0 {
		return target
	}

	return target + "?" + query.Encode()
}
