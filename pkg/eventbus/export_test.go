package eventbus

import (
	"context"

	"github.com/cloudevents/sdk-go/v2/event"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// WatchBuffer exposes watchBuffer to tests.
const WatchBuffer = watchBuffer

// Fanout exposes fanout to tests.
type Fanout struct {
	fanout *fanout
}

// NewFanout exposes newFanout to tests.
func NewFanout() Fanout {
	return Fanout{fanout: newFanout()}
}

// Subscribe exposes fanout.subscribe to tests.
func (f Fanout) Subscribe() (<-chan Envelope, func()) {
	return f.fanout.subscribe()
}

// Publish exposes fanout.publish to tests.
func (f Fanout) Publish(envelope Envelope) {
	f.fanout.publish(envelope)
}

// Close exposes fanout.close to tests.
func (f Fanout) Close() {
	f.fanout.close()
}

// WithTrace exposes withTrace to tests.
func WithTrace(ctx context.Context, propagator propagation.TextMapPropagator, evt event.Event) event.Event {
	return withTrace(ctx, propagator, evt)
}

// StartHandling exposes startHandling to tests.
//
//nolint:ireturn // Spans are interfaces.
func StartHandling(
	ctx context.Context,
	provider trace.TracerProvider,
	propagator propagation.TextMapPropagator,
	sub Subscription,
	evt event.Event,
) (context.Context, trace.Span) {
	return startHandling(ctx, provider, propagator, sub, evt)
}
