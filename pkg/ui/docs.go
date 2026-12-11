package ui

import (
	"context"
	"net/http"
	"net/url"

	"github.com/a-h/templ"
	"github.com/nicklasfrahm-dev/platform/pkg/api"
	"github.com/nicklasfrahm-dev/platform/pkg/apidocs"
	"github.com/nicklasfrahm-dev/platform/pkg/ui/components"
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

	docs := docsHandlers{ref: ref}

	mux.Handle("GET /docs", http.RedirectHandler("/docs/", http.StatusMovedPermanently))
	mux.HandleFunc("GET /docs/{$}", page(func(req *http.Request) templ.Component {
		return pages.DocsOverview(ref, baseURL(req))
	}))
	mux.HandleFunc("GET /docs/operations/{id}", docs.operation)
	// Try it posts the values that are entered, which may hold secrets, so
	// they are not sent in the URL.
	mux.Handle("POST /docs/operations/{id}/samples",
		http.NewCrossOriginProtection().Handler(http.HandlerFunc(docs.samples)))
	mux.HandleFunc("GET /docs/schemas/{name}", docs.schema)
	mux.HandleFunc("GET "+SpecPath, func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/yaml")
		writer.Header().Set("Cache-Control", cacheRevalidate)
		_, _ = writer.Write(api.YAML())
	})
}

// docsHandlers serve the pages of the API reference.
type docsHandlers struct {
	ref *apidocs.Reference
}

// operation documents an operation.
func (d docsHandlers) operation(writer http.ResponseWriter, req *http.Request) {
	operation, ok := d.ref.Operation(req.PathValue("id"))
	if !ok {
		notFound(d.ref).ServeHTTP(writer, req)

		return
	}

	var group apidocs.Group

	for _, g := range d.ref.Groups {
		if g.Tag == operation.Tag {
			group = g
		}
	}

	templ.Handler(pages.DocsOperation(d.ref, group, operation, baseURL(req))).ServeHTTP(writer, req)
}

// samples renders the request samples of an operation with the values posted
// by its Try it form.
func (d docsHandlers) samples(writer http.ResponseWriter, req *http.Request) {
	operation, ok := d.ref.Operation(req.PathValue("id"))
	if !ok {
		http.NotFound(writer, req)

		return
	}

	err := req.ParseForm()
	if err != nil {
		http.Error(writer, "Invalid form", http.StatusBadRequest)

		return
	}

	samples := operation.Samples(baseURL(req), formValues(operation, req.PostForm))
	templ.Handler(components.RequestSamples(samples)).ServeHTTP(writer, req)
}

// schema documents a component schema.
func (d docsHandlers) schema(writer http.ResponseWriter, req *http.Request) {
	schema, ok := d.ref.Schema(req.PathValue("name"))
	if !ok {
		notFound(d.ref).ServeHTTP(writer, req)

		return
	}

	templ.Handler(pages.DocsSchema(d.ref, schema)).ServeHTTP(writer, req)
}

// formValues reads the values that are entered in the Try it form of an
// operation. Empty values leave placeholders in the samples.
func formValues(operation apidocs.Operation, form url.Values) apidocs.Values {
	values := apidocs.Values{Params: make(map[string]string, len(operation.Parameters))}

	for _, param := range operation.Parameters {
		key := apidocs.ParamKey(param)
		if form.Has(key) {
			values.Params[key] = form.Get(key)
		}
	}

	if operation.Body != nil && form.Has("body") {
		body := form.Get("body")
		values.Body = &body
	}

	return values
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
