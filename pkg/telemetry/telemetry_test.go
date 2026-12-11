package telemetry_test

import (
	"errors"
	"log/slog"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/telemetry"
)

const (
	envEndpoint       = "OTEL_EXPORTER_OTLP_ENDPOINT"
	envProtocol       = "OTEL_EXPORTER_OTLP_PROTOCOL"
	envTracesProtocol = "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"
	testEndpoint      = "http://monitoring-client-alloy-relay.monitoring-system.svc:4318"
	// unsupportedProtocol is a protocol of the specification without exporter.
	unsupportedProtocol = "http/json"
)

// lookup returns a getenv function backed by env.
func lookup(env map[string]string) func(string) string {
	return func(key string) string {
		return env[key]
	}
}

func TestTracingEnabled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		env  map[string]string
		want bool
	}{
		{name: "unconfigured", env: nil, want: false},
		{name: "endpoint", env: map[string]string{envEndpoint: testEndpoint}, want: true},
		{
			name: "traces endpoint",
			env:  map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": testEndpoint + "/v1/traces"},
			want: true,
		},
		{
			name: "sdk disabled",
			env:  map[string]string{envEndpoint: testEndpoint, "OTEL_SDK_DISABLED": "TRUE"},
			want: false,
		},
		{
			name: "sdk not disabled",
			env:  map[string]string{envEndpoint: testEndpoint, "OTEL_SDK_DISABLED": "false"},
			want: true,
		},
		{
			name: "traces exporter disabled",
			env:  map[string]string{envEndpoint: testEndpoint, "OTEL_TRACES_EXPORTER": "none"},
			want: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := telemetry.TracingEnabled(lookup(test.env))
			if got != test.want {
				t.Errorf("TracingEnabled() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestSetupDisabled(t *testing.T) {
	t.Parallel()

	shutdown, err := telemetry.Setup(t.Context(), lookup(nil), slog.New(slog.DiscardHandler), "up", "v0.1.0")
	if err != nil {
		t.Fatal(err)
	}

	err = shutdown(t.Context())
	if err != nil {
		t.Errorf("shutdown() = %v, want nil", err)
	}
}

func TestSetupUnsupportedProtocol(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "protocol",
			env: map[string]string{
				envEndpoint: testEndpoint,
				envProtocol: unsupportedProtocol,
			},
		},
		{
			name: "traces protocol",
			env: map[string]string{
				envEndpoint:       testEndpoint,
				envProtocol:       telemetry.ProtocolGRPC,
				envTracesProtocol: unsupportedProtocol,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := telemetry.Setup(t.Context(), lookup(test.env), slog.New(slog.DiscardHandler), "up", "v0.1.0")
			if !errors.Is(err, telemetry.ErrUnsupportedProtocol) {
				t.Errorf("Setup() error = %v, want %v", err, telemetry.ErrUnsupportedProtocol)
			}
		})
	}
}

func TestNewExporter(t *testing.T) {
	t.Parallel()

	for _, protocol := range []string{telemetry.ProtocolGRPC, telemetry.ProtocolHTTPProtobuf} {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()

			exporter, err := telemetry.NewExporter(t.Context(), protocol)
			if err != nil {
				t.Fatal(err)
			}

			err = exporter.Shutdown(t.Context())
			if err != nil {
				t.Errorf("Shutdown() = %v, want nil", err)
			}
		})
	}
}
