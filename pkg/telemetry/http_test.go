package telemetry_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

func TestNewHTTPClient(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// traced is whether the request is made within a span.
		traced bool
	}{
		{name: "traced", traced: true},
		{name: "untraced", traced: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			received := make(chan string, 1)
			server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
				received <- req.Header.Get("Traceparent")
			}))
			t.Cleanup(server.Close)

			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			client := telemetry.NewHTTPClient(time.Second,
				otelhttp.WithTracerProvider(provider),
				otelhttp.WithPropagators(propagation.TraceContext{}),
			)

			ctx := t.Context()

			if test.traced {
				var span trace.Span

				ctx, span = provider.Tracer("test").Start(ctx, "parent")
				defer span.End()
			}

			req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}

			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}

			_ = resp.Body.Close()

			header := <-received
			spans := len(recorder.Ended())

			// A traced request gets a span and carries its trace context.
			if (header != "") != test.traced || (spans == 1) != test.traced {
				t.Errorf("got traceparent %q and %d spans, want both if traced: %t", header, spans, test.traced)
			}
		})
	}
}
