package serve

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

const (
	// gatewayTraceID and gatewaySpanID identify the span of the gateway in
	// the traceparent header that it sends.
	gatewayTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	gatewaySpanID  = "00f067aa0ba902b7"
	// tracedRoute is the route of the handler that calls the downstream.
	tracedRoute = "GET /api/services/{name}"
)

// contextKey is set by the middleware that copies requests, like the
// authentication does.
type contextKey struct{}

// tracedServer serves a handler that calls downstream like the production
// handler chain does, with its spans recorded by recorder.
func tracedServer(t *testing.T, recorder *tracetest.SpanRecorder, downstream string) *httptest.Server {
	t.Helper()

	opts := []otelhttp.Option{
		otelhttp.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))),
		otelhttp.WithPropagators(propagation.TraceContext{}),
	}
	client := telemetry.NewHTTPClient(time.Second, opts...)

	mux := http.NewServeMux()
	mux.HandleFunc(tracedRoute, func(writer http.ResponseWriter, req *http.Request) {
		call, err := http.NewRequestWithContext(req.Context(), http.MethodGet, downstream, nil)
		if err != nil {
			t.Error(err)

			return
		}

		resp, err := client.Do(call)
		if err != nil {
			t.Error(err)

			return
		}

		_ = resp.Body.Close()

		writer.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})

	routes := traceRoutes(mux)
	copying := http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		routes.ServeHTTP(writer, req.WithContext(context.WithValue(req.Context(), contextKey{}, true)))
	})

	server := httptest.NewServer(traceRequests(logRequests(slog.New(slog.DiscardHandler), copying), opts...))
	t.Cleanup(server.Close)

	return server
}

// spanOfKind returns the index of the only span of kind.
func spanOfKind(t *testing.T, spans []sdktrace.ReadOnlySpan, kind trace.SpanKind) int {
	t.Helper()

	index, count := -1, 0

	for i, span := range spans {
		if span.SpanKind() == kind {
			index = i
			count++
		}
	}

	if count != 1 {
		t.Fatalf("got %d spans of kind %s, want 1", count, kind)
	}

	return index
}

// get requests url with the traceparent header, if any.
func get(t *testing.T, url, traceparent string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}

	if traceparent != "" {
		req.Header.Set("Traceparent", traceparent)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

func TestTraceRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		path        string
		traceparent string
		// wantTraced is whether the request and its call are traced.
		wantTraced bool
		// wantParent is the span ID of the parent of the server span.
		wantParent string
	}{
		{
			name:        "continues trace of gateway",
			path:        "/api/services/up",
			traceparent: "00-" + gatewayTraceID + "-" + gatewaySpanID + "-01",
			wantTraced:  true,
			wantParent:  gatewaySpanID,
		},
		{
			name:       "starts trace without trace context",
			path:       "/api/services/up",
			wantTraced: true,
		},
		{
			name:        "skips probes",
			path:        "/healthz",
			traceparent: "00-" + gatewayTraceID + "-" + gatewaySpanID + "-01",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			received := make(chan string, 1)
			downstream := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
				received <- req.Header.Get("Traceparent")
			}))
			t.Cleanup(downstream.Close)

			recorder := tracetest.NewSpanRecorder()
			server := tracedServer(t, recorder, downstream.URL)

			get(t, server.URL+test.path, test.traceparent)

			spans := recorder.Ended()
			if !test.wantTraced {
				if len(spans) != 0 {
					t.Fatalf("got %d spans, want none", len(spans))
				}

				return
			}

			assertTrace(t, spans, <-received, test.traceparent, test.wantParent)
		})
	}
}

// assertTrace asserts that the server span continues the trace of
// traceparent, if any, under wantParent, and that the call to the downstream
// continues it under the client span, as sent in the downstream header.
func assertTrace(t *testing.T, spans []sdktrace.ReadOnlySpan, downstreamHeader, traceparent, wantParent string) {
	t.Helper()

	server := spans[spanOfKind(t, spans, trace.SpanKindServer)]
	client := spans[spanOfKind(t, spans, trace.SpanKindClient)]

	if got := server.Name(); got != tracedRoute {
		t.Errorf("server span name = %q, want %q", got, tracedRoute)
	}

	traceID := server.SpanContext().TraceID().String()
	if traceparent != "" && traceID != gatewayTraceID {
		t.Errorf("server span trace ID = %s, want %s", traceID, gatewayTraceID)
	}

	if got := server.Parent().SpanID(); wantParent != "" && got.String() != wantParent {
		t.Errorf("server span parent = %s, want %s", got, wantParent)
	}

	if got := client.Parent().SpanID(); got != server.SpanContext().SpanID() {
		t.Errorf("client span parent = %s, want server span %s", got, server.SpanContext().SpanID())
	}

	want := "00-" + traceID + "-" + client.SpanContext().SpanID().String() + "-01"
	if !strings.EqualFold(downstreamHeader, want) {
		t.Errorf("downstream traceparent = %q, want %q", downstreamHeader, want)
	}
}
