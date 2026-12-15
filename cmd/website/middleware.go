package main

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

// Unwrap exposes the underlying writer to http.ResponseController.
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// logRequests logs every request once it has been handled, with the IDs of
// its trace and span if it is traced, like up.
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
// continues the trace of the gateway if the request carries its context.
func traceRequests(next http.Handler, opts ...otelhttp.Option) http.Handler {
	opts = append([]otelhttp.Option{
		otelhttp.WithRouteTracking(),
		otelhttp.WithFilter(func(req *http.Request) bool {
			return req.URL.Path != "/healthz" && req.URL.Path != "/readyz"
		}),
	}, opts...)

	return otelhttp.NewHandler(next, "website", opts...)
}

// traceRoutes records the route that mux matched on the span of
// traceRequests. It must wrap the mux directly.
func traceRoutes(mux *http.ServeMux) http.Handler {
	return otelhttp.RouteMiddleware(mux)
}

// secureHeaders tells browsers not to guess content types and to send only
// the origin to other websites.
func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		writer.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")

		next.ServeHTTP(writer, req)
	})
}
