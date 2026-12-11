package serve

import (
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/trace"
)

// statusRecorder captures the status code written by a handler.
type statusRecorder struct {
	http.ResponseWriter

	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Unwrap exposes the underlying writer to http.ResponseController, which is
// required to flush event streams.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// logRequests logs every request once it has been handled, with the IDs of
// its trace and span if it is traced.
func logRequests(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		start := time.Now()
		recorder := &statusRecorder{ResponseWriter: writer, status: http.StatusOK}

		next.ServeHTTP(recorder, req)

		attrs := []slog.Attr{
			slog.String("method", req.Method),
			slog.String("path", req.URL.Path),
			slog.Int("status", recorder.status),
			slog.Duration("duration", time.Since(start)),
		}

		if spanContext := trace.SpanContextFromContext(req.Context()); spanContext.IsValid() {
			attrs = append(attrs,
				slog.String("trace_id", spanContext.TraceID().String()),
				slog.String("span_id", spanContext.SpanID().String()),
			)
		}

		logger.LogAttrs(req.Context(), slog.LevelInfo, "Handled request", attrs...)
	})
}

// traceRequests starts a span for every request but the probes, which
// continues the trace of the gateway if the request carries its context. The
// span is named after the route matched by the mux wrapped in traceRoutes.
// Without tracing, the global tracer provider makes the spans no-ops. opts
// are applied last, such as a tracer provider in tests.
func traceRequests(next http.Handler, opts ...otelhttp.Option) http.Handler {
	opts = append([]otelhttp.Option{
		otelhttp.WithRouteTracking(),
		otelhttp.WithFilter(func(req *http.Request) bool {
			return req.URL.Path != "/healthz" && req.URL.Path != "/readyz"
		}),
	}, opts...)

	return otelhttp.NewHandler(next, "up", opts...)
}

// traceRoutes records the route that mux matched on the span of
// traceRequests. It must wrap the mux directly, as middleware in between,
// such as authentication, copies the request, which hides the route.
func traceRoutes(mux *http.ServeMux) http.Handler {
	return otelhttp.RouteMiddleware(mux)
}
