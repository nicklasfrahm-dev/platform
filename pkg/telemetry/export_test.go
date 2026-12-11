package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
)

// NewExporter exposes newExporter for testing.
func NewExporter(ctx context.Context, protocol string) (*otlptrace.Exporter, error) {
	return newExporter(ctx, protocol)
}
