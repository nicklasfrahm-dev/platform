package serve

import (
	"context"
	"log/slog"
	"testing"

	"github.com/nicklasfrahm-dev/platform/pkg/domain/service"
)

// noInstances deploys no service.
type noInstances struct{}

func (noInstances) Instances(context.Context, string) (service.InstanceList, error) {
	return service.InstanceList{}, nil
}

func (noInstances) AllInstances(context.Context) (service.InstanceList, error) {
	return service.InstanceList{}, nil
}

func TestNewSecretServiceDisablesMisconfiguredProvider(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		provider string
	}{
		{name: "no provider"},
		{name: "unknown provider", provider: "vault"},
		// The test environment has no UP_SECRET_MANAGER_INFISICAL_* credentials.
		{name: "missing credentials", provider: "infisical"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cfg := &config{SecretProvider: test.provider}

			secrets := newSecretService(cfg, noInstances{}, slog.New(slog.DiscardHandler), nil)
			if secrets.Enabled() {
				t.Fatal("got secrets enabled, want them disabled")
			}
		})
	}
}
