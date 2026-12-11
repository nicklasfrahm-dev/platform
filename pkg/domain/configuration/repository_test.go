package configuration_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/configuration"
)

// The test replaces the process-wide HTTP client of Git and sets the global
// propagator, so it must not run in parallel.
//
//nolint:paralleltest
func TestTraceGitRequests(t *testing.T) {
	previous := otel.GetTextMapPropagator()

	otel.SetTextMapPropagator(propagation.TraceContext{})
	configuration.TraceGitRequests()
	t.Cleanup(func() {
		otel.SetTextMapPropagator(previous)
		client.InstallProtocol("http", githttp.DefaultClient)
		client.InstallProtocol("https", githttp.DefaultClient)
	})

	received := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		select {
		case received <- req.Header.Get("Traceparent"):
		default:
		}

		writer.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)

	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    traceID,
		SpanID:     trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8},
		TraceFlags: trace.FlagsSampled,
		Remote:     true,
	}))

	repo := configuration.NewGitRepository(server.URL+"/platform.git", "main", configuration.Anonymous{})

	// The remote does not exist, but the request was sent.
	_, err := repo.Head(ctx)
	if err == nil {
		t.Fatal("Head() succeeded, want an error from the missing remote")
	}

	// Head returns after the request, so it was received by then.
	select {
	case got := <-received:
		if !strings.HasPrefix(got, "00-"+traceID.String()+"-") {
			t.Errorf("Git request traceparent = %q, want trace %s", got, traceID)
		}
	default:
		t.Fatal("no request reached the remote")
	}
}
