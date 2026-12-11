package eventbus_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/nicklasfrahm-dev/platform/pkg/eventbus"
)

// testSubscription handles the events of the tracing tests.
const testSubscription = "test"

// newTestEvent returns a valid event without extensions.
func newTestEvent(t *testing.T) event.Event {
	t.Helper()

	evt, err := eventbus.New(typeA, testSource, "1", "", time.Now(), map[string]string{"a": "b"})
	if err != nil {
		t.Fatal(err)
	}

	return evt
}

// roundTrip encodes and decodes evt, as the bus stores it.
func roundTrip(t *testing.T, evt event.Event) event.Event {
	t.Helper()

	data, err := json.Marshal(evt)
	if err != nil {
		t.Fatal(err)
	}

	var decoded event.Event

	err = json.Unmarshal(data, &decoded)
	if err != nil {
		t.Fatal(err)
	}

	return decoded
}

func TestTracedEvent(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	propagator := propagation.TraceContext{}

	ctx, publisher := provider.Tracer("test").Start(t.Context(), "publish")
	defer publisher.End()

	original := newTestEvent(t)

	published := eventbus.WithTrace(ctx, propagator, original)
	if _, ok := original.Extensions()["traceparent"]; ok {
		t.Error("original event carries a traceparent, want it unchanged")
	}

	err := published.Validate()
	if err != nil {
		t.Fatalf("published event is invalid: %v", err)
	}

	handleCtx, span := eventbus.StartHandling(t.Context(), provider, propagator,
		eventbus.Subscription{Name: testSubscription}, roundTrip(t, published))
	span.End()

	if got := trace.SpanFromContext(handleCtx); !got.SpanContext().Equal(span.SpanContext()) {
		t.Error("handler context does not carry the span of the handling")
	}

	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1", len(spans))
	}

	handling := spans[0]
	if got, want := handling.Name(), "process "+typeA; got != want {
		t.Errorf("span name = %q, want %q", got, want)
	}

	if got := handling.SpanKind(); got != trace.SpanKindConsumer {
		t.Errorf("span kind = %s, want %s", got, trace.SpanKindConsumer)
	}

	if got, want := handling.Parent().SpanID(), publisher.SpanContext().SpanID(); got != want {
		t.Errorf("span parent = %s, want publisher %s", got, want)
	}

	if got, want := handling.SpanContext().TraceID(), publisher.SpanContext().TraceID(); got != want {
		t.Errorf("span trace = %s, want publisher %s", got, want)
	}
}

func TestUntracedEvent(t *testing.T) {
	t.Parallel()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	propagator := propagation.TraceContext{}

	published := eventbus.WithTrace(t.Context(), propagator, newTestEvent(t))
	if extensions := published.Extensions(); len(extensions) != 0 {
		t.Errorf("event carries extensions %v, want none", extensions)
	}

	_, span := eventbus.StartHandling(t.Context(), provider, propagator,
		eventbus.Subscription{Name: testSubscription}, roundTrip(t, published))
	span.End()

	if span.IsRecording() {
		t.Error("span of untraced event is recording, want a no-op")
	}

	if spans := recorder.Ended(); len(spans) != 0 {
		t.Errorf("got %d spans, want none", len(spans))
	}
}
