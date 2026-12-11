package telemetry

import (
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/trace"
)

// NewHTTPClient returns an HTTP client with timeout. Requests of a trace,
// such as those made while serving a traced request, get a span and carry the
// trace context in their headers, so that the called service continues the
// trace. Other requests, such as those of background refreshes, pass through
// unchanged instead of starting traces of their own.
func NewHTTPClient(timeout time.Duration, opts ...otelhttp.Option) *http.Client {
	opts = append([]otelhttp.Option{otelhttp.WithFilter(traced)}, opts...)

	return &http.Client{
		Timeout:   timeout,
		Transport: otelhttp.NewTransport(http.DefaultTransport, opts...),
	}
}

// traced reports whether req belongs to a trace.
func traced(req *http.Request) bool {
	return trace.SpanContextFromContext(req.Context()).IsValid()
}
