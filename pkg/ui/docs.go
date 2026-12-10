package ui

import (
	"context"
	"net/http"

	"github.com/a-h/templ"
	"github.com/nicklasfrahm-dev/platform/pkg/api"
	"github.com/nicklasfrahm-dev/platform/pkg/apidocs"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/pages"
)

// SpecPath serves the OpenAPI specification of the API.
const SpecPath = "/docs/openapi.yaml"

// registerDocs registers the API reference at /docs/, which renders the
// embedded OpenAPI specification, like Stoplight Elements.
func registerDocs(mux *http.ServeMux) {
	doc, err := api.Load(context.Background())
	if err != nil {
		// The specification is embedded at compile time and tested.
		panic(err)
	}

	ref, err := apidocs.New(doc)
	if err != nil {
		// The specification is embedded at compile time and tested.
		panic(err)
	}

	mux.Handle("GET /docs", http.RedirectHandler("/docs/", http.StatusMovedPermanently))
	mux.HandleFunc("GET /docs/{$}", page(func(req *http.Request) templ.Component {
		return pages.DocsOverview(ref, baseURL(req))
	}))

	mux.HandleFunc("GET /docs/operations/{id}", func(writer http.ResponseWriter, req *http.Request) {
		operation, ok := ref.Operation(req.PathValue("id"))
		if !ok {
			notFound(ref).ServeHTTP(writer, req)

			return
		}

		var group apidocs.Group

		for _, g := range ref.Groups {
			if g.Tag == operation.Tag {
				group = g
			}
		}

		templ.Handler(pages.DocsOperation(ref, group, operation, baseURL(req))).ServeHTTP(writer, req)
	})

	mux.HandleFunc("GET /docs/schemas/{name}", func(writer http.ResponseWriter, req *http.Request) {
		schema, ok := ref.Schema(req.PathValue("name"))
		if !ok {
			notFound(ref).ServeHTTP(writer, req)

			return
		}

		templ.Handler(pages.DocsSchema(ref, schema)).ServeHTTP(writer, req)
	})

	mux.HandleFunc("GET "+SpecPath, func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/yaml")
		writer.Header().Set("Cache-Control", cacheRevalidate)
		_, _ = writer.Write(api.YAML())
	})
}

func notFound(ref *apidocs.Reference) http.Handler {
	return templ.Handler(pages.DocsNotFound(ref), templ.WithStatus(http.StatusNotFound))
}

// baseURL returns the URL that the request was sent to, without its path, to
// send request samples to the same server. The scheme is taken from the
// proxy in front of the server, if any.
func baseURL(req *http.Request) string {
	scheme := "http"
	if req.TLS != nil {
		scheme = "https"
	}

	if proto := req.Header.Get("X-Forwarded-Proto"); proto == "http" || proto == "https" {
		scheme = proto
	}

	return scheme + "://" + req.Host
}
