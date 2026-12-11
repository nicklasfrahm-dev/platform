// Package telemetry configures OpenTelemetry tracing from the standard OTEL_*
// environment variables, such as those that the service chart sets.
package telemetry

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
)

// Protocols of the OTLP exporter, as set by OTEL_EXPORTER_OTLP_PROTOCOL.
const (
	ProtocolGRPC         = "grpc"
	ProtocolHTTPProtobuf = "http/protobuf"
)

// ErrUnsupportedProtocol is returned for an OTLP protocol without exporter.
var ErrUnsupportedProtocol = errors.New("unsupported OTLP protocol")

// Shutdown exports the remaining spans and stops the tracer provider.
type Shutdown func(ctx context.Context) error

// TracingEnabled reports whether tracing is configured, which is the case if
// an OTLP endpoint for traces is set and neither the SDK nor the exporter of
// traces is disabled.
func TracingEnabled(getenv func(string) string) bool {
	if strings.EqualFold(strings.TrimSpace(getenv("OTEL_SDK_DISABLED")), "true") {
		return false
	}

	if strings.TrimSpace(getenv("OTEL_TRACES_EXPORTER")) == "none" {
		return false
	}

	return cmp.Or(getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"), getenv("OTEL_EXPORTER_OTLP_ENDPOINT")) != ""
}

// Setup installs a global tracer provider, which exports spans over OTLP, by
// default over gRPC, and the W3C trace context and baggage propagators, if
// getenv enables tracing.
// Otherwise, the global tracer provider stays a no-op and so does the
// returned Shutdown.
//
// The SDK reads the rest of its configuration, such as the endpoint, the
// headers and the sampler, from the environment of the process itself. name
// and version are the defaults of the service.name and service.version
// resource attributes, which OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES
// override. Errors of the SDK, such as failed exports, are logged to logger.
func Setup(
	ctx context.Context,
	getenv func(string) string,
	logger *slog.Logger,
	name, version string,
) (Shutdown, error) {
	if !TracingEnabled(getenv) {
		return func(context.Context) error { return nil }, nil
	}

	protocol := cmp.Or(getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"), getenv("OTEL_EXPORTER_OTLP_PROTOCOL"),
		ProtocolGRPC)

	exporter, err := newExporter(ctx, protocol)
	if err != nil {
		return nil, err
	}

	// Later options take precedence, so the environment overrides the
	// defaults.
	res, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName(name), semconv.ServiceVersion(version)),
		resource.WithTelemetrySDK(),
		resource.WithFromEnv(),
	)
	if err != nil {
		if res == nil {
			return nil, fmt.Errorf("failed to create resource: %w", err)
		}

		// A partial resource, such as one that lacks malformed attributes of
		// OTEL_RESOURCE_ATTRIBUTES, is still worth exporting spans with.
		logger.WarnContext(ctx, "Failed to detect some resource attributes", slog.Any("error", err))
	}

	provider := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(res))

	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		logger.Warn("OpenTelemetry failed", slog.Any("error", err))
	}))
	otel.SetTracerProvider(provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	logger.InfoContext(ctx, "Enabled tracing", slog.String("protocol", protocol))

	return provider.Shutdown, nil
}

// newExporter creates the OTLP exporter of spans for protocol. It does not
// connect to the endpoint before the first export.
func newExporter(ctx context.Context, protocol string) (*otlptrace.Exporter, error) {
	var (
		exporter *otlptrace.Exporter
		err      error
	)

	switch protocol {
	case ProtocolGRPC:
		exporter, err = otlptracegrpc.New(ctx)
	case ProtocolHTTPProtobuf:
		exporter, err = otlptracehttp.New(ctx)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedProtocol, protocol)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to create %s exporter: %w", protocol, err)
	}

	return exporter, nil
}
