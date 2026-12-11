package eventbus

import (
	"context"
	"maps"
	"slices"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/cloudevents/sdk-go/v2/types"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// instrumentationName names the tracer of the event bus.
const instrumentationName = "github.com/nicklasfrahm-dev/platform/pkg/eventbus"

// extensionCarrier stores a trace context in the extension attributes of an
// event, as the Distributed Tracing extension of CloudEvents does, which names
// them like the W3C headers, such as traceparent and tracestate.
type extensionCarrier struct {
	evt *event.Event
}

var _ propagation.TextMapCarrier = extensionCarrier{}

func (c extensionCarrier) Get(key string) string {
	value, ok := c.evt.Extensions()[key]
	if !ok {
		return ""
	}

	str, err := types.ToString(value)
	if err != nil {
		return ""
	}

	return str
}

func (c extensionCarrier) Set(key, value string) {
	c.evt.SetExtension(key, value)
}

func (c extensionCarrier) Keys() []string {
	return slices.Collect(maps.Keys(c.evt.Extensions()))
}

// withTrace returns evt carrying the trace context of ctx, so that the
// handlers of the event continue the trace that published it. Events
// published outside of a trace are returned as they are.
func withTrace(ctx context.Context, propagator propagation.TextMapPropagator, evt event.Event) event.Event {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return evt
	}

	// The extensions of a copy share their map with the original.
	evt = evt.Clone()
	propagator.Inject(ctx, extensionCarrier{evt: &evt})

	return evt
}

// startHandling starts the span of sub handling evt as a child of the span
// that published it. Events without a trace context are handled without a
// span, so that background work does not start traces of its own.
//
//nolint:ireturn,spancheck // Spans are interfaces, which the caller ends once the event is handled.
func startHandling(
	ctx context.Context,
	provider trace.TracerProvider,
	propagator propagation.TextMapPropagator,
	sub Subscription,
	evt event.Event,
) (context.Context, trace.Span) {
	parent := propagator.Extract(ctx, extensionCarrier{evt: &evt})
	if !trace.SpanContextFromContext(parent).IsValid() {
		return ctx, noop.Span{}
	}

	return provider.Tracer(instrumentationName).Start(parent, "process "+evt.Type(),
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			semconv.MessagingOperationTypeProcess,
			semconv.MessagingDestinationName(channel),
			semconv.MessagingConsumerGroupName(sub.Name),
			semconv.MessagingMessageID(evt.ID()),
		),
	)
}

// recordError marks the span of ctx, if any, as failed with err.
func recordError(ctx context.Context, err error) {
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}
