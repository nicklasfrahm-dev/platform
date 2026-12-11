package workflow

import (
	"context"
	"encoding/json"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

const (
	// instrumentationName names the tracer of the workflows.
	instrumentationName = "github.com/nicklasfrahm-dev/platform/pkg/workflow"

	// keyWorkflowName and keyWorkflowID describe the workflow of a span.
	keyWorkflowName = attribute.Key("workflow.name")
	keyWorkflowID   = attribute.Key("workflow.id")
	// keyStepName describes the step of a span.
	keyStepName = attribute.Key("workflow.step.name")
)

// WithTracerProvider traces the workflow with provider instead of the global
// tracer provider.
func WithTracerProvider(provider trace.TracerProvider) Option {
	return func(r *registration) {
		r.tracing.provider = provider
	}
}

// WithPropagator stores the trace context of the workflow with propagator
// instead of the global propagator.
func WithPropagator(propagator propagation.TextMapPropagator) Option {
	return func(r *registration) {
		r.tracing.propagator = propagator
	}
}

// tracing traces workflows. A workflow started in a trace records the trace
// context, so that the workflow continues the trace when it runs, also on
// another replica or after a restart. Workflows started outside of a trace
// run without spans, so that background work does not start traces of its
// own.
type tracing struct {
	provider   trace.TracerProvider
	propagator propagation.TextMapPropagator
}

// defaultTracing traces with the global tracer provider and propagator,
// which the telemetry package sets up.
func defaultTracing() tracing {
	return tracing{provider: otel.GetTracerProvider(), propagator: otel.GetTextMapPropagator()}
}

// startProducing starts the span of starting the workflow called name, if
// ctx belongs to a trace, and returns the trace context that the workflow
// continues. The caller ends the span.
//
//nolint:ireturn,spancheck // Spans are interfaces, which the caller ends.
func (t tracing) startProducing(ctx context.Context, name string) (map[string]string, trace.Span) {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return nil, noop.Span{}
	}

	ctx, span := t.provider.Tracer(instrumentationName).Start(ctx, "start workflow "+name,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(keyWorkflowName.String(name)),
	)

	carrier := propagation.MapCarrier{}
	t.propagator.Inject(ctx, carrier)

	return carrier, span
}

// startRunning starts the span of running a workflow as a child of the span
// that started it, if any, and returns the context of the workflow, whose
// steps are traced as children of the span. The caller ends the span.
//
//nolint:ireturn,spancheck // Spans are interfaces, which the caller ends.
func (t tracing) startRunning(ctx Context, name string) (Context, trace.Span) {
	parent := t.propagator.Extract(ctx, propagation.MapCarrier(ctx.Trace()))
	if !trace.SpanContextFromContext(parent).IsValid() {
		return ctx, noop.Span{}
	}

	spanCtx, span := t.provider.Tracer(instrumentationName).Start(parent, "workflow "+name,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(keyWorkflowName.String(name), keyWorkflowID.String(ctx.ID())),
	)

	return tracedContext{Context: spanCtx, workflow: ctx, tracer: t.provider.Tracer(instrumentationName)}, span
}

// tracedContext is the context of a workflow that continues a trace. It
// carries the span of the workflow and traces every step that runs, while
// steps whose recorded output is returned have no span.
//
//nolint:containedctx // It implements Context.
type tracedContext struct {
	// Context is the context of the workflow with the span of the workflow.
	context.Context

	workflow Context
	tracer   trace.Tracer
}

// ID implements Context.
func (c tracedContext) ID() string {
	return c.workflow.ID()
}

// Trace implements Context.
func (c tracedContext) Trace() map[string]string {
	return c.workflow.Trace()
}

// Patched implements Context.
func (c tracedContext) Patched(name string) (bool, error) {
	return c.workflow.Patched(name) //nolint:wrapcheck // Engines describe the error.
}

// DeprecatePatch implements Context.
func (c tracedContext) DeprecatePatch(name string) error {
	return c.workflow.DeprecatePatch(name) //nolint:wrapcheck // Engines describe the error.
}

// Step implements Context. The context of the step carries its span, so
// that the requests and events of the step continue the trace.
func (c tracedContext) Step(name string, step StepFunc) (json.RawMessage, error) {
	parent := trace.SpanFromContext(c.Context)

	//nolint:wrapcheck // Workflows describe their failed steps.
	return c.workflow.Step(name, func(ctx context.Context) (json.RawMessage, error) {
		ctx, span := c.tracer.Start(trace.ContextWithSpan(ctx, parent), "step "+name,
			trace.WithAttributes(keyStepName.String(name), keyWorkflowID.String(c.workflow.ID())),
		)
		defer span.End()

		output, err := step(ctx)
		if err != nil {
			recordError(span, err)
		}

		return output, err
	})
}

// recordError marks span as failed with err.
func recordError(span trace.Span, err error) {
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}
